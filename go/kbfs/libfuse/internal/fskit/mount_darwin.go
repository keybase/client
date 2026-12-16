// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package fskit

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/keybase/client/go/mounter"
)

// Mount serves one FSPathURLResource. The directory is private to this user,
// and FSKit grants the sandboxed extension access only for this mount.
type Mount struct {
	ForceMount            bool
	dir, target           string
	requests, replies     *os.File
	writer, reader        *os.File
	changes, changeReader *os.File
	aliases               *inodeAliases
	done                  chan struct{}
	err                   error
}

func pipe(path string) (*os.File, *os.File, error) {
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		return nil, nil, err
	}
	r, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		r.Close()
		return nil, nil, err
	}
	// Darwin's Go runtime does not poll FIFOs. O_NONBLOCK is only for
	// opening the first end; leaving it set makes reads fail with EAGAIN.
	if err := syscall.SetNonblock(int(r.Fd()), false); err != nil {
		r.Close()
		w.Close()
		return nil, nil, err
	}
	return r, w, nil
}

// New starts serving before mount(8), which can issue requests synchronously.
func New(ctx context.Context, filesystem filesystem, target, storageRoot string,
	currentUser func(context.Context) (string, error), queueNotification func(func()),
) (*Mount, error) {
	root, err := filesystem.Root()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "kbfs-")
	if err != nil {
		return nil, err
	}
	// Prevent older extensions from connecting with incompatible framing.
	requests, writer, err := pipe(filepath.Join(dir, "requests-v2"))
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	reader, replies, err := pipe(filepath.Join(dir, "replies"))
	if err != nil {
		requests.Close()
		writer.Close()
		os.RemoveAll(dir)
		return nil, err
	}
	changeReader, changes, err := pipe(filepath.Join(dir, "changes"))
	if err != nil {
		requests.Close()
		writer.Close()
		replies.Close()
		reader.Close()
		os.RemoveAll(dir)
		return nil, err
	}
	m := &Mount{
		dir: dir, target: target, requests: requests, replies: replies,
		changes: changes, changeReader: changeReader,
		writer: writer, reader: reader, done: make(chan struct{}),
	}
	attrs, err := openXattrs(storageRoot)
	if err != nil {
		for _, f := range []*os.File{requests, replies, writer, reader, changes, changeReader} {
			f.Close()
		}
		os.RemoveAll(dir)
		return nil, err
	}
	s := server{
		fs: filesystem, nodes: map[uint64]*node{rootID: {Node: root, parent: 1}},
		ids: make(map[entry]uint64), attrs: attrs, currentUser: currentUser,
		refresh: func(path string) {
			// Stat re-enters this same request stream. Never wait for it here.
			queueNotification(func() { m.refresh(path) })
		},
	}
	m.aliases = &s.aliases
	go func() {
		defer close(m.done)
		defer attrs.Close()
		defer requests.Close()
		defer replies.Close()
		defer changes.Close()
		defer changeReader.Close()
		m.err = m.serve(ctx, &s)
		// The extension can exit without sending close or unmount.
		// Use a fresh request deadline even if the mount was canceled.
		if len(s.dirty) != 0 {
			err := s.handle(context.WithoutCancel(ctx), request{Op: "sync", ID: rootID}, &response{})
			m.err = errors.Join(m.err, err)
		}
	}()
	return m, nil
}

// Once FSKit has invalidated an open file, a stat through the mount
// updates the kernel's file size and wakes kqueue readers. Confine the
// lookup to the mount even if a remote rename substituted a symlink.
func (m *Mount) refresh(path string) {
	select {
	case <-m.done:
		return
	default:
	}
	root, err := os.OpenRoot(m.target)
	if err != nil {
		return
	}
	defer root.Close()
	_, _ = root.Lstat(path) // Best effort, the file may already be gone.
}

// Both directions use "KBF2" and three little-endian uint32s (request ID,
// JSON length, raw payload length), then the two byte strings. See Bridge.swift.
const (
	frameMagic = "KBF2"
	maxRequest = 16 << 20
	maxReply   = 64 << 20
)

func writeReply(w *bufio.Writer, id uint32, out response) error {
	meta, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if len(meta)+len(out.Data) > maxReply {
		// No bytes have been sent yet. A huge directory listing must not
		// disconnect the entire volume and fail unrelated requests.
		return writeReply(w, id, response{Errno: syscall.EOVERFLOW})
	}
	header := append(w.AvailableBuffer(), frameMagic...)
	header = binary.LittleEndian.AppendUint32(header, id)
	header = binary.LittleEndian.AppendUint32(header, uint32(len(meta)))
	header = binary.LittleEndian.AppendUint32(header, uint32(len(out.Data)))
	if _, err := w.Write(header); err != nil {
		return err
	}
	if _, err := w.Write(meta); err != nil {
		return err
	}
	if _, err := w.Write(out.Data); err != nil {
		return err
	}
	return w.Flush()
}

// Work is admitted in wire order. Workers wait only on earlier conflicting
// operations, never on a lock held across a KBFS callback.
type operation struct {
	id, other                    uint64
	write, namespace, path, sync bool
	done                         chan struct{}
}

func orderFor(r request) operation {
	o := operation{id: r.ID, other: r.NewParent, done: make(chan struct{})}
	switch r.Op {
	case "sync":
		o.sync, o.write = true, true
	case "write", "setattr", "release":
		o.write = true
	case "create", "mkdir", "symlink", "rename", "remove", "rmdir":
		o.namespace, o.write = true, true
	case "setxattr":
		o.path, o.write = true, true
	case "getxattr", "listxattr", "refresh":
		o.path = true
	}
	return o
}

func (o operation) follows(p operation) bool {
	// A volume sync is a barrier for mutations, not for unrelated reads.
	if o.sync || p.sync {
		return o.write && p.write
	}
	if !o.write && !p.write {
		return false
	}
	// Local attributes follow paths. A rename can move an entire subtree.
	if (o.namespace && (p.path || p.namespace)) || (p.namespace && o.path) {
		return true
	}
	return o.id == p.id || o.other == p.id || p.other == o.id
}

const maxInFlight = 16

func (m *Mount) serve(ctx context.Context, s *server) (err error) {
	in := bufio.NewReader(m.requests)
	replies := bufio.NewWriter(m.replies)
	// Drop the temporary ends on the first byte, so a disconnect even
	// partway through the first header yields EOF or EPIPE.
	if _, err := in.Peek(1); err != nil && err != io.EOF {
		return err
	}
	m.reader.Close()
	m.writer.Close()
	m.changeReader.Close()

	reads, cancelReads := context.WithCancel(ctx)
	var replyMu sync.Mutex
	var replyErr error
	var workers sync.WaitGroup
	defer func() {
		// Let accepted writes finish before the disconnect flush, but don't
		// keep the mount alive for a read whose caller is already gone.
		cancelReads()
		workers.Wait()
		// On clean EOF the extension may have already closed the reply
		// pipe while we were canceling the last outstanding requests.
		if err != nil || !errors.Is(replyErr, syscall.EPIPE) {
			err = errors.Join(err, replyErr)
		}
	}()

	active := make([]operation, 0, maxInFlight)
	slots := make(chan struct{}, maxInFlight)
	buffers := make(chan []byte, maxInFlight)
	var header [16]byte
	for {
		if _, err := io.ReadFull(in, header[:]); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if string(header[:4]) != frameMagic {
			return fmt.Errorf("invalid FSKit frame magic %q", header[:4])
		}
		id := binary.LittleEndian.Uint32(header[4:])
		meta := int(binary.LittleEndian.Uint32(header[8:]))
		payload := int(binary.LittleEndian.Uint32(header[12:]))
		if meta == 0 || meta+payload > maxRequest {
			return syscall.EINVAL
		}
		slots <- struct{}{}
		var body []byte
		select {
		case body = <-buffers:
		default:
		}
		body = slices.Grow(body[:0], meta+payload)[:meta+payload]
		if _, err := io.ReadFull(in, body); err != nil {
			return err
		}
		var r request
		if err := json.Unmarshal(body[:meta], &r); err != nil {
			return err
		}
		if r.Op == "write" || (r.Op == "setxattr" && r.Policy != "delete") {
			// A zero-length xattr is a value, distinct from deletion.
			r.Data = body[meta:len(body):len(body)]
		} else if payload != 0 {
			return syscall.EINVAL
		}

		op := orderFor(r)
		var wait []chan struct{}
		live := active[:0]
		for _, prev := range active {
			select {
			case <-prev.done:
				continue
			default:
			}
			if op.follows(prev) {
				wait = append(wait, prev.done)
			}
			live = append(live, prev)
		}
		active = append(live, op)
		workers.Go(func() {
			defer func() {
				close(op.done)
				<-slots
			}()
			for _, done := range wait {
				<-done
			}
			callCtx := reads
			if op.write {
				callCtx = ctx
			}
			var out response
			if err := s.handle(callCtx, r, &out); err != nil {
				out = response{Errno: errno(err)}
			}
			// The header, JSON and raw bytes must stay together. The ID lets
			// the client accept whole replies in any completion order.
			replyMu.Lock()
			if replyErr == nil {
				replyErr = writeReply(replies, id, out)
				if replyErr != nil {
					cancelReads()
					_ = m.replies.Close()
				}
			}
			replyMu.Unlock()
			// r.Data aliases body. After cancellation, a KBFS write can
			// still be reading it even though the handler returned an error.
			if cap(body) <= 2<<20 && (out.Errno == 0 || len(r.Data) == 0) {
				select {
				case buffers <- body:
				default:
				}
			}
		})
	}
}

// Invalidate runs on the KBFS notification processor. Use a separate FIFO:
// FSKit can synchronously call back into the request stream during a flush.
func (m *Mount) Invalidate(inode uint64) error {
	return binary.Write(m.changes, binary.LittleEndian, m.aliases.resolve(itemID(inode)))
}

func (m *Mount) Mount() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/sbin/mount", "-F", "-t", "kbfs", "-o", "owners,nosuid,nodev,nobrowse", m.dir, m.target).CombinedOutput()
	if err != nil {
		return fmt.Errorf("mount kbfs: %w: %s", err, output)
	}
	return nil
}

func (m *Mount) Unmount() error {
	source, err := mounter.FSKitMountSource(m.target)
	if err != nil || source == "" {
		return err
	}
	// A later mount on the same path belongs to a different server.
	if filepath.Base(source) != filepath.Base(m.dir) {
		return nil
	}
	return mounter.UnmountFSKit(m.target, source, m.ForceMount)
}

func (m *Mount) Wait() error {
	<-m.done
	return m.err
}

func (m *Mount) Close() {
	// A failed mount never opened the other ends. Drop our temporary
	// writer first to wake the blocking read.
	m.writer.Close()
	m.reader.Close()
	<-m.done
	os.RemoveAll(m.dir)
}

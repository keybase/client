// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package fskit

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Mount serves one FSPathURLResource. The directory is private to this user,
// and FSKit grants the sandboxed extension access only for this mount.
type Mount struct {
	dir, target           string
	requests, replies     *os.File
	writer, reader        *os.File
	changes, changeReader *os.File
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
	// opening the first end; leaving it set makes Scan fail with EAGAIN.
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
	requests, writer, err := pipe(filepath.Join(dir, "requests"))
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
	go func() {
		defer close(m.done)
		defer attrs.Close()
		defer requests.Close()
		defer replies.Close()
		defer changes.Close()
		defer changeReader.Close()
		m.err = m.serve(ctx, &s)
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

func (m *Mount) serve(ctx context.Context, s *server) error {
	scan := bufio.NewScanner(m.requests)
	scan.Buffer(nil, 16<<20)
	enc := json.NewEncoder(m.replies)
	connected := false
	for scan.Scan() {
		if !connected {
			// Drop the temporary ends so a disconnect yields EOF or EPIPE.
			m.reader.Close()
			m.writer.Close()
			m.changeReader.Close()
			connected = true
		}
		var r request
		if err := json.Unmarshal(scan.Bytes(), &r); err != nil {
			return err
		}
		var out response
		if err := s.handle(ctx, r, &out); err != nil {
			out = response{Errno: errno(err)}
		}
		if err := enc.Encode(out); err != nil {
			return err
		}
	}
	return scan.Err()
}

// Invalidate runs on the KBFS notification processor. Use a separate FIFO:
// FSKit can synchronously call back into the request stream during a flush.
func (m *Mount) Invalidate(inode uint64) error {
	return binary.Write(m.changes, binary.LittleEndian, itemID(inode))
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
	select {
	case <-m.done: // Already ejected.
		return nil
	default:
	}
	return exec.Command("/sbin/umount", m.target).Run()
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

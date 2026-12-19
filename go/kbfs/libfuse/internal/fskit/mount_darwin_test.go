// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package fskit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"bazil.org/fuse"
	"bazil.org/fuse/fs"
	"bazil.org/fuse/fs/fstestutil"
	"github.com/stretchr/testify/require"
)

type testFS struct{ fstestutil.SimpleFS }

func (testFS) WithContext(ctx context.Context) context.Context { return ctx }
func (testFS) IsFolderList(fs.Node) bool                       { return false }
func (testFS) Statfs(context.Context, *fuse.StatfsRequest, *fuse.StatfsResponse) error {
	return nil
}

type testFile struct{ fstestutil.File }

type numberedFile struct {
	testFile
	inode uint64
}

func (f numberedFile) Attr(ctx context.Context, a *fuse.Attr) error {
	a.Inode = f.inode
	return f.testFile.Attr(ctx, a)
}

func (testFile) ReadAll(context.Context) ([]byte, error) {
	return bytes.Repeat([]byte{0, 255}, 128*1024), nil
}

type testDir struct{ fstestutil.Dir }

func (testDir) Lookup(_ context.Context, req *fuse.LookupRequest, _ *fuse.LookupResponse) (fs.Node, error) {
	if req.Name == "test" {
		return &quarantinedFile{}, nil
	}
	return nil, fuse.ENOENT
}

func startTestMount(t *testing.T) *Mount {
	t.Helper()
	m, err := New(t.Context(), testFS{fstestutil.SimpleFS{Node: testDir{}}}, t.TempDir(),
		func(fn func()) { fn() })
	require.NoError(t, err)
	t.Cleanup(m.Close)
	return m
}

// Build the wire bytes independently of the server, as the Swift client does.
func testHeader(id, metadata, payload uint32) []byte {
	b := binary.LittleEndian.AppendUint32([]byte("KBF2"), id)
	b = binary.LittleEndian.AppendUint32(b, metadata)
	return binary.LittleEndian.AppendUint32(b, payload)
}

// Exercise real Darwin FIFOs without a signing identity or a kernel mount.
func TestBridge(t *testing.T) {
	m := startTestMount(t)
	replies, err := os.Open(filepath.Join(m.dir, "replies"))
	require.NoError(t, err)
	defer replies.Close()
	requests, err := os.OpenFile(filepath.Join(m.dir, "requests-v2"), os.O_WRONLY, 0)
	require.NoError(t, err)
	defer requests.Close()
	var id uint32 = 0x12345678
	call := func(metadata string, data []byte) response {
		t.Helper()
		id++
		header := testHeader(id, uint32(len(metadata)), uint32(len(data)))
		_, err := requests.Write(header[:3])
		require.NoError(t, err)
		_, err = requests.Write(append(header[3:], metadata...))
		require.NoError(t, err)
		_, err = requests.Write(data)
		require.NoError(t, err)
		_, err = io.ReadFull(replies, header)
		require.NoError(t, err)
		require.Equal(t, "KBF2", string(header[:4]))
		require.Equal(t, id, binary.LittleEndian.Uint32(header[4:]))
		size := binary.LittleEndian.Uint32(header[8:])
		payload := binary.LittleEndian.Uint32(header[12:])
		require.LessOrEqual(t, uint64(size)+uint64(payload), uint64(64<<20))
		body := make([]byte, size)
		_, err = io.ReadFull(replies, body)
		require.NoError(t, err)
		require.NotContains(t, string(body), `"data"`)
		var out response
		require.NoError(t, json.Unmarshal(body, &out))
		out.Data = make([]byte, payload)
		_, err = io.ReadFull(replies, out.Data)
		require.NoError(t, err)
		return out
	}
	require.Equal(t, syscall.EINVAL, call(`{"op":"lookup","id":2,"name":".."}`, nil).Errno)
	require.Equal(t, syscall.ENOENT, call(`{"op":"lookup","id":2,"name":"absent"}`, nil).Errno)
	file := call(`{"op":"lookup","id":2,"name":"test"}`, nil).Attr
	require.NotNil(t, file)
	require.EqualValues(t, 3, file.ID)
	require.True(t, file.HandlesQuarantine)
	require.EqualValues(t, 0o600, file.Mode)
	data := call(`{"op":"read","id":3,"length":262144}`, nil).Data
	require.Equal(t, bytes.Repeat([]byte{0, 255}, 128*1024), data)

	// Include newlines, invalid UTF-8 and a value larger than the pipe buffer.
	const set = `{"op":"setxattr","id":3,"xattr":"com.apple.quarantine","policy":"set"}`
	const get = `{"op":"getxattr","id":3,"xattr":"com.apple.quarantine"}`
	for _, value := range [][]byte{bytes.Repeat([]byte{0, 255, '\n'}, 128*1024), {}} {
		require.Zero(t, call(set, value).Errno)
		out := call(get, nil)
		require.Zero(t, out.Errno)
		require.Equal(t, value, out.Data)
	}
	require.Zero(t, call(`{"op":"setxattr","id":3,"xattr":"com.apple.quarantine","policy":"delete"}`, nil).Errno)
	require.Equal(t, syscall.ENOATTR, call(get, nil).Errno)

	// Swift combines both lookup replies into one forget on reclaim.
	again := call(`{"op":"lookup","id":2,"name":"test"}`, nil).Attr
	require.NotNil(t, again)
	require.Equal(t, file.ID, again.ID)
	require.Zero(t, call(`{"op":"forget","id":3,"lookups":2}`, nil).Errno)
	require.Equal(t, syscall.ESTALE, call(`{"op":"getattr","id":3}`, nil).Errno)

	require.NoError(t, requests.Close())
	select {
	case <-m.done:
		require.NoError(t, m.Wait())
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop when the extension disconnected")
	}
}

func TestBadFrame(t *testing.T) {
	for name, frame := range map[string][]byte{
		"version":            []byte("KBF1............"),
		"short header":       []byte("KBF2"),
		"empty metadata":     testHeader(1, 0, 0),
		"oversized metadata": testHeader(1, 16<<20+1, 0),
		"oversized payload":  testHeader(1, 2, ^uint32(0)),
		"short metadata":     append(testHeader(1, 3, 0), "{}"...),
		"short payload":      append(testHeader(1, 14, 2), `{"op":"write"}x`...),
	} {
		t.Run(name, func(t *testing.T) {
			m := startTestMount(t)
			require.NoError(t, os.WriteFile(filepath.Join(m.dir, "requests-v2"), frame, 0o600))
			select {
			case <-m.done:
				require.Error(t, m.Wait())
			case <-time.After(5 * time.Second):
				t.Fatal("server did not reject malformed frame")
			}
		})
	}
}

func TestOversizedReply(t *testing.T) {
	// An oversized result is an error for this request, not a broken pipe.
	var buf bytes.Buffer
	w := bufio.NewWriter(&buf)
	require.NoError(t, writeReply(w, 42, response{Data: make([]byte, maxReply)}))
	require.NoError(t, writeReply(w, 43, response{}))
	for i, want := range []syscall.Errno{syscall.EOVERFLOW, 0} {
		header := buf.Next(16)
		require.Len(t, header, 16)
		require.Equal(t, uint32(42+i), binary.LittleEndian.Uint32(header[4:]))
		require.Zero(t, binary.LittleEndian.Uint32(header[12:]))
		var got response
		require.NoError(t, json.Unmarshal(buf.Next(int(binary.LittleEndian.Uint32(header[8:]))), &got))
		require.Equal(t, want, got.Errno)
	}
}

type snapshotFile struct {
	testFile
	value string
}

func (f *snapshotFile) ReadAll(context.Context) ([]byte, error)             { return []byte(f.value), nil }
func (f *snapshotFile) Release(context.Context, *fuse.ReleaseRequest) error { return nil }

func TestOpenSnapshotSurvivesLookup(t *testing.T) {
	s := server{fs: testFS{}, nodes: map[uint64]*node{rootID: {Node: testDir{}}}}
	ctx := t.Context()
	first, err := s.child(ctx, rootID, ".kbfs_error", &snapshotFile{value: "original"})
	require.NoError(t, err)
	readPart := func(offset int64) string {
		var out response
		require.NoError(t, s.handle(ctx, request{Op: "read", ID: first.ID, Offset: offset, Length: 4}, &out))
		return string(out.Data)
	}
	prefix := readPart(0)
	second, err := s.child(ctx, rootID, ".kbfs_error", &snapshotFile{value: "replaced"})
	require.NoError(t, err)
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, "original", prefix+readPart(4))
}

func TestCloseBeforeConnect(t *testing.T) {
	m := startTestMount(t)
	m.Close()
	_, err := os.Stat(m.dir)
	require.ErrorIs(t, err, os.ErrNotExist)
}

type testControlFile struct{ writes int }

func (*testControlFile) Attr(_ context.Context, a *fuse.Attr) error {
	a.Mode = 0o222
	return nil
}

func (f *testControlFile) Write(_ context.Context, req *fuse.WriteRequest, resp *fuse.WriteResponse) error {
	f.writes++
	resp.Size = len(req.Data)
	return nil
}

func TestControlFileTruncate(t *testing.T) {
	control := &testControlFile{}
	s := server{fs: testFS{}, nodes: map[uint64]*node{
		3: {Node: control, parent: rootID},
		5: {Node: testFile{}, parent: rootID},
	}}
	var zero, one uint64 = 0, 1
	var out response
	truncate := request{Op: "setattr", ID: 3, Size: &zero}
	require.NoError(t, s.handle(t.Context(), truncate, &out))
	require.NotNil(t, out.Attr)
	require.Zero(t, out.Attr.Size)
	require.Zero(t, control.writes)
	require.NoError(t, s.handle(t.Context(), request{Op: "write", ID: 3, Data: []byte("off")}, &out))
	require.Equal(t, 3, out.Count)
	require.Equal(t, 1, control.writes)

	// Only the implicit zero-length truncate is a no-op.
	for _, req := range []request{
		{Op: "setattr", ID: 3, Size: &one},
		{Op: "setattr", ID: 3, Size: &zero, Mtime: new(int64)},
		{Op: "setattr", ID: 5, Size: &zero},
	} {
		require.ErrorIs(t, s.handle(t.Context(), req, &response{}), syscall.ENOTSUP)
	}
}

type syncFile struct {
	testControlFile
	syncs int
	err   error
}

func (f *syncFile) Fsync(context.Context, *fuse.FsyncRequest) error {
	f.syncs++
	return f.err
}

type truncatableFile struct {
	syncFile
	setattrErr error
}

func (f *truncatableFile) Setattr(context.Context, *fuse.SetattrRequest, *fuse.SetattrResponse) error {
	return f.setattrErr
}

func TestRetryMetadataSync(t *testing.T) {
	f := &truncatableFile{}
	s := server{fs: testFS{}, nodes: map[uint64]*node{
		rootID: {Node: testDir{}},
		4:      {Node: f, parent: rootID},
	}}
	ctx := t.Context()
	sync := func() error {
		return s.handle(ctx, request{Op: "sync", ID: rootID}, &response{})
	}
	truncate := request{Op: "setattr", ID: 4, Size: new(uint64)}
	f.setattrErr = syscall.EACCES
	require.ErrorIs(t, s.handle(ctx, truncate, &response{}), syscall.EACCES)
	require.Empty(t, s.dirty)

	f.setattrErr = nil
	f.err = syscall.ENOSPC
	require.NoError(t, s.handle(ctx, truncate, &response{}))
	require.Zero(t, f.syncs)
	require.ErrorIs(t, sync(), syscall.ENOSPC)
	f.err = nil
	require.NoError(t, sync())
	require.NoError(t, sync())
	require.Equal(t, 2, f.syncs)

	require.NoError(t, s.handle(ctx, truncate, &response{}))
	require.NoError(t, s.handle(ctx, request{Op: "release", ID: 4}, &response{}))
	require.Equal(t, 2, f.syncs)
	require.NoError(t, sync())
	require.Equal(t, 3, f.syncs)
	require.Empty(t, s.dirty)
}

func TestWriteBatch(t *testing.T) {
	a, b := &syncFile{}, &syncFile{}
	s := server{fs: testFS{}, nodes: map[uint64]*node{
		rootID: {Node: testDir{}},
		4:      {Node: a, parent: rootID},
		6:      {Node: b, parent: rootID},
	}}
	call := func(op string, id uint64) error {
		return s.handle(t.Context(), request{Op: op, ID: id}, &response{})
	}
	write := func(id uint64) {
		t.Helper()
		var out response
		require.NoError(t, s.handle(t.Context(), request{Op: "write", ID: id, Data: []byte("x")}, &out))
		require.Equal(t, 1, out.Count)
	}
	write(4)
	write(4)
	write(6)
	require.Zero(t, a.syncs)
	require.Zero(t, b.syncs)

	// A failed volume sync must still flush other files and retry only
	// the failed one on the next sync.
	a.err = syscall.ENOSPC
	require.ErrorIs(t, call("sync", rootID), syscall.ENOSPC)
	require.Equal(t, 1, a.syncs)
	require.Equal(t, 1, b.syncs)
	a.err = nil
	require.NoError(t, call("sync", rootID))
	require.Equal(t, 2, a.syncs)
	require.Equal(t, 1, b.syncs)

	write(6)
	require.NoError(t, call("release", 4))
	require.Equal(t, 1, b.syncs)
	require.NoError(t, call("release", 6))
	require.Equal(t, 1, b.syncs, "close must leave outstanding writes for the next sync")
	require.NoError(t, call("sync", rootID))
	require.Equal(t, 2, a.syncs)
	require.Equal(t, 2, b.syncs)
}

func TestDisconnectFlushesWrites(t *testing.T) {
	file := &syncFile{err: syscall.ENOSPC}
	m, err := New(t.Context(), testFS{fstestutil.SimpleFS{Node: file}}, t.TempDir(), nil)
	require.NoError(t, err)
	defer m.Close()
	replies, err := os.Open(filepath.Join(m.dir, "replies"))
	require.NoError(t, err)
	defer replies.Close()

	// Drop the connection without a release or a volume sync.
	const meta = `{"op":"write","id":2}`
	frame := append(testHeader(1, uint32(len(meta)), 1), meta+"x"...)
	require.NoError(t, os.WriteFile(filepath.Join(m.dir, "requests-v2"), frame, 0o600))
	require.ErrorIs(t, m.Wait(), syscall.ENOSPC)
	require.Equal(t, 1, file.writes)
	require.Equal(t, 1, file.syncs)
}

func TestInvalidation(t *testing.T) {
	m := startTestMount(t)
	changes, err := os.Open(filepath.Join(m.dir, "changes"))
	require.NoError(t, err)
	defer changes.Close()

	// The same KBFS inode can move or be replaced without a rename request
	// from FSKit. Both lookups and asynchronous notifications must agree.
	s := server{nodes: map[uint64]*node{rootID: {Node: testDir{}}}}
	m.aliases = &s.aliases
	lookup := func(name string, inode uint64) uint64 {
		t.Helper()
		a, err := s.child(t.Context(), rootID, name, numberedFile{inode: inode})
		require.NoError(t, err)
		return a.ID
	}
	id := s.reserveIDLocked(s.nodes[rootID], "old")
	require.Equal(t, id, lookup("old", 42))
	require.Equal(t, id, lookup("new", 42))
	require.NotEqual(t, id, lookup("new", 0))
	require.NotEqual(t, id, lookup("old", 43))
	require.NoError(t, m.Invalidate(42))
	var changed uint64
	require.NoError(t, binary.Read(changes, binary.LittleEndian, &changed))
	require.Equal(t, id, changed)
}

type listingDir struct {
	fstestutil.Dir
	lookups int
	err     error
}

func (d *listingDir) ReadDirAll(context.Context) ([]fuse.Dirent, error) {
	return []fuse.Dirent{
		{Name: "working", Type: fuse.DT_File},
		{Name: "broken", Type: fuse.DT_Dir},
		{Name: "gone", Type: fuse.DT_Link},
	}, d.err
}

func (d *listingDir) Lookup(_ context.Context, req *fuse.LookupRequest, _ *fuse.LookupResponse) (fs.Node, error) {
	d.lookups++
	switch req.Name {
	case "broken":
		return nil, syscall.EIO
	case "gone":
		return nil, syscall.ENOENT
	}
	return numberedFile{inode: 42}, nil
}

func TestDirectoryListing(t *testing.T) {
	d := &listingDir{}
	s := server{fs: testFS{}, nodes: map[uint64]*node{rootID: {Node: d}}}
	list := func(namesOnly bool) ([]attr, error) {
		var out response
		err := s.handle(t.Context(), request{Op: "readdir", ID: rootID, NamesOnly: namesOnly}, &out)
		return out.Entries, err
	}
	// A name-only enumeration must not identify teams or stat each file.
	names, err := list(true)
	require.NoError(t, err)
	require.Zero(t, d.lookups)
	require.Len(t, names, 3)
	require.Equal(t, "directory", names[0].Kind)
	require.Equal(t, "symlink", names[1].Kind)
	require.Equal(t, "working", names[2].Name)
	require.Equal(t, "file", names[2].Kind)
	require.Greater(t, names[2].ID, uint64(rootID))
	require.NotEqual(t, names[0].ID, names[2].ID)
	again, err := list(true)
	require.NoError(t, err)
	require.Equal(t, names, again)
	require.Zero(t, d.lookups)

	// One broken child must not hide its siblings. A child which disappeared
	// between listing and lookup is omitted, and direct lookups still fail.
	entries, err := list(false)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	require.Equal(t, "broken", entries[0].Name)
	require.True(t, entries[0].Partial)
	require.Equal(t, names[2].ID, entries[1].ID)
	require.EqualValues(t, 0600, entries[1].Mode)
	_, err = s.child(t.Context(), rootID, "broken", nil)
	require.ErrorIs(t, err, syscall.EIO)
	file, err := s.child(t.Context(), rootID, "working", nil)
	require.NoError(t, err)
	require.Equal(t, names[2].ID, file.ID)
	var out response
	require.NoError(t, s.handle(t.Context(), request{Op: "getattr", ID: file.ID}, &out))
	require.Equal(t, file.ID, out.Attr.ID)
	renamed, err := s.child(t.Context(), rootID, "moved", numberedFile{inode: 42})
	require.NoError(t, err)
	require.Equal(t, file.ID, renamed.ID)
	replaced, err := s.child(t.Context(), rootID, "moved", numberedFile{inode: 43})
	require.NoError(t, err)
	require.NotEqual(t, file.ID, replaced.ID)

	d.err = syscall.EACCES
	_, err = list(true)
	require.ErrorIs(t, err, syscall.EACCES)
}

type pagedDir struct {
	testDir
	scans atomic.Int32
}

func (d *pagedDir) ReadDirAll(context.Context) ([]fuse.Dirent, error) {
	scan := d.scans.Add(1)
	entries := make([]fuse.Dirent, 2000)
	for i := range entries {
		entries[i] = fuse.Dirent{Name: fmt.Sprintf("listing-%d-file-%04d.txt", scan, i), Type: fuse.DT_File}
	}
	return entries, nil
}

type slowFile struct {
	testFile
	started, unblock chan struct{}
}

func (f *slowFile) Attr(ctx context.Context, a *fuse.Attr) error {
	a.Size = 4
	return f.testFile.Attr(ctx, a)
}

func (f *slowFile) ReadAll(ctx context.Context) ([]byte, error) {
	select {
	case f.started <- struct{}{}:
	default:
	}
	select {
	case <-f.unblock:
		return []byte("slow"), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type slowDir struct {
	testDir
	slow *slowFile
}

func (d slowDir) Lookup(ctx context.Context, req *fuse.LookupRequest, resp *fuse.LookupResponse) (fs.Node, error) {
	if req.Name == "slow" {
		return d.slow, nil
	}
	return d.testDir.Lookup(ctx, req, resp)
}

// Send complete frames with several requests outstanding, as the extension does.
func pipeline(t *testing.T, root fs.Node, count int) (
	func(uint32, request), func(uint32, syscall.Errno) response, func(),
) {
	t.Helper()
	m, err := New(t.Context(), testFS{fstestutil.SimpleFS{Node: root}}, t.TempDir(), nil)
	require.NoError(t, err)
	t.Cleanup(m.Close)
	in, err := os.Open(filepath.Join(m.dir, "replies"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = in.Close() })
	out, err := os.OpenFile(filepath.Join(m.dir, "requests-v2"), os.O_WRONLY, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = out.Close() })
	send := func(id uint32, req request) {
		t.Helper()
		meta, err := json.Marshal(req)
		require.NoError(t, err)
		header := testHeader(id, uint32(len(meta)), uint32(len(req.Data)))
		_, err = out.Write(append(append(header, meta...), req.Data...))
		require.NoError(t, err)
	}
	type result struct {
		id    uint32
		reply response
	}
	replies := make(chan result, count)
	go func() {
		defer close(replies)
		for range count {
			var h [16]byte
			if _, err := io.ReadFull(in, h[:]); err != nil {
				return
			}
			size := binary.LittleEndian.Uint32(h[8:])
			length := binary.LittleEndian.Uint32(h[12:])
			if string(h[:4]) != "KBF2" || uint64(size)+uint64(length) > maxReply {
				return
			}
			body := make([]byte, size+length)
			if _, err := io.ReadFull(in, body); err != nil {
				return
			}
			var r response
			if json.Unmarshal(body[:size], &r) != nil {
				return
			}
			r.Data = body[size:]
			replies <- result{binary.LittleEndian.Uint32(h[4:]), r}
		}
	}()
	receive := func(id uint32, wantErrno syscall.Errno) response {
		t.Helper()
		select {
		case got, ok := <-replies:
			require.True(t, ok, "missing response for request %d", id)
			require.Equal(t, id, got.id)
			require.Equal(t, wantErrno, got.reply.Errno)
			return got.reply
		case <-time.After(3 * time.Second):
			t.Fatalf("request %d stalled behind another request", id)
			return response{}
		}
	}
	disconnect := func() {
		t.Helper()
		require.NoError(t, in.Close())
		require.NoError(t, out.Close())
		select {
		case <-m.done:
			require.NoError(t, m.Wait())
		case <-time.After(3 * time.Second):
			t.Fatal("server did not stop on disconnect")
		}
	}
	return send, receive, disconnect
}

func TestConcurrentBridge(t *testing.T) {
	slow := &slowFile{started: make(chan struct{}, 1), unblock: make(chan struct{}, 1)}
	send, receive, _ := pipeline(t, slowDir{slow: slow}, 4)
	defer close(slow.unblock)
	send(1, request{Op: "lookup", ID: rootID, Name: "slow"})
	slowID := receive(1, 0).Attr.ID
	send(2, request{Op: "read", ID: slowID, Length: 4})
	select {
	case <-slow.started:
	case <-time.After(3 * time.Second):
		t.Fatal("read didn't start")
	}
	send(3, request{Op: "lookup", ID: rootID, Name: "test"})
	id := receive(3, 0).Attr.ID
	send(4, request{Op: "read", ID: id, Length: 256 << 10})
	require.Equal(t, bytes.Repeat([]byte{0, 255}, 128<<10), receive(4, 0).Data)
	slow.unblock <- struct{}{}
	require.Equal(t, "slow", string(receive(2, 0).Data))
}

func TestDisconnectWithPendingReads(t *testing.T) {
	slow := &slowFile{started: make(chan struct{}, maxInFlight), unblock: make(chan struct{})}
	send, _, disconnect := pipeline(t, slow, 0)
	defer close(slow.unblock)
	for i := range maxInFlight {
		send(uint32(i+1), request{Op: "read", ID: rootID, Length: 4})
	}
	for range maxInFlight {
		select {
		case <-slow.started:
		case <-time.After(3 * time.Second):
			t.Fatal("reads did not run concurrently")
		}
	}
	disconnect()
}

type timedOutFile struct {
	testFile
	pending [][]byte
}

func (f *timedOutFile) Write(_ context.Context, req *fuse.WriteRequest, _ *fuse.WriteResponse) error {
	// KBFS can return on cancellation while its worker still holds req.Data.
	f.pending = append(f.pending, req.Data)
	return context.DeadlineExceeded
}

func TestTimedOutWriteKeepsPayload(t *testing.T) {
	f := &timedOutFile{}
	// Exceed the number of in-flight frames so a recycled buffer would
	// have to be reused, regardless of when workers finish sending replies.
	const count = maxInFlight + 1
	send, receive, disconnect := pipeline(t, f, count)
	for i := range count {
		id := uint32(i + 1)
		send(id, request{Op: "write", ID: rootID, Data: []byte{byte(i)}})
		receive(id, syscall.ETIMEDOUT)
	}
	disconnect()
	require.Len(t, f.pending, count)
	for i, data := range f.pending {
		require.Equal(t, []byte{byte(i)}, data)
	}
}

type orderedFile struct {
	testFile
	unblock chan struct{}
	events  chan string
}

func (f *orderedFile) Write(_ context.Context, req *fuse.WriteRequest, resp *fuse.WriteResponse) error {
	if req.Offset == 0 {
		<-f.unblock
	}
	f.events <- string(req.Data)
	resp.Size = len(req.Data)
	return nil
}

func (f *orderedFile) Fsync(context.Context, *fuse.FsyncRequest) error {
	f.events <- "sync"
	return nil
}

func (f *orderedFile) Release(context.Context, *fuse.ReleaseRequest) error {
	f.events <- "release"
	return nil
}

func TestConcurrentWriteOrdering(t *testing.T) {
	f := &orderedFile{unblock: make(chan struct{}, 1), events: make(chan string, 6)}
	send, receive, disconnect := pipeline(t, f, 5)
	defer close(f.unblock)
	first, second := bytes.Repeat([]byte("a"), 128<<10), bytes.Repeat([]byte("b"), 128<<10)
	send(1, request{Op: "write", ID: rootID, Data: first})
	send(2, request{Op: "sync", ID: rootID})
	send(3, request{Op: "write", ID: rootID, Offset: int64(len(first)), Data: second})
	send(4, request{Op: "release", ID: rootID})
	send(5, request{Op: "getattr", ID: rootID})
	f.unblock <- struct{}{}
	for i := range 5 {
		receive(uint32(i+1), 0)
	}
	disconnect()
	close(f.events)
	var got []string
	for event := range f.events {
		got = append(got, event)
	}
	// The disconnect flushes the second write after the handle is released.
	require.Equal(t, []string{string(first), "sync", string(second), "release", "sync"}, got)
}

func TestFSKitSlowRead(t *testing.T) {
	slow := &slowFile{started: make(chan struct{}, 1), unblock: make(chan struct{}, 1)}
	target := mountTestDir(t, slowDir{slow: slow})
	done := make(chan error, 1)
	go func() {
		data, err := os.ReadFile(filepath.Join(target, "slow"))
		if err == nil && string(data) != "slow" {
			err = fmt.Errorf("unexpected data %q", data)
		}
		done <- err
	}()
	defer func() {
		close(slow.unblock)
		require.NoError(t, <-done)
	}()
	select {
	case <-slow.started:
	case <-time.After(5 * time.Second):
		t.Fatal("read didn't start")
	}
	fast := make(chan error, 1)
	go func() {
		_, err := os.Stat(filepath.Join(target, "test"))
		fast <- err
	}()
	select {
	case err := <-fast:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("stat blocked behind unrelated read")
	}
}

func mountTestDir(t *testing.T, dir fs.Node) string {
	t.Helper()
	if os.Getenv("KBFS_TEST_FSKIT") != "1" {
		t.Skip("requires a mounted FSKit volume")
	}
	target, err := os.MkdirTemp("", "kbfs-test-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(target) })
	m, err := New(t.Context(), testFS{fstestutil.SimpleFS{Node: dir}}, target,
		func(fn func()) { fn() })
	require.NoError(t, err)
	if err := m.Mount(); err != nil {
		m.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		m.ForceMount = true
		require.NoError(t, m.Unmount())
		m.Close()
	})
	return target
}

func TestFSKitDirectoryPages(t *testing.T) {
	dir := &pagedDir{}
	target := mountTestDir(t, dir)
	// Each page of the same listing must use the same snapshot. Starting
	// over must read a fresh one, even with no intervening notification.
	for scan := 1; scan <= 2; scan++ {
		f, err := os.Open(target)
		require.NoError(t, err)
		names, err := f.Readdirnames(-1)
		require.NoError(t, f.Close())
		require.NoError(t, err)
		require.Len(t, names, 2000)
		require.EqualValues(t, scan, dir.scans.Load())
		for i, name := range names {
			require.Equal(t, fmt.Sprintf("listing-%d-file-%04d.txt", scan, i), name)
		}
	}
}

func TestRefreshAfterInvalidation(t *testing.T) {
	var paths []string
	s := server{
		fs: testFS{},
		nodes: map[uint64]*node{
			rootID: {Node: testDir{}, names: map[string]uint64{"dir": 4}},
			4:      {Node: testDir{}, parent: rootID, name: "dir", names: map[string]uint64{"log": 6}},
			6:      {Node: testFile{}, parent: 4, name: "log"},
		},

		refresh: func(path string) { paths = append(paths, path) },
	}
	refresh := func() error {
		return s.handle(t.Context(), request{Op: "refresh", ID: 6}, &response{})
	}
	require.NoError(t, refresh())
	// Refresh the current path even if a parent was renamed. Don't stat
	// a replacement file for a notification about the original inode.
	delete(s.nodes[rootID].names, "dir")
	s.nodes[4].name = "new"
	s.nodes[rootID].names["new"] = 4
	require.NoError(t, refresh())
	s.nodes[4].names["log"] = 8
	require.ErrorIs(t, refresh(), syscall.ESTALE)
	require.Equal(t, []string{"dir/log", "new/log"}, paths)
}

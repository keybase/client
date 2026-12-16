// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package fskit

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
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
		return testFile{}, nil
	}
	return nil, fuse.ENOENT
}

func startTestMount(t *testing.T) *Mount {
	t.Helper()
	m, err := New(t.Context(), testFS{fstestutil.SimpleFS{Node: testDir{}}}, t.TempDir(),
		t.TempDir(), func(context.Context) (string, error) { return "alice", nil }, func(fn func()) { fn() })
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
	require.EqualValues(t, 0o600, file.Mode)
	data := call(`{"op":"read","id":3,"length":262144}`, nil).Data
	require.Equal(t, bytes.Repeat([]byte{0, 255}, 128*1024), data)

	// Include newlines, invalid UTF-8 and a value larger than the pipe buffer.
	const set = `{"op":"setxattr","id":3,"xattr":"test","policy":"set"}`
	const get = `{"op":"getxattr","id":3,"xattr":"test"}`
	for _, value := range [][]byte{bytes.Repeat([]byte{0, 255, '\n'}, 128*1024), {}} {
		require.Zero(t, call(set, value).Errno)
		out := call(get, nil)
		require.Zero(t, out.Errno)
		require.Equal(t, value, out.Data)
	}
	require.Zero(t, call(`{"op":"setxattr","id":3,"xattr":"test","policy":"delete"}`, nil).Errno)
	require.Equal(t, syscall.ENOATTR, call(get, nil).Errno)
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
	require.Equal(t, 2, b.syncs)
	require.NoError(t, call("sync", rootID))
	require.Equal(t, 2, a.syncs)
	require.Equal(t, 2, b.syncs)
}

func TestDisconnectFlushesWrites(t *testing.T) {
	file := &syncFile{err: syscall.ENOSPC}
	m, err := New(t.Context(), testFS{fstestutil.SimpleFS{Node: file}}, t.TempDir(),
		t.TempDir(), nil, nil)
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
	s := server{nodes: make(map[uint64]*node), ids: make(map[entry]uint64)}
	lookup := func(name string, inode uint64) uint64 {
		t.Helper()
		a, err := s.child(t.Context(), rootID, name, numberedFile{inode: inode})
		require.NoError(t, err)
		return a.ID
	}
	id := lookup("old", 42)
	require.Equal(t, id, lookup("new", 42))
	require.NotEqual(t, id, lookup("old", 43))
	require.NoError(t, m.Invalidate(42))
	var changed uint64
	require.NoError(t, binary.Read(changes, binary.LittleEndian, &changed))
	require.Equal(t, id, changed)
}

func TestRefreshAfterInvalidation(t *testing.T) {
	var paths []string
	s := server{
		fs: testFS{},
		nodes: map[uint64]*node{
			4: {Node: testDir{}, parent: rootID, name: "dir"},
			6: {Node: testFile{}, parent: 4, name: "log"},
		},
		ids:     map[entry]uint64{{rootID, "dir"}: 4, {4, "log"}: 6},
		refresh: func(path string) { paths = append(paths, path) },
	}
	refresh := func() error {
		return s.handle(t.Context(), request{Op: "refresh", ID: 6}, &response{})
	}
	require.NoError(t, refresh())
	// Refresh the current path even if a parent was renamed. Don't stat
	// a replacement file for a notification about the original inode.
	delete(s.ids, entry{rootID, "dir"})
	s.nodes[4].name = "new"
	s.ids[entry{rootID, "new"}] = 4
	require.NoError(t, refresh())
	s.ids[entry{4, "log"}] = 8
	require.ErrorIs(t, refresh(), syscall.ESTALE)
	require.Equal(t, []string{"dir/log", "new/log"}, paths)
}

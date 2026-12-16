// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package fskit

import (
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
	m.aliases = &s.aliases
	lookup := func(name string, inode uint64) uint64 {
		t.Helper()
		a, err := s.child(t.Context(), rootID, name, numberedFile{inode: inode})
		require.NoError(t, err)
		return a.ID
	}
	id := s.reserveID(entry{rootID, "old"})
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
	s := server{fs: testFS{}, nodes: map[uint64]*node{rootID: {Node: d}}, ids: make(map[entry]uint64)}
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

func TestFSKitDirectoryPages(t *testing.T) {
	if os.Getenv("KBFS_TEST_FSKIT") != "1" {
		t.Skip("requires a mounted FSKit volume")
	}
	dir := &pagedDir{}
	target, err := os.MkdirTemp("", "kbfs-test-")
	require.NoError(t, err)
	defer os.Remove(target)
	m, err := New(t.Context(), testFS{fstestutil.SimpleFS{Node: dir}}, target, t.TempDir(),
		func(context.Context) (string, error) { return "alice", nil }, func(fn func()) { fn() })
	require.NoError(t, err)
	if err := m.Mount(); err != nil {
		m.Close()
		t.Fatal(err)
	}
	defer func() {
		m.ForceMount = true
		require.NoError(t, m.Unmount())
		m.Close()
	}()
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

// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package fskit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"bazil.org/fuse"
	"bazil.org/fuse/fs"
	"github.com/stretchr/testify/require"
)

func TestOpenXattrsRecoversManifest(t *testing.T) {
	root := t.TempDir()
	db, err := openXattrs(root)
	require.NoError(t, err)
	require.NoError(t, db.Put([]byte("tag"), []byte("blue"), nil))
	require.NoError(t, db.FlushMemdb())
	require.NoError(t, db.Close())

	// Damage only the active manifest, leaving the stored value intact.
	dir := filepath.Join(root, "kbfs_fskit_xattrs")
	current, err := os.ReadFile(filepath.Join(dir, "CURRENT"))
	require.NoError(t, err)
	require.NoError(t, os.Truncate(filepath.Join(dir, strings.TrimSpace(string(current))), 0))

	db, err = openXattrs(root)
	require.NoError(t, err)
	defer db.Close()
	value, err := db.Get([]byte("tag"), nil)
	require.NoError(t, err)
	require.Equal(t, []byte("blue"), value)
}

func TestOpenXattrsLocked(t *testing.T) {
	root := t.TempDir()
	db, err := openXattrs(root)
	require.NoError(t, err)
	defer db.Close()

	_, err = openXattrs(root)
	require.ErrorIs(t, err, syscall.EWOULDBLOCK)
}

type metadataDir struct {
	testDir
	opErr, syncErr error
	syncs          int
}

func (d *metadataDir) Create(context.Context, *fuse.CreateRequest, *fuse.CreateResponse) (fs.Node, fs.Handle, error) {
	return testFile{}, testFile{}, d.opErr
}

func (d *metadataDir) Mkdir(context.Context, *fuse.MkdirRequest) (fs.Node, error) {
	return testDir{}, d.opErr
}

func (d *metadataDir) Symlink(context.Context, *fuse.SymlinkRequest) (fs.Node, error) {
	return testFile{}, d.opErr
}

func (d *metadataDir) Rename(context.Context, *fuse.RenameRequest, fs.Node) error {
	return d.opErr
}

func (d *metadataDir) Remove(context.Context, *fuse.RemoveRequest) error { return d.opErr }

func (d *metadataDir) Fsync(context.Context, *fuse.FsyncRequest) error {
	d.syncs++
	return d.syncErr
}

func TestBatchCreates(t *testing.T) {
	for _, op := range []string{"create", "mkdir", "symlink"} {
		t.Run(op, func(t *testing.T) {
			db, err := openXattrs(t.TempDir())
			require.NoError(t, err)
			defer db.Close()
			dir := &metadataDir{opErr: syscall.EACCES}
			s := server{
				fs: testFS{}, attrs: db, currentUser: func(context.Context) (string, error) { return "alice", nil },
				nodes: map[uint64]*node{rootID: {Node: dir}},
				ids:   make(map[entry]uint64),
			}
			ctx := t.Context()
			req := request{Op: op, ID: rootID, Name: "one", Mode: new(uint32), Target: "target"}
			require.ErrorIs(t, s.handle(ctx, req, &response{}), syscall.EACCES)
			require.Empty(t, s.dirty)

			dir.opErr = nil
			require.NoError(t, s.handle(ctx, req, &response{}))
			req.Name = "two"
			require.NoError(t, s.handle(ctx, req, &response{}))
			require.Zero(t, dir.syncs)

			flush := request{Op: "sync", ID: rootID}
			require.NoError(t, s.handle(ctx, flush, &response{}))
			require.Equal(t, 1, dir.syncs)
			require.Empty(t, s.dirty)
		})
	}
}

func TestRenameWithFailedSync(t *testing.T) {
	db, err := openXattrs(t.TempDir())
	require.NoError(t, err)
	defer db.Close()
	dir := &metadataDir{opErr: syscall.EACCES, syncErr: syscall.ENOSPC}
	s := server{
		fs: testFS{}, attrs: db, currentUser: func(context.Context) (string, error) { return "alice", nil },
		nodes: map[uint64]*node{
			rootID: {Node: dir},
			4:      {Node: testFile{}, parent: rootID, name: "old"},
			6:      {Node: testFile{}, parent: rootID, name: "new"},
		},
		ids: map[entry]uint64{{rootID, "old"}: 4, {rootID, "new"}: 6},
	}
	ctx := t.Context()
	tag := request{Op: "setxattr", ID: 4, Xattr: "tag", Policy: "set", Data: []byte("blue")}
	require.NoError(t, s.handle(ctx, tag, &response{}))
	move := request{Op: "rename", ID: rootID, Name: "old", NewParent: rootID, NewName: "new"}
	require.ErrorIs(t, s.handle(ctx, move, &response{}), syscall.EACCES)
	require.Equal(t, uint64(6), s.ids[entry{rootID, "new"}])
	require.Empty(t, s.dirty)

	dir.opErr = nil
	require.NoError(t, s.handle(ctx, move, &response{}))
	require.Zero(t, dir.syncs)
	require.NotContains(t, s.ids, entry{rootID, "old"})
	require.Equal(t, uint64(4), s.ids[entry{rootID, "new"}])
	require.Equal(t, "new", s.node(4).name)
	var out response
	require.NoError(t, s.handle(ctx, request{Op: "getxattr", ID: 4, Xattr: "tag"}, &out))
	require.Equal(t, tag.Data, out.Data)
	require.ErrorIs(t, s.handle(ctx, request{Op: "sync", ID: rootID}, &response{}), syscall.ENOSPC)
}

func TestRemoveWithFailedSync(t *testing.T) {
	db, err := openXattrs(t.TempDir())
	require.NoError(t, err)
	defer db.Close()
	dir := &metadataDir{opErr: syscall.EACCES, syncErr: syscall.ENOSPC}
	key := entry{rootID, "file"}
	s := server{
		fs: testFS{}, attrs: db, currentUser: func(context.Context) (string, error) { return "alice", nil },
		nodes: map[uint64]*node{
			rootID: {Node: dir},
			4:      {Node: testFile{}, parent: rootID, name: "file"},
		},
		ids: map[entry]uint64{key: 4},
	}
	ctx := t.Context()
	tag := request{Op: "setxattr", ID: 4, Xattr: "tag", Policy: "set", Data: []byte("blue")}
	require.NoError(t, s.handle(ctx, tag, &response{}))
	remove := request{Op: "remove", ID: rootID, Name: "file"}
	require.ErrorIs(t, s.handle(ctx, remove, &response{}), syscall.EACCES)
	require.Equal(t, uint64(4), s.ids[key])
	require.Empty(t, s.dirty)
	get := request{Op: "getxattr", ID: 4, Xattr: "tag"}
	var out response
	require.NoError(t, s.handle(ctx, get, &out))
	require.Equal(t, tag.Data, out.Data)

	dir.opErr = nil
	require.NoError(t, s.handle(ctx, remove, &response{}))
	require.Zero(t, dir.syncs)
	require.NotContains(t, s.ids, key)
	require.NotNil(t, s.node(4), "existing open handles must still work")

	// A replacement at the same path must not inherit the removed file's tag.
	replacement, err := s.child(ctx, rootID, "file", numberedFile{inode: 3})
	require.NoError(t, err)
	get.ID = replacement.ID
	require.ErrorIs(t, s.handle(ctx, get, &response{}), syscall.ENOATTR)

	flush := request{Op: "sync", ID: rootID}
	require.ErrorIs(t, s.handle(ctx, flush, &response{}), syscall.ENOSPC)
	dir.syncErr = nil
	require.NoError(t, s.handle(ctx, flush, &response{}))
	require.Empty(t, s.dirty)
}

func TestRmdirWithFailedXattrCleanup(t *testing.T) {
	db, err := openXattrs(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, db.Close())
	key := entry{rootID, "dir"}
	dir := &metadataDir{}
	s := server{
		fs: testFS{}, attrs: db, currentUser: func(context.Context) (string, error) { return "alice", nil },
		nodes: map[uint64]*node{
			rootID: {Node: dir},
			4:      {Node: testDir{}, parent: rootID, name: "dir"},
		},
		ids: map[entry]uint64{key: 4},
	}
	remove := request{Op: "rmdir", ID: rootID, Name: "dir"}
	require.NoError(t, s.handle(t.Context(), remove, &response{}))
	require.NotContains(t, s.ids, key)
	require.Zero(t, dir.syncs)
	require.Contains(t, s.dirty, uint64(rootID))
}

func TestLocalXattrs(t *testing.T) {
	dir := t.TempDir()
	user := "alice"
	db, err := openXattrs(dir)
	require.NoError(t, err)
	s := server{
		fs: testFS{}, attrs: db,
		currentUser: func(context.Context) (string, error) { return user, nil },
		nodes: map[uint64]*node{
			3: {Node: testDir{}, parent: rootID, name: "dir"},
			4: {Node: testFile{}, parent: 3, name: "file"},
		},
		ids: map[entry]uint64{{rootID, "dir"}: 3, {3, "file"}: 4},
	}
	defer func() { require.NoError(t, s.attrs.Close()) }()
	call := func(op, policy string, data []byte, want syscall.Errno) response {
		t.Helper()
		var out response
		r := request{Op: op, ID: 4, Xattr: "test", Policy: policy, Data: data}
		require.Equal(t, want, errno(s.handle(t.Context(), r, &out)))
		return out
	}
	call("getxattr", "", nil, syscall.ENOATTR)
	call("setxattr", "replace", nil, syscall.ENOATTR)
	call("setxattr", "create", []byte{}, 0)
	call("setxattr", "create", []byte{}, syscall.EEXIST)
	require.Empty(t, call("getxattr", "", nil, 0).Data)
	value := []byte{0, 255, 1}
	call("setxattr", "replace", value, 0)
	require.Equal(t, []string{"test"}, call("listxattr", "", nil, 0).Xattrs)
	user = "bob"
	call("getxattr", "", nil, syscall.ENOATTR)
	user = "alice"

	src, err := s.xattrPath(t.Context(), 3)
	require.NoError(t, err)
	delete(s.ids, entry{rootID, "dir"})
	s.nodes[3].name = "moved"
	s.ids[entry{rootID, "moved"}] = 3
	dst, err := s.xattrPath(t.Context(), 3)
	require.NoError(t, err)
	require.NoError(t, s.moveXattrs(src, dst))
	require.NoError(t, s.attrs.Close())
	s.attrs, err = openXattrs(dir)
	require.NoError(t, err)
	require.Equal(t, value, call("getxattr", "", nil, 0).Data)
	call("setxattr", "delete", nil, 0)
	call("setxattr", "delete", nil, syscall.ENOATTR)
	call("setxattr", "set", value, 0)
	require.NoError(t, s.moveXattrs(nil, dst))
	call("getxattr", "", nil, syscall.ENOATTR)
}

type quarantinedFile struct {
	testFile
	value []byte
}

func (f *quarantinedFile) Getxattr(_ context.Context, _ *fuse.GetxattrRequest, out *fuse.GetxattrResponse) error {
	if f.value == nil {
		return fuse.ENOATTR
	}
	out.Xattr = f.value
	return nil
}

func (f *quarantinedFile) Setxattr(_ context.Context, r *fuse.SetxattrRequest) error {
	f.value = r.Xattr
	return nil
}

func (f *quarantinedFile) Removexattr(context.Context, *fuse.RemovexattrRequest) error {
	f.value = nil
	return nil
}

func TestQuarantineUsesKBFS(t *testing.T) {
	file := &quarantinedFile{value: []byte("original")}
	db, err := openXattrs(t.TempDir())
	require.NoError(t, err)
	defer db.Close()
	s := server{
		fs: testFS{}, attrs: db, currentUser: func(context.Context) (string, error) { return "alice", nil },
		nodes: map[uint64]*node{rootID: {Node: file}},
	}
	ctx := t.Context()
	var out response
	require.NoError(t, s.handle(ctx, request{Op: "listxattr", ID: rootID}, &out))
	require.Equal(t, []string{quarantine}, out.Xattrs)
	r := request{Op: "setxattr", ID: rootID, Xattr: quarantine, Policy: "replace", Data: []byte("updated")}
	require.NoError(t, s.handle(ctx, r, &response{}))
	require.Equal(t, r.Data, file.value)
	r.Policy = "delete"
	require.NoError(t, s.handle(ctx, r, &response{}))
	require.Nil(t, file.value)
	r.Op = "getxattr"
	require.Equal(t, syscall.ENOATTR, errno(s.handle(ctx, r, &response{})))
}

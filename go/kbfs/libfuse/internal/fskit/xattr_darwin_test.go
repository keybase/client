// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package fskit

import (
	"context"
	"syscall"
	"testing"

	"bazil.org/fuse"
	"bazil.org/fuse/fs"
	"github.com/stretchr/testify/require"
)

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
			dir := &metadataDir{opErr: syscall.EACCES}
			s := server{
				fs:    testFS{},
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
	dir := &metadataDir{opErr: syscall.EACCES, syncErr: syscall.ENOSPC}
	s := server{
		fs: testFS{},
		nodes: map[uint64]*node{
			rootID: {Node: dir},
			4:      {Node: &quarantinedFile{}, parent: rootID, name: "old"},
			6:      {Node: testFile{}, parent: rootID, name: "new"},
		},
		ids: map[entry]uint64{{rootID, "old"}: 4, {rootID, "new"}: 6},
	}
	ctx := t.Context()
	set := request{Op: "setxattr", ID: 4, Xattr: quarantine, Policy: "set", Data: []byte("marker")}
	require.NoError(t, s.handle(ctx, set, &response{}))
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
	require.NoError(t, s.handle(ctx, request{Op: "getxattr", ID: 4, Xattr: quarantine}, &out))
	require.Equal(t, set.Data, out.Data)
	require.ErrorIs(t, s.handle(ctx, request{Op: "sync", ID: rootID}, &response{}), syscall.ENOSPC)
}

func TestRemoveWithFailedSync(t *testing.T) {
	dir := &metadataDir{opErr: syscall.EACCES, syncErr: syscall.ENOSPC}
	key := entry{rootID, "file"}
	s := server{
		fs: testFS{},
		nodes: map[uint64]*node{
			rootID: {Node: dir},
			4:      {Node: &quarantinedFile{}, parent: rootID, name: "file"},
		},
		ids: map[entry]uint64{key: 4},
	}
	ctx := t.Context()
	set := request{Op: "setxattr", ID: 4, Xattr: quarantine, Policy: "set", Data: []byte("marker")}
	require.NoError(t, s.handle(ctx, set, &response{}))
	remove := request{Op: "remove", ID: rootID, Name: "file"}
	require.ErrorIs(t, s.handle(ctx, remove, &response{}), syscall.EACCES)
	require.Equal(t, uint64(4), s.ids[key])
	require.Empty(t, s.dirty)
	get := request{Op: "getxattr", ID: 4, Xattr: quarantine}
	var out response
	require.NoError(t, s.handle(ctx, get, &out))
	require.Equal(t, set.Data, out.Data)

	dir.opErr = nil
	require.NoError(t, s.handle(ctx, remove, &response{}))
	require.Zero(t, dir.syncs)
	require.NotContains(t, s.ids, key)
	require.NotNil(t, s.node(4), "existing open handles must still work")

	// A replacement at the same path must not inherit the removed file's quarantine value.
	replacement, err := s.child(ctx, rootID, "file", &quarantinedFile{})
	require.NoError(t, err)
	get.ID = replacement.ID
	require.Equal(t, syscall.ENOATTR, errno(s.handle(ctx, get, &response{})))

	flush := request{Op: "sync", ID: rootID}
	require.ErrorIs(t, s.handle(ctx, flush, &response{}), syscall.ENOSPC)
	dir.syncErr = nil
	require.NoError(t, s.handle(ctx, flush, &response{}))
	require.Empty(t, s.dirty)
}

func TestBatchRmdir(t *testing.T) {
	key := entry{rootID, "dir"}
	dir := &metadataDir{}
	s := server{
		fs: testFS{},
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

type quarantinedFile struct {
	testFile
	value []byte
}

func (*quarantinedFile) HandlesQuarantine() bool { return true }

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
	file := &quarantinedFile{}
	s := server{fs: testFS{}, nodes: map[uint64]*node{rootID: {Node: file}}}
	call := func(op, policy string, data []byte, want syscall.Errno) response {
		t.Helper()
		var out response
		r := request{Op: op, ID: rootID, Xattr: quarantine, Policy: policy, Data: data}
		require.Equal(t, want, errno(s.handle(t.Context(), r, &out)))
		return out
	}
	require.Empty(t, call("listxattr", "", nil, 0).Xattrs)
	call("getxattr", "", nil, syscall.ENOATTR)
	call("setxattr", "replace", nil, syscall.ENOATTR)
	call("setxattr", "create", []byte{}, 0)
	call("setxattr", "create", []byte{}, syscall.EEXIST)
	require.Empty(t, call("getxattr", "", nil, 0).Data)
	value := []byte{0, 255, 1}
	call("setxattr", "replace", value, 0)
	require.Equal(t, []string{quarantine}, call("listxattr", "", nil, 0).Xattrs)
	require.Equal(t, value, call("getxattr", "", nil, 0).Data)
	call("setxattr", "delete", nil, 0)
	call("setxattr", "delete", nil, syscall.ENOATTR)
	call("getxattr", "", nil, syscall.ENOATTR)
	require.Empty(t, call("listxattr", "", nil, 0).Xattrs)
	for _, name := range []string{"com.apple.provenance", "com.apple.ResourceFork"} {
		r := request{Op: "setxattr", ID: rootID, Xattr: name, Policy: "set", Data: value}
		require.ErrorIs(t, s.handle(t.Context(), r, &response{}), syscall.ENOTSUP)
	}
	require.Nil(t, file.value)
}

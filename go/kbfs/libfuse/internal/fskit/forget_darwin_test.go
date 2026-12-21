// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package fskit

import (
	"context"
	"syscall"
	"testing"
	"time"

	"bazil.org/fuse"
	"bazil.org/fuse/fs"
	"github.com/stretchr/testify/require"
)

type forgetFile struct {
	numberedFile
	forgotten int
}

func (f *forgetFile) Forget() { f.forgotten++ }

type forgetDir struct {
	metadataDir
	file      *forgetFile
	forgotten int
}

func (d *forgetDir) Forget() { d.forgotten++ }
func (d *forgetDir) Lookup(context.Context, *fuse.LookupRequest, *fuse.LookupResponse) (fs.Node, error) {
	return d.file, nil
}
func (d *forgetDir) ReadDirAll(context.Context) ([]fuse.Dirent, error) {
	return []fuse.Dirent{{Name: "file", Type: fuse.DT_File}}, nil
}

func TestForgetLookup(t *testing.T) {
	file := &forgetFile{numberedFile: numberedFile{inode: 42}}
	dir := &forgetDir{file: file}
	s := server{fs: testFS{}, nodes: map[uint64]*node{rootID: {Node: testDir{}}}}
	ctx := t.Context()
	parent, err := s.child(ctx, rootID, "dir", dir)
	require.NoError(t, err)
	id := s.reserveIDLocked(s.nodes[parent.ID], "file")
	for range 3 {
		a, err := s.child(ctx, parent.ID, "file", nil)
		require.NoError(t, err)
		require.Equal(t, id, a.ID)
	}
	forget := func(id, count uint64) {
		t.Helper()
		require.NoError(t, s.handle(ctx, request{Op: "forget", ID: id, Lookups: count}, &response{}))
	}
	// The last lookup may already be on its way to a new Swift item.
	forget(id, 2)
	require.Zero(t, file.forgotten)
	require.NoError(t, s.handle(ctx, request{Op: "getattr", ID: id}, &response{}))
	forget(parent.ID, 1)
	require.Zero(t, dir.forgotten)
	path, err := s.pathComponents(id)
	require.NoError(t, err)
	require.Equal(t, []string{"dir", "file"}, path)
	forget(id, 1)
	require.Equal(t, 1, file.forgotten)
	require.Equal(t, 1, dir.forgotten)
	require.Len(t, s.nodes, 1)
	require.Empty(t, s.nodes[rootID].names)
	require.Equal(t, itemID(42), s.aliases.resolve(itemID(42)))
	require.ErrorIs(t, s.handle(ctx, request{Op: "getattr", ID: id}, &response{}), syscall.ESTALE)
}

func TestForgetListing(t *testing.T) {
	dir := &forgetDir{file: &forgetFile{numberedFile: numberedFile{inode: 42}}}
	s := server{fs: testFS{}, nodes: map[uint64]*node{rootID: {Node: dir}}}
	ctx := t.Context()
	list := func(namesOnly bool) uint64 {
		t.Helper()
		var out response
		require.NoError(t, s.handle(ctx, request{Op: "readdir", ID: rootID, NamesOnly: namesOnly}, &out))
		require.Len(t, out.Entries, 1)
		return out.Entries[0].ID
	}
	id := list(true)
	require.Equal(t, id, list(false))
	require.Equal(t, 1, dir.file.forgotten)
	require.Len(t, s.nodes, 1)
	a, err := s.child(ctx, rootID, "file", nil)
	require.NoError(t, err)
	require.Equal(t, id, a.ID)
	require.Equal(t, id, list(false))
	require.Equal(t, 1, dir.file.forgotten)
	require.NoError(t, s.handle(ctx, request{Op: "forget", ID: id, Lookups: 1}, &response{}))
	require.Equal(t, 2, dir.file.forgotten)
}

func TestForgetReplacedFile(t *testing.T) {
	ctx := t.Context()
	s := server{fs: testFS{}, nodes: map[uint64]*node{rootID: {Node: &metadataDir{}}}}
	old, err := s.child(ctx, rootID, "old", numberedFile{inode: 41})
	require.NoError(t, err)
	replaced, err := s.child(ctx, rootID, "new", numberedFile{inode: 42})
	require.NoError(t, err)
	require.NoError(t, s.handle(ctx, request{Op: "rename", ID: rootID, Name: "old", NewName: "new", NewParent: rootID}, &response{}))
	require.NoError(t, s.handle(ctx, request{Op: "forget", ID: replaced.ID, Lookups: 1}, &response{}))
	require.Equal(t, old.ID, s.nodes[rootID].names["new"])
	require.Nil(t, s.node(replaced.ID))
}

type blockingLookup struct {
	forgetDir
	started, proceed chan struct{}
}

func (d *blockingLookup) Lookup(context.Context, *fuse.LookupRequest, *fuse.LookupResponse) (fs.Node, error) {
	close(d.started)
	<-d.proceed
	return d.file, nil
}

func TestForgetDuringLookup(t *testing.T) {
	file := &forgetFile{numberedFile: numberedFile{inode: 42}}
	dir := &blockingLookup{forgetDir: forgetDir{file: file}, started: make(chan struct{}), proceed: make(chan struct{})}
	s := server{fs: testFS{}, nodes: map[uint64]*node{rootID: {Node: dir}}}
	ctx := t.Context()
	a, err := s.child(ctx, rootID, "file", file)
	require.NoError(t, err)
	done := make(chan error, 2)
	go func() { done <- s.handle(ctx, request{Op: "lookup", ID: rootID, Name: "file"}, &response{}) }()
	<-dir.started
	go func() { done <- s.handle(ctx, request{Op: "forget", ID: a.ID, Lookups: 1}, &response{}) }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(time.Second):
		close(dir.proceed)
		t.Fatal("forget stalled behind another lookup")
	}
	_, err = s.child(ctx, rootID, "other", numberedFile{inode: 43})
	require.NoError(t, err)
	close(dir.proceed)
	require.NoError(t, <-done)
	require.Zero(t, file.forgotten)
	require.NotNil(t, s.node(a.ID))

	// The deferred forget must have run exactly once. Only the lookup
	// that just returned should still hold the file.
	require.NoError(t, s.handle(ctx, request{Op: "forget", ID: a.ID, Lookups: 1}, &response{}))
	require.Equal(t, 1, file.forgotten)
	require.Nil(t, s.node(a.ID))
}

func TestForgetDirtyFile(t *testing.T) {
	f := &syncFile{err: syscall.ENOSPC}
	s := server{fs: testFS{}, nodes: map[uint64]*node{rootID: {Node: &metadataDir{}}}}
	ctx := t.Context()
	a, err := s.child(ctx, rootID, "file", f)
	require.NoError(t, err)
	call := func(r request) error { return s.handle(ctx, r, &response{}) }
	require.NoError(t, call(request{Op: "remove", ID: rootID, Name: "file"}))
	for range 2 {
		require.NoError(t, call(request{Op: "write", ID: a.ID, Data: []byte("data")}))
	}
	require.NoError(t, call(request{Op: "forget", ID: a.ID, Lookups: 1}))
	require.Zero(t, f.syncs)
	require.ErrorIs(t, call(request{Op: "sync", ID: rootID}), syscall.ENOSPC)
	require.Nil(t, s.node(a.ID))
	require.Contains(t, s.dirty, a.ID)
	f.err = nil
	require.NoError(t, call(request{Op: "sync", ID: rootID}))
	require.Equal(t, 2, f.syncs)
	require.Empty(t, s.dirty)
}

// Moving a live child also moves the reference that keeps its path usable.
func TestForgetAfterMove(t *testing.T) {
	for _, remote := range []bool{true, false} {
		s := server{fs: testFS{}, nodes: map[uint64]*node{rootID: {Node: testDir{}}}}
		ctx := t.Context()
		child := func(parent uint64, name string, n fs.Node) uint64 {
			a, err := s.child(ctx, parent, name, n)
			require.NoError(t, err)
			return a.ID
		}
		before := child(rootID, "a", &forgetDir{})
		after := child(rootID, "b", &forgetDir{})
		f := numberedFile{inode: 44}
		id := child(before, "file", f)
		count := uint64(1)
		if remote {
			require.Equal(t, id, child(after, "file", f))
			count++
		} else {
			require.NoError(t, s.handle(ctx, request{Op: "rename", ID: before, Name: "file", NewParent: after, NewName: "file"}, &response{}))
		}
		s.forget(before, 1, false)
		s.forget(after, 1, false)
		require.Nil(t, s.node(before))
		path, err := s.pathComponents(id)
		require.NoError(t, err)
		require.Equal(t, []string{"b", "file"}, path)
		s.forget(id, count, false)
		require.Len(t, s.nodes, 1)
	}
}

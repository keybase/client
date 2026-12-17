// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package fskit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"bazil.org/fuse"
	"bazil.org/fuse/fs"
	"github.com/keybase/client/go/kbfs/ldbutils"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/storage"
	"github.com/syndtr/goleveldb/leveldb/util"
)

func openXattrs(storageRoot string) (*ldbutils.LevelDb, error) {
	if storageRoot == "" {
		return nil, syscall.EINVAL
	}
	dir := filepath.Join(storageRoot, "kbfs_fskit_xattrs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	stor, err := storage.OpenFile(dir, false)
	if err != nil {
		return nil, err
	}
	return ldbutils.OpenLevelDbWithOptions(stor, nil)
}

// Inode numbers change on remount and block IDs change on write. Index this
// Mac's metadata by account and path, hashing each component so the database
// doesn't contain plaintext KBFS paths. Prefix 1 denotes a child, 0 an xattr.
func childPath(parent []byte, name string) []byte {
	h := sha256.Sum256([]byte(name))
	return slices.Concat(parent, []byte{1}, h[:])
}

func (s *server) xattrPath(ctx context.Context, id uint64) ([]byte, error) {
	user, err := s.currentUser(ctx)
	if err != nil {
		return nil, err
	}
	names, err := s.pathComponents(id)
	if err != nil {
		return nil, err
	}
	key := childPath(nil, user)
	for _, name := range names {
		key = childPath(key, name)
	}
	return key, nil
}

// A directory rename moves all its descendants' metadata in one batch.
// A nil source clears a removed or newly created path, including old values
// left by a file that was deleted while this Mac was offline.
func (s *server) moveXattrs(src, dst []byte) error {
	if bytes.Equal(src, dst) {
		return nil
	}
	var batch leveldb.Batch
	for _, prefix := range [][]byte{dst, src} {
		if prefix == nil {
			continue
		}
		it := s.attrs.NewIterator(util.BytesPrefix(prefix), nil)
		for it.Next() {
			batch.Delete(it.Key())
			if bytes.Equal(prefix, src) {
				batch.Put(slices.Concat(dst, it.Key()[len(src):]), it.Value())
			}
		}
		it.Release()
		if err := it.Error(); err != nil {
			return err
		}
	}
	if batch.Len() == 0 {
		return nil
	}
	return s.attrs.Write(&batch, &opt.WriteOptions{Sync: true})
}

const quarantine = "com.apple.quarantine"

type quarantineHandler interface {
	fs.NodeGetxattrer
	fs.NodeSetxattrer
	fs.NodeRemovexattrer
}

// KBFS supplies content-specific quarantine on shared folders. Its handler
// takes precedence even when it reports an explicitly removed attribute.
func readQuarantine(ctx context.Context, n fs.Node) (quarantineHandler, []byte, error) {
	h, ok := n.(quarantineHandler)
	if !ok {
		return nil, nil, nil
	}
	var resp fuse.GetxattrResponse
	err := h.Getxattr(ctx, &fuse.GetxattrRequest{Name: quarantine}, &resp)
	if errno(err) == syscall.ENOTSUP {
		return nil, nil, nil
	}
	return h, resp.Xattr, err
}

func (s *server) xattr(ctx context.Context, r request, out *response) error {
	path, err := s.xattrPath(ctx, r.ID)
	if err != nil {
		return err
	}
	prefix := append(path, 0)
	var handler quarantineHandler
	var value []byte
	if r.Xattr == quarantine || r.Op == "listxattr" {
		handler, value, err = readQuarantine(ctx, s.node(r.ID).Node)
		if err != nil && errno(err) != syscall.ENOATTR {
			return err
		}
	}
	if r.Op == "listxattr" {
		it := s.attrs.NewIterator(util.BytesPrefix(prefix), nil)
		defer it.Release()
		for it.Next() {
			name := string(it.Key()[len(prefix):])
			if name != quarantine || handler == nil {
				out.Xattrs = append(out.Xattrs, name)
			}
		}
		if handler != nil && err == nil {
			out.Xattrs = append(out.Xattrs, quarantine)
		}
		return it.Error()
	}
	if r.Xattr == "" || strings.ContainsRune(r.Xattr, 0) {
		return syscall.EINVAL
	}
	key := append(prefix, r.Xattr...)
	if handler == nil {
		value, err = s.attrs.Get(key, nil)
		if errors.Is(err, leveldb.ErrNotFound) {
			err = syscall.ENOATTR
		} else if err != nil {
			return err
		}
	}
	if r.Op == "getxattr" {
		out.Data = value
		return err
	}
	switch r.Policy {
	case "create":
		if err == nil {
			return syscall.EEXIST
		}
	case "replace", "delete":
		if err != nil {
			return err
		}
	case "set":
	default:
		return syscall.EINVAL
	}
	opts := &opt.WriteOptions{Sync: true}
	if r.Policy == "delete" {
		if handler != nil {
			return handler.Removexattr(ctx, &fuse.RemovexattrRequest{Name: quarantine})
		}
		return s.attrs.Delete(key, opts)
	}
	if r.Data == nil {
		return syscall.EINVAL
	}
	if len(r.Data) > 8<<20 {
		return syscall.E2BIG
	}
	if handler != nil {
		return handler.Setxattr(ctx, &fuse.SetxattrRequest{Name: quarantine, Xattr: r.Data})
	}
	return s.attrs.Put(key, r.Data, opts)
}

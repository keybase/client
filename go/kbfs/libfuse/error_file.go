// Copyright 2016 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.
//
//go:build !windows

package libfuse

import (
	"context"
	"sync"
	"time"

	"bazil.org/fuse"

	"github.com/keybase/client/go/kbfs/libfs"
)

// NewErrorFile returns a special read file that contains a text
// representation of the last few KBFS errors.
func NewErrorFile(fs *FS, entryValid *time.Duration) *SpecialReadFile {
	*entryValid = 0
	return &SpecialReadFile{read: libfs.GetEncodedErrors(fs.config)}
}

// FSKit caps reads at the size advertised by Attr. Refresh on a plain
// stat, but once reading starts keep that JSON through the last close.
type errorSnapshot struct {
	mu      sync.Mutex
	encode  func(context.Context) ([]byte, time.Time, error)
	data    []byte
	mtime   time.Time
	reading bool
}

func (f *errorSnapshot) ReadAll(ctx context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, err := f.readLocked(ctx)
	f.reading = err == nil
	return data, err
}

func (f *errorSnapshot) readLocked(ctx context.Context) ([]byte, error) {
	if f.data == nil {
		data, mtime, err := f.encode(ctx)
		if err != nil {
			return nil, err
		}
		f.data, f.mtime = data, mtime
	}
	return f.data, nil
}

func (f *errorSnapshot) Attr(ctx context.Context, a *fuse.Attr) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.reading {
		f.data = nil
	}
	data, err := f.readLocked(ctx)
	if err != nil {
		return err
	}
	a.Mode = 0o444
	a.Size = uint64(len(data))
	a.Mtime, a.Ctime = f.mtime, f.mtime
	return nil
}

func (f *errorSnapshot) Release(context.Context, *fuse.ReleaseRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data = nil
	f.reading = false
	return nil
}

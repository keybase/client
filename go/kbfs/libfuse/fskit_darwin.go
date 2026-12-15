// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package libfuse

import (
	"context"
	"errors"
	"fmt"
	"os"

	fusefs "bazil.org/fuse/fs"

	"github.com/keybase/client/go/install/libnativeinstaller"
	"github.com/keybase/client/go/kbfs/idutil"
	"github.com/keybase/client/go/kbfs/libfs"
	"github.com/keybase/client/go/kbfs/libfuse/internal/fskit"
	"github.com/keybase/client/go/kbfs/libkbfs"
	"github.com/keybase/client/go/logger"
)

func startMounting(ctx context.Context,
	kbCtx libkbfs.Context, config libkbfs.Config, options StartOptions,
	log logger.Logger, mi *libfs.MountInterrupter,
) error {
	if !options.PlatformParams.UseFSKit {
		return startFuseMounting(ctx, kbCtx, config, options, log, mi)
	}
	if options.PlatformParams.UseSystemFuse || options.PlatformParams.UseLocal {
		return errors.New("-use-fskit is incompatible with -use-system-fuse and -local-experimental")
	}

	// macOS removes the mount directory under /Volumes on eject. Ask the
	// existing Keybase helper to recreate only the per-user default.
	if options.MountPoint == kbCtx.GetEnv().GetMountDirDefault() {
		if _, err := os.Lstat(options.MountPoint); errors.Is(err, os.ErrNotExist) {
			if err := libnativeinstaller.InstallMountDir(kbCtx.GetRunMode(), log); err != nil {
				return fmt.Errorf("create FSKit mount directory %q: %w", options.MountPoint, err)
			}
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fs := NewFS(config, nil, options.KbfsParams.Debug, options.PlatformParams)
	m, err := fs.newFSKitMount(ctx, options.MountPoint, config.StorageRoot())
	if err != nil {
		return err
	}
	defer m.Close()
	fs.LaunchNotificationProcessor(ctx)
	fs.remoteStatus.Init(ctx, fs.log, config, fs)
	if err := mi.MountAndSetUnmount(m); err != nil {
		return err
	}
	err = m.Wait()
	_ = mi.Done()
	return err
}

// IsFolderList identifies directories where Remove only changes favorites.
func (*FS) IsFolderList(n fusefs.Node) bool {
	_, ok := n.(*FolderList)
	return ok
}

func (fs *FS) newFSKitMount(ctx context.Context, target, storageRoot string) (*fskit.Mount, error) {
	currentUser := func(ctx context.Context) (string, error) {
		session, err := idutil.GetCurrentSessionIfPossible(ctx, fs.config.KBPKI(), true)
		return session.UID.String(), err
	}
	m, err := fskit.New(ctx, fs, target, storageRoot, currentUser, fs.queueNotification)
	if err != nil {
		return nil, err
	}
	fs.invalidateFSKit = func(n fusefs.Node) {
		var inode uint64
		switch n := n.(type) {
		case *File:
			n.eiCache.destroy()
			inode = n.inode
		case *Dir:
			inode = n.inode
		case *TLF:
			inode = n.inode
		case *FolderList:
			inode = n.inode
		default:
			return
		}
		if err := m.Invalidate(inode); err != nil {
			fs.log.CWarningf(ctx, "FSKit invalidate inode %d: %v", inode, err)
		}
	}
	return m, nil
}

// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package libfuse

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	fusefs "bazil.org/fuse/fs"

	"github.com/keybase/client/go/install/libnativeinstaller"
	"github.com/keybase/client/go/kbfs/idutil"
	"github.com/keybase/client/go/kbfs/libfs"
	"github.com/keybase/client/go/kbfs/libfuse/internal/fskit"
	"github.com/keybase/client/go/kbfs/libkbfs"
	"github.com/keybase/client/go/kbfs/sysutils"
	"github.com/keybase/client/go/logger"
	kbmount "github.com/keybase/client/go/mounter"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/keybase/client/go/utils"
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

	for attempt := 0; ; attempt++ {
		if options.ForceMount {
			if err := recoverFSKitMount(options.MountPoint); err != nil {
				return err
			}
		}
		// The default directory is missing both after eject and on a fresh
		// install. Creating it can prompt for administrator authorization.
		if options.MountPoint == kbCtx.GetEnv().GetMountDirDefault() {
			if _, err := os.Lstat(options.MountPoint); errors.Is(err, os.ErrNotExist) {
				exe, err := utils.BinPath()
				if err != nil {
					return err
				}
				status, err := libnativeinstaller.FSKitStatus(sysutils.BundledFSKitPath(exe))
				if err != nil {
					log.Warning("Skipping FSKit mount directory creation: %v", err)
					return err
				}
				if status != keybase1.FSKitStatus_ENABLED {
					log.Debug("Skipping FSKit mount directory creation: %s", status)
					return fmt.Errorf("KeybaseFS is not enabled: %s", status)
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := libnativeinstaller.InstallMountDir(kbCtx.GetRunMode(), log); err != nil {
					return fmt.Errorf("create FSKit mount directory %q: %w", options.MountPoint, err)
				}
			}
		}
		// A failed load may already have closed the pipes. Retry once with
		// a fresh server, never after a successfully mounted volume exits.
		mounted, err := serveFSKit(ctx, config, options, mi)
		if mounted || !options.ForceMount || attempt > 0 || ctx.Err() != nil {
			return err
		}
		log.Warning("Retrying FSKit mount after %v", err)
	}
}

func recoverFSKitMount(dir string) error {
	source, err := kbmount.FSKitMountSource(dir)
	if err != nil || source == "" {
		return err
	}
	// stat on a dead mount can still hit the kernel cache. A nonblocking
	// writer on the request FIFO succeeds only while KBFS has a reader.
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "file" || u.Host != "" || !strings.HasPrefix(filepath.Base(u.Path), "kbfs-") {
		return syscall.EBUSY
	}
	entries, err := os.ReadDir(u.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeNamedPipe == 0 || !strings.HasPrefix(entry.Name(), "requests") {
			continue
		}
		pipe, err := os.OpenFile(filepath.Join(u.Path, entry.Name()),
			os.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err == nil {
			pipe.Close()
			return syscall.EBUSY
		}
		if !errors.Is(err, syscall.ENXIO) && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return kbmount.UnmountFSKit(dir, source, true)
}

func serveFSKit(ctx context.Context, config libkbfs.Config, options StartOptions,
	mi *libfs.MountInterrupter,
) (mounted bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fs := NewFS(config, nil, options.KbfsParams.Debug, options.PlatformParams)
	m, err := fs.newFSKitMount(ctx, options.MountPoint, config.StorageRoot())
	if err != nil {
		return false, err
	}
	m.ForceMount = options.ForceMount
	defer m.Close()
	fs.LaunchNotificationProcessor(ctx)
	fs.remoteStatus.Init(ctx, fs.log, config, fs)
	if err := mi.MountAndSetUnmount(m); err != nil {
		return false, err
	}
	err = m.Wait()
	_ = mi.Done()
	return true, err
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

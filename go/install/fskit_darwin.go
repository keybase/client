// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

//go:build darwin && !ios && cgo

package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/keybase/client/go/install/libnativeinstaller"
	"github.com/keybase/client/go/kbfs/sysutils"
	"github.com/keybase/client/go/mounter"
	"github.com/keybase/client/go/protocol/keybase1"
	"golang.org/x/sync/singleflight"
)

func fsKitMountUnavailable(err error) bool {
	var code syscall.Errno
	if !errors.As(err, &code) {
		return false
	}
	switch code {
	case syscall.ENOENT, syscall.EACCES, syscall.EIO, syscall.ENOTCONN, syscall.ENXIO,
		syscall.ENODEV, syscall.ESTALE, syscall.ETIMEDOUT, syscall.EINVAL, syscall.EPIPE:
		return true
	}
	return false
}

// A dead mount can have cached attributes. Read the uncached virtual file
// to check that KBFS still answers, even when the file is empty.
func probeFSKitMount(dir string) (bool, error) {
	path := filepath.Join(dir, ".kbfs_error")
	info, err := os.Stat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return false, nil
		}
		var file *os.File
		file, err = os.Open(path)
		if err == nil {
			defer file.Close()
			var b [1]byte
			_, err = file.Read(b[:])
			if err == nil || errors.Is(err, io.EOF) {
				return true, nil
			}
		}
	}
	if fsKitMountUnavailable(err) {
		return false, nil
	}
	return false, err
}

var fsKitProbes singleflight.Group

// A filesystem syscall can outlive its caller. Share at most one pending
// probe per mount, and never let it block a status RPC indefinitely.
func fsKitMounted(ctx context.Context, dir string) (bool, error) {
	result := fsKitProbes.DoChan(dir, func() (any, error) { return probeFSKitMount(dir) })
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-time.After(3 * time.Second):
		// A stuck probe must not prevent an explicit retry from reaching
		// the restart path. Caller cancellation still aborts the operation.
		return false, ctx.Err()
	case r := <-result:
		return r.Val.(bool), r.Err
	}
}

type fsKitSetup struct {
	mounted                     func() (bool, error)
	status                      func() (keybase1.FSKitStatus, error)
	register, settings, connect func() error
}

func (s fsKitSetup) waitForMount(ctx context.Context, wait time.Duration) (bool, error) {
	deadline := time.Now().Add(wait)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		mounted, err := s.mounted()
		remaining := time.Until(deadline)
		if mounted || err != nil || remaining <= 0 {
			return mounted, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(min(250*time.Millisecond, remaining)):
		}
	}
}

func (s fsKitSetup) run(ctx context.Context, action keybase1.FSKitAction) (keybase1.FSKitStatus, error) {
	const unavailable = keybase1.FSKitStatus_UNAVAILABLE
	var wait time.Duration
	switch action {
	case keybase1.FSKitAction_SETTINGS:
		if err := s.settings(); err != nil {
			return unavailable, err
		}
	case keybase1.FSKitAction_INITIAL_STATUS:
		// The service can see KBFS before macOS completes its initial mount.
		wait = 3 * time.Second
	case keybase1.FSKitAction_STATUS, keybase1.FSKitAction_INSTALL, keybase1.FSKitAction_RESUME:
	default:
		return unavailable, fmt.Errorf("unknown FSKit action %d", action)
	}

	if mounted, err := s.waitForMount(ctx, wait); err != nil {
		return unavailable, err
	} else if mounted {
		return keybase1.FSKitStatus_MOUNTED, nil
	}
	status, err := s.status()
	if err != nil || status == unavailable || (action != keybase1.FSKitAction_INSTALL && action != keybase1.FSKitAction_RESUME) {
		return status, err
	}
	if err := ctx.Err(); err != nil {
		return status, err
	}
	if status != keybase1.FSKitStatus_ENABLED {
		// Returning from Settings without approval must not reopen Settings.
		if action == keybase1.FSKitAction_RESUME {
			return status, nil
		}
		if status == keybase1.FSKitStatus_UNREGISTERED {
			if err := s.register(); err != nil {
				return status, err
			}
		}
		return status, s.settings()
	}
	if err := s.connect(); err != nil {
		return status, err
	}
	mounted, err := s.waitForMount(ctx, 10*time.Second)
	if err != nil {
		return status, err
	}
	if !mounted {
		return status, errors.New("KeybaseFS did not mount")
	}
	return keybase1.FSKitStatus_MOUNTED, nil
}

var fsKitInstallMu sync.Mutex

// FSKit handles Finder setup in the signed service, using only the running
// app's extension and the configured mount directory.
func FSKit(ctx context.Context, config Context, action keybase1.FSKitAction, log Log) (keybase1.FSKitStatus, error) {
	const unavailable = keybase1.FSKitStatus_UNAVAILABLE
	if action == keybase1.FSKitAction_INSTALL || action == keybase1.FSKitAction_RESUME {
		fsKitInstallMu.Lock()
		defer fsKitInstallMu.Unlock()
	}
	exe, err := BinPath()
	if err != nil {
		return unavailable, err
	}
	extension := sysutils.BundledFSKitPath(exe)
	if extension == "" {
		return unavailable, nil
	}
	dir, err := config.GetMountDir()
	if err != nil {
		return unavailable, err
	}
	if !filepath.IsAbs(dir) {
		return unavailable, errors.New("missing Keybase mount directory")
	}
	setup := fsKitSetup{
		mounted:  func() (bool, error) { return fsKitMounted(ctx, dir) },
		status:   func() (keybase1.FSKitStatus, error) { return libnativeinstaller.FSKitStatus(extension) },
		register: func() error { return exec.CommandContext(ctx, "/usr/bin/pluginkit", "-a", extension).Run() },
		settings: func() error { return libnativeinstaller.OpenFSKitSettings(ctx) },
		connect: func() error {
			// Never run the installer against a stale volume. KBFS recovers
			// the mount and recreates the directory after ejecting it.
			source, err := mounter.FSKitMountSource(dir)
			if err != nil {
				return err
			}
			if source == "" {
				// If authorization was canceled, restarting KBFS would prompt again.
				if err := libnativeinstaller.InstallMountDir(config.GetRunMode(), log); err != nil {
					return err
				}
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := InstallKBFS(config, exe, false, false, 120*time.Second, log); err != nil {
				return err
			}
			// The old probe may still be waiting on the previous filesystem.
			fsKitProbes.Forget(dir)
			return nil
		},
	}
	return setup.run(ctx, action)
}

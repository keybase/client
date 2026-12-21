// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

//go:build darwin && !ios && cgo

package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

func TestFSKitSetup(t *testing.T) {
	const (
		disabled     = keybase1.FSKitStatus_DISABLED
		enabled      = keybase1.FSKitStatus_ENABLED
		mounted      = keybase1.FSKitStatus_MOUNTED
		unregistered = keybase1.FSKitStatus_UNREGISTERED
		unavailable  = keybase1.FSKitStatus_UNAVAILABLE
	)
	for _, tc := range []struct {
		action keybase1.FSKitAction
		status keybase1.FSKitStatus
		want   keybase1.FSKitStatus
		calls  []string
	}{
		{keybase1.FSKitAction_STATUS, disabled, disabled, nil},
		{keybase1.FSKitAction_INSTALL, unavailable, unavailable, nil},
		{keybase1.FSKitAction_INSTALL, unregistered, unregistered, []string{"register", "settings"}},
		{keybase1.FSKitAction_INSTALL, disabled, disabled, []string{"settings"}},
		{keybase1.FSKitAction_RESUME, disabled, disabled, nil},
		{keybase1.FSKitAction_RESUME, unregistered, unregistered, nil},
		{keybase1.FSKitAction_INSTALL, enabled, mounted, []string{"connect"}},
		{keybase1.FSKitAction_RESUME, enabled, mounted, []string{"connect"}},
		{keybase1.FSKitAction_INSTALL, mounted, mounted, nil},
		{keybase1.FSKitAction_SETTINGS, mounted, mounted, []string{"settings"}},
	} {
		t.Run(tc.action.String()+"-"+tc.status.String(), func(t *testing.T) {
			var calls []string
			active := tc.status == mounted
			setup := fsKitSetup{
				mounted: func() (bool, error) { return active, nil },
				status: func() (keybase1.FSKitStatus, error) {
					require.False(t, active)
					return tc.status, nil
				},
				register: func() error { calls = append(calls, "register"); return nil },
				settings: func() error { calls = append(calls, "settings"); return nil },
				connect:  func() error { calls = append(calls, "connect"); active = true; return nil },
			}
			status, err := setup.run(t.Context(), tc.action)
			require.NoError(t, err)
			require.Equal(t, tc.want, status)
			require.Equal(t, tc.calls, calls)
		})
	}
}

func TestFSKitInitialMountWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		setup := fsKitSetup{
			mounted: func() (bool, error) { return time.Since(start) >= 1500*time.Millisecond, nil },
		}
		status, err := setup.run(t.Context(), keybase1.FSKitAction_INITIAL_STATUS)
		require.NoError(t, err)
		require.Equal(t, keybase1.FSKitStatus_MOUNTED, status)
		require.Equal(t, 1500*time.Millisecond, time.Since(start))

		setup.mounted = func() (bool, error) { return false, nil }
		setup.status = func() (keybase1.FSKitStatus, error) { return keybase1.FSKitStatus_ENABLED, nil }
		setup.connect = func() error { return nil }
		start = time.Now()
		_, err = setup.run(t.Context(), keybase1.FSKitAction_INITIAL_STATUS)
		require.NoError(t, err)
		require.Equal(t, 3*time.Second, time.Since(start))
		start = time.Now()
		_, err = setup.run(t.Context(), keybase1.FSKitAction_INSTALL)
		require.ErrorContains(t, err, "did not mount")
		require.Equal(t, 10*time.Second, time.Since(start))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err = setup.run(ctx, keybase1.FSKitAction_INITIAL_STATUS)
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestFSKitRetryStalledProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Simulate an outstanding read from a dead volume. A deliberate
		// retry must be able to restart KBFS before that read completes.
		const dir = "/Volumes/fskit-test-stalled"
		release := make(chan struct{})
		defer close(release)
		fsKitProbes.DoChan(dir, func() (any, error) {
			<-release
			return false, nil
		})
		connected := false
		setup := fsKitSetup{
			mounted: func() (bool, error) {
				if connected {
					return true, nil
				}
				return fsKitMounted(t.Context(), dir)
			},
			status:  func() (keybase1.FSKitStatus, error) { return keybase1.FSKitStatus_ENABLED, nil },
			connect: func() error { connected = true; return nil },
		}
		status, err := setup.run(t.Context(), keybase1.FSKitAction_INSTALL)
		require.NoError(t, err)
		require.Equal(t, keybase1.FSKitStatus_MOUNTED, status)
	})
}

func TestFSKitMountProbe(t *testing.T) {
	dir := t.TempDir()
	active, err := probeFSKitMount(dir)
	require.NoError(t, err)
	require.False(t, active)
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".kbfs_error"), nil, 0o600))
	active, err = probeFSKitMount(dir)
	require.NoError(t, err)
	require.True(t, active)
	for _, code := range []syscall.Errno{syscall.ENOENT, syscall.EACCES, syscall.EIO, syscall.ENOTCONN, syscall.ENXIO, syscall.ENODEV, syscall.ESTALE, syscall.ETIMEDOUT, syscall.EINVAL, syscall.EPIPE} {
		require.True(t, fsKitMountUnavailable(&os.PathError{Op: "read", Err: code}))
	}
	require.False(t, fsKitMountUnavailable(errors.New("something else")))
}

// Copyright 2015 Keybase, Inc. All rights reserved. Use of
// this source code is governed by the included BSD license.

//go:build darwin

package install

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/blang/semver/v4"
	"github.com/keybase/client/go/kbfs/sysutils"
	"github.com/keybase/client/go/libkb"
	"github.com/stretchr/testify/require"
)

func TestFSKitAutoInstallComponents(t *testing.T) {
	contents := t.TempDir()
	kbfs := filepath.Join(contents, "SharedSupport", "bin", "kbfs")
	basic := []string{"cli", "updater", "service", "kbfs"}
	legacy := []string{"cli", "updater", "service", "kbfs", "helper", "fuse", "mountdir", "redirector", "kbfs"}

	require.Equal(t, basic, autoInstallComponents(kbfs, func() bool { return false }))
	require.Equal(t, legacy, autoInstallComponents(kbfs, func() bool { return true }))

	// An upgrade can leave an installed but unloaded kbfuse on disk.
	require.NoError(t, os.MkdirAll(filepath.Join(contents, "Extensions", "KeybaseFS.appex"), 0o700))
	queried := false
	components := autoInstallComponents(kbfs, func() bool {
		queried = true
		return true
	})
	if sysutils.IsFSKitMac() {
		require.False(t, queried)
		require.Equal(t, basic, components)
	} else {
		require.Equal(t, legacy, components)
	}
}

func TestFSKitRelaunchAfterEject(t *testing.T) {
	tc := libkb.SetupTest(t, "TestFSKitRelaunchAfterEject", 1)
	defer tc.Cleanup()
	contents := t.TempDir()
	kbfs := filepath.Join(contents, "SharedSupport", "bin", "kbfs")
	mount := tc.G.Env.GetMountDirDefault()
	require.False(t, canRecreateFSKitMountDir(tc.G, kbfs, mount, os.ErrNotExist))
	require.NoError(t, os.MkdirAll(filepath.Join(contents, "Extensions", "KeybaseFS.appex"), 0o700))
	require.Equal(t, sysutils.IsFSKitMac(), canRecreateFSKitMountDir(tc.G, kbfs, mount, os.ErrNotExist))
	require.False(t, canRecreateFSKitMountDir(tc.G, kbfs, mount, os.ErrPermission))
	require.False(t, canRecreateFSKitMountDir(tc.G, kbfs, t.TempDir(), os.ErrNotExist))
}

func TestStopFallbackUpdater(t *testing.T) {
	tc := libkb.SetupTest(t, "TestStopFallbackUpdater", 1)
	defer tc.Cleanup()

	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	// Only the stub can be executed, even if the PID check regresses.
	t.Setenv("PATH", dir)
	const killStub = "#!/bin/sh\necho \"$1\" > \"$TMPDIR/signaled\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "kill"), []byte(killStub), 0o700))

	label := DefaultUpdaterLabel(libkb.ProductionRunMode)
	marker := filepath.Join(dir, "kbfb."+label)
	pidFile := filepath.Join(dir, "Keybase", "updater.pid")
	signaled := filepath.Join(dir, "signaled")
	require.NoError(t, os.MkdirAll(filepath.Dir(pidFile), 0o700))
	require.NoError(t, os.WriteFile(marker, []byte("1234"), 0o600))

	require.NoError(t, os.WriteFile(pidFile, []byte("5678"), 0o600))
	require.EqualError(t, stopFallbackUpdater(tc.G, testLog, label), "fallback PID mismatch")
	require.NoFileExists(t, signaled)
	require.FileExists(t, marker)

	require.NoError(t, os.WriteFile(pidFile, []byte("1234"), 0o600))
	require.NoError(t, stopFallbackUpdater(tc.G, testLog, label))
	pid, err := os.ReadFile(signaled)
	require.NoError(t, err)
	require.Equal(t, "1234\n", string(pid))
	require.NoFileExists(t, marker)
}

func TestOSVersion(t *testing.T) {
	ver, err := OSVersion()
	require.NoError(t, err)
	t.Logf("Version: %s", ver)
	require.True(t, ver.GTE(semver.MustParse("10.0.0")))
}

func TestRemoveLegacyKBNMManifests(t *testing.T) {
	homeDir := t.TempDir()
	paths, err := legacyKBNMManifestPaths(homeDir, false)
	require.NoError(t, err)

	for _, path := range paths {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("legacy manifest"), 0o600))
	}
	unrelatedPath := filepath.Join(filepath.Dir(paths[0]), "keep.json")
	require.NoError(t, os.WriteFile(unrelatedPath, []byte("keep"), 0o600))

	require.NoError(t, removeLegacyKBNMManifests(paths))
	for _, path := range paths {
		_, err := os.Lstat(path)
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	_, err = os.Lstat(unrelatedPath)
	require.NoError(t, err)

	// A second cleanup should be a no-op.
	require.NoError(t, removeLegacyKBNMManifests(paths))
}

func TestRemoveLegacyKBNMManifestsContinuesAfterError(t *testing.T) {
	homeDir := t.TempDir()
	paths, err := legacyKBNMManifestPaths(homeDir, false)
	require.NoError(t, err)

	// A non-empty directory at the first manifest path makes its removal fail.
	require.NoError(t, os.MkdirAll(filepath.Join(paths[0], "child"), 0o700))
	for _, path := range paths[1:] {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("legacy manifest"), 0o600))
	}

	require.Error(t, removeLegacyKBNMManifests(paths))
	for _, path := range paths[1:] {
		_, err := os.Lstat(path)
		require.ErrorIs(t, err, os.ErrNotExist)
	}
}

func TestLegacyKBNMManifestPathsRejectsUnsafeHome(t *testing.T) {
	_, err := legacyKBNMManifestPaths("relative", false)
	require.Error(t, err)
	_, err = legacyKBNMManifestPaths(string(filepath.Separator), false)
	require.Error(t, err)
}

func TestLegacyKBNMManifestPathsForAdmin(t *testing.T) {
	paths, err := legacyKBNMManifestPaths("", true)
	require.NoError(t, err)
	require.Equal(t, []string{
		"/Library/Google/Chrome/NativeMessagingHosts/io.keybase.kbnm.json",
		"/Library/Application Support/Chromium/NativeMessagingHosts/io.keybase.kbnm.json",
		"/Library/Application Support/Mozilla/NativeMessagingHosts/io.keybase.kbnm.json",
	}, paths)
}

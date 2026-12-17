// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

//go:build darwin && !ios

package sysutils

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBundledFSKitPath(t *testing.T) {
	contents := filepath.Join(t.TempDir(), "Keybase Test.app", "Contents")
	bin := filepath.Join(contents, "SharedSupport", "bin")
	kbfs := filepath.Join(bin, "kbfs")
	extension := filepath.Join(contents, "Extensions", "KeybaseFS.appex")
	require.Empty(t, BundledFSKitPath(kbfs))
	require.NoError(t, os.MkdirAll(extension, 0o700))
	if IsFSKitMac() {
		require.Equal(t, extension, BundledFSKitPath(kbfs))
		require.Equal(t, extension, BundledFSKitPath(filepath.Join(bin, "keybase")))
	} else {
		require.Empty(t, BundledFSKitPath(kbfs))
	}
}

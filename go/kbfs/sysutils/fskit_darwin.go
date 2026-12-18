// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

//go:build darwin && !ios

package sysutils

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// BundledFSKitPath returns the extension belonging to this executable, or
// an empty path when this app or macOS version does not support FSKit.
func BundledFSKitPath(exe string) string {
	extension := filepath.Join(filepath.Dir(exe), "..", "..", "Extensions", "KeybaseFS.appex")
	info, err := os.Stat(extension)
	if err != nil || !info.IsDir() || !IsFSKitMac() {
		return ""
	}
	return extension
}

// HasBundledFSKit reports whether KBFS will use FSKit by default.
func HasBundledFSKit(exe string) bool {
	return BundledFSKitPath(exe) != ""
}

// IsFSKitMac matches the Files tab's choice of Finder integration, even
// before the extension has been installed or enabled.
func IsFSKitMac() bool {
	version, err := unix.Sysctl("kern.osproductversion")
	if err != nil {
		return false
	}
	major, _, _ := strings.Cut(version, ".")
	v, err := strconv.Atoi(major)
	return err == nil && v >= 27
}

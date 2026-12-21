// Copyright 2015 Keybase, Inc. All rights reserved. Use of
// this source code is governed by the included BSD license.

//go:build darwin

package mounter

import (
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// FSKitMountSource looks up the exact KBFS mount without sending a request
// to a possibly disconnected filesystem. The source identifies the mount's
// private bridge directory and changes each time KBFS starts.
func FSKitMountSource(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	// /tmp and /var are symlinks on macOS. Never resolve the mount itself.
	if parent, err := filepath.EvalSymlinks(filepath.Dir(dir)); err == nil {
		dir = filepath.Join(parent, filepath.Base(dir))
	}
	n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return "", err
	}
	mounts := make([]unix.Statfs_t, n+8)
	n, err = unix.Getfsstat(mounts, unix.MNT_NOWAIT)
	if err != nil {
		return "", err
	}
	for i := range mounts[:n] {
		m := &mounts[i]
		if unix.ByteSliceToString(m.Fstypename[:]) == "kbfs" && unix.ByteSliceToString(m.Mntonname[:]) == dir {
			return unix.ByteSliceToString(m.Mntfromname[:]), nil
		}
	}
	return "", nil
}

// UnmountFSKit only operates on the expected volume, even when forcing a
// busy mount. diskutil unmountDisk would target the entire backing disk.
func UnmountFSKit(dir, source string, force bool) error {
	for _, flags := range []int{0, unix.MNT_FORCE} {
		current, err := FSKitMountSource(dir)
		if err != nil || current == "" {
			return err
		}
		if current != source {
			return syscall.ESTALE
		}
		err = unix.Unmount(dir, flags)
		if err == nil || !force || flags == unix.MNT_FORCE {
			return err
		}
	}
	return nil
}

// IsMounted returns true for Keybase's FSKit and kbfuse mounts.
func IsMounted(dir string, log Log) (bool, error) {
	if source, err := FSKitMountSource(dir); source != "" || err != nil {
		return source != "", err
	}
	mountInfo, err := getMountInfo(dir)
	if err != nil {
		return false, err
	}

	log.Debug("Mount info: %s", mountInfo)
	if strings.Contains(mountInfo, "@kbfuse") {
		return true, nil
	}

	return false, nil
}

//
// Below is from bazil/fuse fstestutil
//

var reBackslash = regexp.MustCompile(`\\(.)`)

// unescapeBackslash removes backslash-escaping. The escaped characters are not
// mapped in any way; that is, unescape(`\n` ) == `n`.
func unescapeBackslash(s string) string {
	return reBackslash.ReplaceAllString(s, `$1`)
}

// cstr converts a nil-terminated C string into a Go string
func cstr(ca []int8) string {
	s := make([]byte, 0, len(ca))
	for _, c := range ca {
		if c == 0x00 {
			break
		}
		s = append(s, byte(c))
	}
	return string(s)
}

func getMountInfo(mnt string) (string, error) {
	var st syscall.Statfs_t
	err := syscall.Statfs(mnt, &st)
	if err != nil {
		return "", err
	}
	return unescapeBackslash(cstr(st.Mntfromname[:])), nil
}

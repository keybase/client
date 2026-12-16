// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

//go:build darwin && !ios

package sysutils

import (
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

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

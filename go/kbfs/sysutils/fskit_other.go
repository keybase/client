// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

//go:build !darwin || ios

package sysutils

// IsFSKitMac is false outside macOS.
func IsFSKitMac() bool { return false }

// HasBundledFSKit is false outside macOS.
func HasBundledFSKit(string) bool { return false }

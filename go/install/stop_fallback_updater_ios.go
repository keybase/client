// Copyright 2026 Keybase, Inc. All rights reserved. Use of
// this source code is governed by the included BSD license.

//go:build ios

package install

// iOS has no updater, and updater/keybase pulls in go-ps, which needs libproc.h.
func stopFallbackUpdater(context Context, log Log, label string) error {
	return nil
}

// Copyright 2026 Keybase, Inc. All rights reserved. Use of
// this source code is governed by the included BSD license.

//go:build darwin && !ios

package install

import (
	"path/filepath"

	kbupdater "github.com/keybase/client/go/updater/keybase"
)

func stopFallbackUpdater(context Context, log Log, label string) error {
	// Match the updater's lockPID. On macOS its cache is under $TMPDIR.
	cacheDir, err := kbupdater.CacheDir("Keybase")
	if err != nil {
		return err
	}
	pidFile := filepath.Join(cacheDir, "updater.pid")
	return fallbackKillProcess(context, log, label, "", pidFile)
}

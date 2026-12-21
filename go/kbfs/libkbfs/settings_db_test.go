// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package libkbfs

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSettingsDBFSKitBannerDismissal(t *testing.T) {
	ctx := t.Context()
	config := MakeTestConfigOrBust(t, "alice")
	defer CheckConfigAndShutdown(ctx, t, config)
	db := config.GetSettingsDB()
	require.NotNil(t, db)

	dismissed := func() bool {
		t.Helper()
		settings, err := db.Settings(ctx)
		require.NoError(t, err)
		return settings.SfmiBannerDismissed
	}

	// Simulate upgrading a Mac whose user dismissed the old Finder banner.
	legacyKey := getSettingsDbKey(db.getUID(ctx), "sfmiBannerDismissed")
	require.NoError(t, db.Put(legacyKey, []byte("true"), nil))
	db.isFSKitMac = false
	require.True(t, dismissed())
	db.isFSKitMac = true
	require.False(t, dismissed())
	require.NoError(t, db.SetSfmiBannerDismissed(ctx, true))
	require.True(t, dismissed())

	// Resetting the FSKit preference leaves the previous one intact.
	require.NoError(t, db.SetSfmiBannerDismissed(ctx, false))
	require.False(t, dismissed())
	db.isFSKitMac = false
	require.True(t, dismissed())
	require.NoError(t, db.SetSfmiBannerDismissed(ctx, false))
	require.False(t, dismissed())
}

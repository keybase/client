// Copyright 2026 Keybase, Inc. All rights reserved. Use of
// this source code is governed by the included BSD license.

package libkb

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	keybase1 "github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

type deviceHistoryCounter struct {
	NoopNotifyListener
	count atomic.Int32
}

func (d *deviceHistoryCounter) DeviceHistoryChanged() { d.count.Add(1) }

func setupDeviceHistoryTest(t *testing.T, name string) (TestContext, keybase1.UID, *deviceHistoryCounter) {
	tc := SetupTest(t, name, 1)
	tc.G.SetService()
	me := keybase1.MakeTestUID(1)
	err := tc.G.Env.GetConfigWriter().SetUserConfig(NewUserConfig(me, "testuser", []byte{}, keybase1.DeviceID("")), true)
	require.NoError(t, err)
	counter := &deviceHistoryCounter{}
	tc.G.NotifyRouter.AddListener(counter)
	return tc, me, counter
}

func TestUserChangesTellDeviceListsOnlyForSelf(t *testing.T) {
	changes := map[string]func(g *GlobalContext, u keybase1.UID){
		// a device of ours was added or revoked, here or elsewhere
		"KeyfamilyChanged": func(g *GlobalContext, u keybase1.UID) { g.KeyfamilyChanged(context.Background(), u) },
		// an identity change, a PUK roll or a revoke here can all change our devices
		"UserChanged": func(g *GlobalContext, u keybase1.UID) { g.UserChanged(context.Background(), u) },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			tc, me, counter := setupDeviceHistoryTest(t, name)
			defer tc.Cleanup()

			change(tc.G, keybase1.MakeTestUID(2))
			require.Equal(t, int32(0), counter.count.Load())

			change(tc.G, me)
			require.Equal(t, int32(1), counter.count.Load())
		})
	}
}

func TestSelfLoadDropsCachedSelfThenTellsDeviceLists(t *testing.T) {
	tc, me, counter := setupDeviceHistoryTest(t, "self_load_device_history")
	defer tc.Cleanup()
	fs, ok := tc.G.GetFullSelfer().(*CachedFullSelf)
	require.True(t, ok)
	cached := func() *User {
		fs.Lock()
		defer fs.Unlock()
		return fs.me
	}

	// a refresh of a user who is no longer us (an account switch since it
	// started) leaves our cached self alone and says nothing
	mine := &User{id: me}
	fs.cacheMe(mine)
	tc.G.notifyDeviceHistoryAfterSelfLoad(keybase1.MakeTestUID(2))
	time.Sleep(50 * time.Millisecond)
	require.Equal(t, mine, cached())
	require.Equal(t, int32(0), counter.count.Load())

	tc.G.notifyDeviceHistoryAfterSelfLoad(me)
	require.Eventually(t, func() bool { return counter.count.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
	require.Nil(t, cached())
}

package maps

import (
	"context"
	"testing"
	"time"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

// switchActiveDevice makes username's device active with its own encryption
// key, without a server signup; keys holds each user's key across switches.
func switchActiveDevice(t *testing.T, tc libkb.TestContext, keys map[string]libkb.NaclDHKeyPair,
	username string,
) gregor1.UID {
	key, ok := keys[username]
	if !ok {
		var err error
		key, err = libkb.GenerateNaclDHKeyPair()
		require.NoError(t, err)
		keys[username] = key
	}
	require.NoError(t, tc.G.ActiveDevice.Clear())
	kuid := libkb.UsernameToUID(username)
	deviceID, err := libkb.NewDeviceID()
	require.NoError(t, err)
	require.NoError(t, tc.G.ActiveDevice.Set(libkb.NewMetaContextForTest(tc), keybase1.UserVersion{Uid: kuid, EldestSeqno: 1},
		deviceID, nil, key, username+"-mac", 0, libkb.KeychainModeNone))
	return gregor1.UID(kuid.ToBytes())
}

// Saved trackers belong to the user who started them: after the app is killed
// and another user logs in, that user's trackers must not replace them.
func TestLiveLocationSavedTrackersArePerUser(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationSavedTrackersArePerUser", 0)
	defer tc.Cleanup()
	ui := &fakeWatchChatUI{}
	tc.G.ChatHelper = kbtest.NewMockChatHelper()
	tc.G.SetUIRouter(kbtest.NewMockUIRouter(ui))
	g := globals.NewContext(tc.G, &globals.ChatContext{CtxFactory: nilCtxFactory{}})
	keys := make(map[string]libkb.NaclDHKeyPair)
	ctx := context.Background()

	// each run is a fresh process: the previous one was killed, not stopped
	var runs []*LiveLocationTracker
	defer func() {
		for _, l := range runs {
			l.StopAllTracking(ctx)
			<-l.Stop(ctx)
		}
	}()
	run := func(uid gregor1.UID) *LiveLocationTracker {
		l := NewLiveLocationTracker(g)
		runs = append(runs, l)
		l.Start(ctx, uid)
		return l
	}

	alice := switchActiveDevice(t, tc, keys, "testuser")
	run(alice).StartTracking(ctx, watchBugsTestConvID, 1, time.Now().Add(time.Hour))

	bob := switchActiveDevice(t, tc, keys, "testuser2")
	l := run(bob)
	require.False(t, l.ActivelyTracking(ctx), "the other user's trackers were restored")
	l.StartTracking(ctx, watchBugsTestConvID, 2, time.Now().Add(time.Hour))

	alice = switchActiveDevice(t, tc, keys, "testuser")
	require.True(t, run(alice).ActivelyTracking(ctx), "the user's own trackers were not restored")
}

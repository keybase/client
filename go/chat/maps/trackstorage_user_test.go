package maps

import (
	"context"
	"testing"
	"time"

	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

// Saved trackers belong to the user who started them: after the app is killed
// and another user logs in, that user's trackers must not replace them.
func TestLiveLocationSavedTrackersArePerUser(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationSavedTrackersArePerUser", 0)
	defer tc.Cleanup()
	g := newLiveLocationTestGlobals(tc, &fakeWatchChatUI{})
	var devices kbtest.TestDevices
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

	alice := gregor1.UID(devices.SwitchTo(tc, "testuser").ToBytes())
	run(alice).StartTracking(ctx, alice, watchBugsTestConvID, 1, time.Now().Add(time.Hour))

	bob := gregor1.UID(devices.SwitchTo(tc, "testuser2").ToBytes())
	l := run(bob)
	require.False(t, l.ActivelyTracking(ctx), "the other user's trackers were restored")
	l.StartTracking(ctx, bob, watchBugsTestConvID, 2, time.Now().Add(time.Hour))

	alice = gregor1.UID(devices.SwitchTo(tc, "testuser").ToBytes())
	require.True(t, run(alice).ActivelyTracking(ctx), "the user's own trackers were not restored")
}

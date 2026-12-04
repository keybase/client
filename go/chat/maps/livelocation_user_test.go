package maps

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/clockwork"
	"github.com/stretchr/testify/require"
)

var liveLocationTestOtherUID = gregor1.UID([]byte{0, 2})

// The last coordinate is the previous user's location: the next user's maps
// must not show it, whether the next user's Start or a logout ends the run.
func TestLiveLocationOtherUserForgetsLastCoord(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationOtherUserForgetsLastCoord", 0)
	l := newLiveLocationBugsTestTracker(t, tc, &fakeWatchChatUI{})
	ctx := context.Background()

	l.LocationUpdate(ctx, chat1.Coordinate{Lat: 1, Lon: 2})
	l.Start(ctx, liveLocationTestOtherUID)
	require.Equal(t, []chat1.Coordinate{{}}, l.GetCoordinates(ctx, "none"))

	l.LocationUpdate(ctx, chat1.Coordinate{Lat: 3, Lon: 4})
	<-l.Stop(ctx)
	require.NoError(t, l.OnLogout(libkb.NewMetaContextForTest(tc)))
	l.Start(ctx, watchBugsTestUID)
	require.Equal(t, []chat1.Coordinate{{}}, l.GetCoordinates(ctx, "none"))
}

// A fix only arrives while a user is logged in, so one that arrives while the
// tracker is stopped is that user's, and their next Start shows it.
func TestLiveLocationKeepsFixWhileStopped(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationKeepsFixWhileStopped", 0)
	l := newLiveLocationBugsTestTracker(t, tc, &fakeWatchChatUI{})
	ctx := context.Background()
	fix := chat1.Coordinate{Lat: 1, Lon: 2}

	<-l.Stop(ctx)
	l.LocationUpdate(ctx, fix)
	l.Start(ctx, watchBugsTestUID)
	require.Equal(t, []chat1.Coordinate{fix}, l.GetCoordinates(ctx, "none"))
}

func (l *LiveLocationTracker) trackerCoords(key types.LiveLocationKey) []chat1.Coordinate {
	l.Lock()
	defer l.Unlock()
	if t, ok := l.trackers[key]; ok {
		return t.GetCoords()
	}
	return nil
}

// iOS can wake the service with a fix before the login hooks start the
// tracker: the saved trackers it restores show that fix at once.
func TestLiveLocationFixBeforeStartReachesRestoredTrackers(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationFixBeforeStart", 0)
	g := newLiveLocationTestGlobals(tc, &fakeWatchChatUI{})
	run := trackerRuns(t, tc, g)
	ctx := context.Background()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")
	l := run(alice)
	l.StartTracking(ctx, alice, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	<-l.Stop(ctx)

	fix := chat1.Coordinate{Lat: 1, Lon: 2}
	l = NewLiveLocationTracker(g)
	t.Cleanup(func() { <-l.Stop(ctx) })
	l.LocationUpdate(ctx, fix)
	l.Start(ctx, alice)
	key := newLocationTrack(watchBugsTestConvID, 1, time.Time{}, false, 0, false).Key()
	require.Eventually(t, func() bool {
		coords := l.trackerCoords(key)
		return len(coords) > 0 && coords[len(coords)-1].Eq(fix)
	}, 5*time.Second, time.Millisecond, "the restored tracker never got the fix")
}

// getMessageRecorder records the users a map update reads messages as.
type getMessageRecorder struct {
	*kbtest.MockChatHelper
	sync.Mutex
	uids []gregor1.UID
}

func (r *getMessageRecorder) GetMessage(ctx context.Context, uid gregor1.UID, convID chat1.ConversationID,
	msgID chat1.MessageID, resolveSupersedes bool, reason *chat1.GetThreadReason,
) (chat1.MessageUnboxed, error) {
	r.Lock()
	defer r.Unlock()
	r.uids = append(r.uids, uid)
	return r.MockChatHelper.GetMessage(ctx, uid, convID, msgID, resolveSupersedes, reason)
}

// A call still running for the previous user (a send that finished after the
// switch, a tracker posting its map) must not act as the next user.
func TestLiveLocationLeftoverCallsForPreviousUser(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationLeftoverCalls", 0)
	l := newLiveLocationBugsTestTracker(t, tc, &fakeWatchChatUI{})
	helper := &getMessageRecorder{MockChatHelper: kbtest.NewMockChatHelper()}
	tc.G.ChatHelper = helper
	ctx := context.Background()
	l.Start(ctx, liveLocationTestOtherUID)

	l.StartTracking(ctx, watchBugsTestUID, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	l.GetCurrentPosition(ctx, watchBugsTestUID, watchBugsTestConvID, 2)
	require.False(t, l.ActivelyTracking(ctx), "the previous user's send started a tracker")

	track := newLocationTrack(watchBugsTestConvID, 3, time.Now().Add(time.Hour), false, 10, false)
	require.Error(t, l.updateMapUnfurl(ctx, watchBugsTestUID, track, true))
	helper.Lock()
	require.Empty(t, helper.uids, "the previous user's tracker posted its map")
	helper.Unlock()

	l.StartTracking(ctx, liveLocationTestOtherUID, watchBugsTestConvID, 4, time.Now().Add(time.Hour))
	require.True(t, l.ActivelyTracking(ctx))
}

// Trackers saved before they were kept per user hold up to 500 coordinates
// that nothing reads any more.
func TestLiveLocationStartDeletesLegacyTrackers(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationStartDeletesLegacyTrackers", 0)
	defer tc.Cleanup()
	ctx := context.Background()
	legacyKey := libkb.DbKey{Typ: libkb.DBChatLocation, Key: "tracks"}
	require.NoError(t, tc.G.LocalChatDb.PutRaw(legacyKey, []byte("old trackers")))

	l := NewLiveLocationTracker(newLiveLocationTestGlobals(tc, &fakeWatchChatUI{}))
	l.Start(ctx, watchBugsTestUID)
	<-l.Stop(ctx)
	_, found, err := tc.G.LocalChatDb.GetRaw(legacyKey)
	require.NoError(t, err)
	require.False(t, found, "the legacy trackers were left on disk")
}

// trackerRuns returns run, which starts uid on a new tracker as a fresh
// process would: the previous one was killed, not stopped. It takes over tc's
// teardown, so every tracker it made stops before tc is torn down.
func trackerRuns(t *testing.T, tc libkb.TestContext, g *globals.Context) func(uid gregor1.UID) *LiveLocationTracker {
	t.Cleanup(tc.Cleanup)
	ctx := context.Background()
	var runs []*LiveLocationTracker
	t.Cleanup(func() {
		for _, l := range runs {
			<-l.Stop(ctx)
		}
	})
	return func(uid gregor1.UID) *LiveLocationTracker {
		l := NewLiveLocationTracker(g)
		runs = append(runs, l)
		l.Start(ctx, uid)
		return l
	}
}

// Saved trackers outlive a Stop (the service shutting down), so a live share
// carries on after a restart; a logout, or the next user's Start, ends them.
func TestLiveLocationSavedTrackersLifetime(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationSavedTrackersLifetime", 0)
	run := trackerRuns(t, tc, newLiveLocationTestGlobals(tc, &fakeWatchChatUI{}))
	mctx := libkb.NewMetaContextForTest(tc)
	ctx := context.Background()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")

	l := run(alice)
	l.StartTracking(ctx, alice, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	<-l.Stop(ctx)
	l = run(alice)
	require.True(t, l.ActivelyTracking(ctx), "a stop forgot the saved trackers")

	// logout after the service stopped the tracker
	<-l.Stop(ctx)
	require.NoError(t, l.OnLogout(mctx))
	require.False(t, run(alice).ActivelyTracking(ctx), "a logout left the saved trackers")

	// logout while it runs
	l = run(alice)
	l.StartTracking(ctx, alice, watchBugsTestConvID, 2, time.Now().Add(time.Hour))
	require.NoError(t, l.OnLogout(mctx))
	require.False(t, run(alice).ActivelyTracking(ctx), "a logout left the saved trackers")

	// the next user's Start
	l = run(alice)
	l.StartTracking(ctx, alice, watchBugsTestConvID, 3, time.Now().Add(time.Hour))
	bob := devices.SwitchTo(tc, "testuser2")
	l.Start(ctx, bob)
	l.StartTracking(ctx, bob, watchBugsTestConvID, 4, time.Now().Add(time.Hour))
	require.True(t, run(bob).ActivelyTracking(ctx), "the user's own trackers were not restored")
	devices.SwitchTo(tc, "testuser")
	require.False(t, run(alice).ActivelyTracking(ctx), "the next user's Start left the saved trackers")
}

// The logout hooks run after the active device is cleared, and maybe in a
// process whose tracker never started: they still delete the saved trackers.
func TestLiveLocationLogoutBeforeStartClearsSavedTrackers(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationLogoutBeforeStart", 0)
	g := newLiveLocationTestGlobals(tc, &fakeWatchChatUI{})
	run := trackerRuns(t, tc, g)
	var devices kbtest.TestDevices
	ctx := context.Background()

	alice := devices.SwitchTo(tc, "testuser")
	run(alice).StartTracking(ctx, alice, watchBugsTestConvID, 1, time.Now().Add(time.Hour))

	require.NoError(t, tc.G.ActiveDevice.Clear())
	require.NoError(t, NewLiveLocationTracker(g).OnLogout(libkb.NewMetaContextForTest(tc)))

	devices.SwitchTo(tc, "testuser")
	require.False(t, run(alice).ActivelyTracking(ctx), "a logout left the saved trackers")
}

// Trackers saved with a device key the user no longer has can never be read:
// Start deletes them instead of failing to read them forever.
func TestLiveLocationUnreadableSavedTrackersAreDropped(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationUnreadableSavedTrackers", 0)
	run := trackerRuns(t, tc, newLiveLocationTestGlobals(tc, &fakeWatchChatUI{}))
	ctx := context.Background()

	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")
	l := run(alice)
	l.StartTracking(ctx, alice, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	<-l.Stop(ctx)

	var newDevice kbtest.TestDevices
	newDevice.SwitchTo(tc, "testuser")
	l = run(alice)
	require.False(t, l.ActivelyTracking(ctx))
	_, found, err := tc.G.LocalChatDb.GetRaw(l.storage.dbKey(alice))
	require.NoError(t, err)
	require.False(t, found, "the unreadable trackers were left on disk")
}

// Stopping every share is for good: the stopped shares don't come back at the
// next Start, even when the stop came before this process started the
// tracker, or with a context that is cancelled by the time it saves.
func TestLiveLocationStopAllTrackingIsDurable(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationStopAllTrackingIsDurable", 0)
	g := newLiveLocationTestGlobals(tc, &fakeWatchChatUI{})
	run := trackerRuns(t, tc, g)
	ctx := context.Background()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")

	// a stop before this process's Start
	l := run(alice)
	l.StartTracking(ctx, alice, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	<-l.Stop(ctx)
	require.NoError(t, NewLiveLocationTracker(g).StopAllTracking(ctx, alice))
	require.False(t, run(alice).ActivelyTracking(ctx), "a stop before Start left the saved trackers")

	// a stop with a cancelled context
	l = run(alice)
	l.StartTracking(ctx, alice, watchBugsTestConvID, 2, time.Now().Add(time.Hour))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.NoError(t, l.StopAllTracking(cancelled, alice))
	<-l.Stop(ctx)
	require.False(t, run(alice).ActivelyTracking(ctx), "a stop with a cancelled context left the saved trackers")
}

// A Start with no user starts nothing and leaves every user's saved trackers.
func TestLiveLocationStartWithoutUser(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationStartWithoutUser", 0)
	run := trackerRuns(t, tc, newLiveLocationTestGlobals(tc, &fakeWatchChatUI{}))
	ctx := context.Background()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")

	l := run(alice)
	l.StartTracking(ctx, alice, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	<-l.Stop(ctx)

	l = run(nil)
	require.True(t, run(alice).ActivelyTracking(ctx), "a Start with no user deleted the saved trackers")
	l.Lock()
	started := l.run != nil
	l.Unlock()
	require.False(t, started, "a Start with no user started a run")
}

// Start can run before the device key is available (an iOS wake before login
// finishes), so the saved trackers can't be read yet. The next Start for the
// same user, or a new share, reads them then, without running any twice.
func TestLiveLocationRestoreRetriedAfterFailure(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationRestoreRetried", 0)
	ui := &fakeWatchChatUI{}
	g := newLiveLocationTestGlobals(tc, ui)
	run := trackerRuns(t, tc, g)
	ctx := context.Background()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")
	l := run(alice)
	l.StartTracking(ctx, alice, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	require.Eventually(t, func() bool { return ui.Watches() == 1 }, 5*time.Second, time.Millisecond)
	<-l.Stop(ctx)

	// a later Start for the same user
	require.NoError(t, tc.G.ActiveDevice.Clear())
	l = run(alice)
	require.Equal(t, 0, l.trackerCount())
	devices.SwitchTo(tc, "testuser")
	g.PrepareChatSession()
	l.Start(ctx, alice)
	require.Equal(t, 1, l.trackerCount(), "the saved tracker was not read again")
	l.Start(ctx, alice)
	require.Equal(t, 1, l.trackerCount())
	require.Eventually(t, func() bool { return ui.Watches() == 2 }, 5*time.Second, time.Millisecond)
	<-l.Stop(ctx)

	// a new share
	require.NoError(t, tc.G.ActiveDevice.Clear())
	l = run(alice)
	devices.SwitchTo(tc, "testuser")
	l.StartTracking(ctx, alice, watchBugsTestConvID, 2, time.Now().Add(time.Hour))
	require.Equal(t, 2, l.trackerCount(), "a new share replaced the unread saved tracker")
	require.Eventually(t, func() bool { return ui.Watches() == 4 }, 5*time.Second, time.Millisecond)
	<-l.Stop(ctx)
	require.Equal(t, 2, run(alice).trackerCount(), "the new share or the saved tracker was not saved")
}

// A saved share whose end passed while the service was down posts its final
// map, as one that expires while running does, and is then deleted.
func TestLiveLocationExpiredSavedTrackerPostsFinalMap(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationExpiredSavedTracker", 0)
	g := newLiveLocationTestGlobals(tc, &fakeWatchChatUI{})
	run := trackerRuns(t, tc, g)
	ctx := context.Background()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")
	l := run(alice)
	l.StartTracking(ctx, alice, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	<-l.Stop(ctx)

	helper := &getMessageRecorder{MockChatHelper: kbtest.NewMockChatHelper()}
	tc.G.ChatHelper = helper
	l = NewLiveLocationTracker(g)
	t.Cleanup(func() { <-l.Stop(ctx) })
	l.SetClock(clockwork.NewFakeClockAt(time.Now().Add(2 * time.Hour)))
	l.Start(ctx, alice)
	require.Eventually(t, func() bool {
		helper.Lock()
		defer helper.Unlock()
		return len(helper.uids) == 1 && helper.uids[0].Eq(alice)
	}, 5*time.Second, time.Millisecond, "the expired share's final map was not posted")
	require.Eventually(t, func() bool { return l.trackerCount() == 0 }, 5*time.Second, time.Millisecond)
	saved, err := l.storage.Restore(ctx, alice)
	require.NoError(t, err)
	require.Empty(t, saved, "the expired share was left on disk")
}

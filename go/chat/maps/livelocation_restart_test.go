package maps

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/stretchr/testify/require"
)

func (l *LiveLocationTracker) currentWorkCtx() context.Context {
	l.Lock()
	defer l.Unlock()
	return l.run.ctx
}

// Start while already started for the same user (the login hooks run again
// for an already logged-in device) keeps the running trackers and their
// context.
func TestLiveLocationStartAgainSameUser(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationStartAgainSameUser", 0)
	ui := &fakeWatchChatUI{}
	l := newLiveLocationBugsTestTracker(t, tc, ui)
	ctx := context.Background()

	l.StartTracking(ctx, watchBugsTestUID, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	require.Eventually(t, func() bool { return ui.Watches() == 1 }, 5*time.Second, time.Millisecond)
	first := l.currentWorkCtx()

	l.Start(ctx, watchBugsTestUID)
	require.Same(t, first, l.currentWorkCtx(), "a repeated Start replaced the running context")

	select {
	case <-l.Stop(ctx):
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Stop timed out")
	}
	require.Error(t, first.Err(), "the first run's context was never cancelled")
}

// Start for another user while started (a login racing a logout) stops the
// previous user's run first.
func TestLiveLocationStartAgainOtherUser(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationStartAgainOtherUser", 0)
	ui := &fakeWatchChatUI{}
	l := newLiveLocationBugsTestTracker(t, tc, ui)
	ctx := context.Background()

	l.StartTracking(ctx, watchBugsTestUID, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	require.Eventually(t, func() bool { return ui.Watches() == 1 }, 5*time.Second, time.Millisecond)
	first := l.currentWorkCtx()

	l.Start(ctx, liveLocationTestOtherUID)
	require.Error(t, first.Err(), "the previous user's run kept going")
	require.Eventually(t, func() bool { return !l.ActivelyTracking(ctx) }, 5*time.Second, time.Millisecond,
		"the previous user's tracker kept running")
}

func (l *LiveLocationTracker) trackerCount() int {
	l.Lock()
	defer l.Unlock()
	return len(l.trackers)
}

// The login hooks running again for the same user start a new chat session,
// which cancels the trackers' context. The trackers must stay saved, and run
// again on a live context once Start (or a new share) runs.
func TestLiveLocationNewChatSessionKeepsTrackers(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationNewChatSessionKeepsTrackers", 0)
	ui := &fakeWatchChatUI{}
	g := newLiveLocationTestGlobals(tc, ui)
	run := trackerRuns(t, tc, g)
	ctx := context.Background()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")

	l := run(alice)
	l.StartTracking(ctx, alice, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	require.Eventually(t, func() bool { return ui.Watches() == 1 }, 5*time.Second, time.Millisecond)

	g.PrepareChatSession()
	// a share started before the login hooks get to Start
	l.StartTracking(ctx, alice, watchBugsTestConvID, 2, time.Now().Add(time.Hour))
	l.Start(ctx, alice)
	require.NoError(t, l.currentWorkCtx().Err())
	require.Eventually(t, func() bool { return ui.Watches() == 3 }, 5*time.Second, time.Millisecond,
		"the cancelled tracker was not run again")
	require.Equal(t, 2, l.trackerCount())

	<-l.Stop(ctx)
	require.Equal(t, 2, run(alice).trackerCount(), "the cancelled tracker was not kept saved")
}

// blockingClearChatUI holds every ChatClearWatch, which a tracker calls on its
// way out, until release is closed.
type blockingClearChatUI struct {
	fakeWatchChatUI
	release chan struct{}
}

func (u *blockingClearChatUI) ChatClearWatch(context.Context, chat1.LocationWatchID) error {
	<-u.release
	return nil
}

// The logout hook stops the trackers before the service calls Stop, and Stop
// must still wait for their goroutines to exit.
func TestLiveLocationStopWaitsAfterLogout(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationStopWaitsAfterLogout", 0)
	ui := &blockingClearChatUI{release: make(chan struct{})}
	l := newLiveLocationBugsTestTracker(t, tc, ui)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(ui.release) }) }
	t.Cleanup(release)
	ctx := context.Background()

	l.StartTracking(ctx, watchBugsTestUID, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	require.Eventually(t, func() bool { return ui.Watches() == 1 }, 5*time.Second, time.Millisecond)

	require.NoError(t, l.OnLogout(libkb.NewMetaContextForTest(tc)))
	stopped := l.Stop(ctx)
	select {
	case <-stopped:
		require.FailNow(t, "Stop did not wait for the tracker")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Stop timed out")
	}
}

// StopAllTracking ends every share at once: nothing is reported as tracking
// afterwards, even before the stopped trackers' goroutines have exited, and a
// repeated Start doesn't bring them back.
func TestLiveLocationStopAllTrackingForgetsTrackers(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationStopAllTrackingForgetsTrackers", 0)
	ui := &blockingClearChatUI{release: make(chan struct{})}
	l := newLiveLocationBugsTestTracker(t, tc, ui)
	ctx := context.Background()
	defer close(ui.release)

	l.StartTracking(ctx, watchBugsTestUID, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	require.Eventually(t, func() bool { return ui.Watches() == 1 }, 5*time.Second, time.Millisecond)

	l.StopAllTracking(ctx)
	require.False(t, l.ActivelyTracking(ctx), "a stopped share is still reported as tracking")
	l.Start(ctx, watchBugsTestUID)
	require.False(t, l.ActivelyTracking(ctx), "a repeated Start brought back a stopped share")
}

// The runs that each restart ends are let go once their trackers exit, not
// kept until the next Stop.
func TestLiveLocationEndedRunsArePruned(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationEndedRunsArePruned", 0)
	l := newLiveLocationBugsTestTracker(t, tc, &fakeWatchChatUI{})
	ctx := context.Background()

	for range 10 {
		l.Start(ctx, liveLocationTestOtherUID)
		l.Start(ctx, watchBugsTestUID)
	}
	require.Eventually(t, func() bool {
		l.Lock()
		defer l.Unlock()
		return l.ended.Pending() == 0
	}, 5*time.Second, time.Millisecond, "ended runs were kept after their trackers exited")
}

// clearCtxChatUI records the context error each ChatClearWatch is called with.
type clearCtxChatUI struct {
	fakeWatchChatUI
	clears chan error
}

func (u *clearCtxChatUI) ChatClearWatch(ctx context.Context, _ chat1.LocationWatchID) error {
	u.clears <- ctx.Err()
	return ctx.Err()
}

// A new chat session cancels the trackers' context, and the next run adds a
// fresh watch: the old watch must still be cleared, not fail on the
// cancelled context.
func TestLiveLocationCancelledTrackerClearsWatch(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationCancelledTrackerClearsWatch", 0)
	ui := &clearCtxChatUI{clears: make(chan error, 10)}
	l := newLiveLocationBugsTestTracker(t, tc, ui)
	ctx := context.Background()

	l.StartTracking(ctx, watchBugsTestUID, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	require.Eventually(t, func() bool { return ui.Watches() == 1 }, 5*time.Second, time.Millisecond)
	l.G().PrepareChatSession()
	select {
	case err := <-ui.clears:
		require.NoError(t, err, "the watch was cleared with a cancelled context")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the cancelled tracker never cleared its watch")
	}
}

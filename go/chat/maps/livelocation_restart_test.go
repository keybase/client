package maps

import (
	"context"
	"testing"
	"time"

	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

func (l *LiveLocationTracker) currentWorkCtx() context.Context {
	l.Lock()
	defer l.Unlock()
	return l.workCtx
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

	l.Start(ctx, gregor1.UID([]byte{0, 2}))
	require.Error(t, first.Err(), "the previous user's run kept going")
	require.Eventually(t, func() bool { return !l.ActivelyTracking(ctx) }, 5*time.Second, time.Millisecond,
		"the previous user's tracker kept running")
}

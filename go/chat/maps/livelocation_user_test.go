package maps

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

// uidRecordingChatHelper records the uid of each GetMessage, the first step
// of posting a map update.
type uidRecordingChatHelper struct {
	*kbtest.MockChatHelper
	sync.Mutex
	uids []gregor1.UID
}

func (h *uidRecordingChatHelper) GetMessage(ctx context.Context, uid gregor1.UID, convID chat1.ConversationID,
	msgID chat1.MessageID, resolveSupersedes bool, reason *chat1.GetThreadReason,
) (chat1.MessageUnboxed, error) {
	h.Lock()
	defer h.Unlock()
	h.uids = append(h.uids, uid)
	return h.MockChatHelper.GetMessage(ctx, uid, convID, msgID, resolveSupersedes, reason)
}

func (h *uidRecordingChatHelper) recorded() []gregor1.UID {
	h.Lock()
	defer h.Unlock()
	return append([]gregor1.UID(nil), h.uids...)
}

// A tracker posts its updates as the user who started it, even after another
// user's Start.
func TestLiveLocationUpdatesPostAsTrackerUser(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationTrackerUser", 0)
	l := newLiveLocationBugsTestTracker(t, tc, &fakeWatchChatUI{})
	helper := &uidRecordingChatHelper{MockChatHelper: kbtest.NewMockChatHelper()}
	tc.G.ChatHelper = helper
	ctx := context.Background()
	tr := newLocationTrack(watchBugsTestConvID, 1, time.Now().Add(time.Hour), false, 10, false)
	tr.uid = watchBugsTestUID

	l.Start(ctx, gregor1.UID{0, 2})
	_ = l.updateMapUnfurl(ctx, tr, false)
	require.Equal(t, []gregor1.UID{watchBugsTestUID}, helper.recorded())
}

// Another user's Start ends the previous user's trackers.
func TestLiveLocationOtherUserStartEndsTrackers(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationOtherUserStart", 0)
	ui := &fakeWatchChatUI{}
	l := newLiveLocationBugsTestTracker(t, tc, ui)
	ctx := context.Background()

	l.StartTracking(ctx, watchBugsTestUID, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	require.Eventually(t, func() bool { return ui.Watches() > 0 }, 5*time.Second, time.Millisecond)
	l.Lock()
	var tr *locationTrack
	for _, x := range l.trackers {
		tr = x
	}
	l.Unlock()

	l.Start(ctx, gregor1.UID{0, 2})
	require.False(t, l.ActivelyTracking(ctx))
	require.True(t, tr.IsStopped())
}

// A StartTracking or GetCurrentPosition from a user who is no longer the
// tracker's user starts nothing.
func TestLiveLocationDropsOtherUserTracking(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationOtherUser", 0)
	l := newLiveLocationBugsTestTracker(t, tc, &fakeWatchChatUI{})
	ctx := context.Background()

	l.Start(ctx, gregor1.UID{0, 2})
	l.StartTracking(ctx, watchBugsTestUID, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	l.GetCurrentPosition(ctx, watchBugsTestUID, watchBugsTestConvID, 2)
	require.False(t, l.ActivelyTracking(ctx))
}

// Start restores its own user's trackers, and those saved before trackers
// recorded their user, but not another user's.
func TestLiveLocationRestoresOwnUserTrackers(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationRestoreUser", 0)
	l := newLiveLocationBugsTestTracker(t, tc, &fakeWatchChatUI{})
	ctx := context.Background()
	var devices kbtest.TestDevices
	uid := devices.SwitchTo(tc, "testuser")

	track := func(msgID chat1.MessageID, uid gregor1.UID) *locationTrack {
		t := newLocationTrack(watchBugsTestConvID, msgID, time.Now().Add(time.Hour), false, 10, false)
		t.uid = uid
		return t
	}
	require.NoError(t, l.storage.Save(ctx, []*locationTrack{
		track(1, watchBugsTestUID), track(2, uid), track(3, nil),
	}))

	l.Start(ctx, uid)
	l.Lock()
	defer l.Unlock()
	var restored []chat1.MessageID
	for _, tr := range l.trackers {
		require.Equal(t, uid, tr.uid)
		restored = append(restored, tr.msgID)
	}
	require.ElementsMatch(t, []chat1.MessageID{2, 3}, restored)
}

// The service starts chat twice at startup for the same user: a restored
// tracker keeps running and stays tracked.
func TestLiveLocationRestartSameUserKeepsTracker(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationRestartSameUser", 0)
	ui := &fakeWatchChatUI{}
	l := newLiveLocationBugsTestTracker(t, tc, ui)
	ctx := context.Background()
	var devices kbtest.TestDevices
	uid := devices.SwitchTo(tc, "testuser")
	tr := newLocationTrack(watchBugsTestConvID, 1, time.Now().Add(time.Hour), false, 10, false)
	tr.uid = uid
	require.NoError(t, l.storage.Save(ctx, []*locationTrack{tr}))

	l.G().PrepareChatSession(uid)
	l.Start(ctx, uid)
	require.Eventually(t, func() bool { return ui.Watches() > 0 }, 5*time.Second, time.Millisecond)
	l.G().PrepareChatSession(uid)
	l.Start(ctx, uid)
	time.Sleep(200 * time.Millisecond)

	require.True(t, l.ActivelyTracking(ctx))
	res, err := l.storage.Restore(ctx)
	require.NoError(t, err)
	require.Len(t, res, 1)
}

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
	ui := &fakeWatchChatUI{}
	l := newLiveLocationBugsTestTracker(t, tc, ui)
	helper := &uidRecordingChatHelper{MockChatHelper: kbtest.NewMockChatHelper()}
	tc.G.ChatHelper = helper
	l.TestingCoordsAddedCh = make(chan struct{}, 10)
	ctx := context.Background()

	l.StartTracking(ctx, watchBugsTestUID, watchBugsTestConvID, 1, time.Now().Add(time.Hour))
	require.Eventually(t, func() bool { return ui.Watches() > 0 }, 5*time.Second, time.Millisecond)
	l.Start(ctx, gregor1.UID{0, 2})
	l.LocationUpdate(ctx, chat1.Coordinate{Lat: 1, Lon: 1})
	select {
	case <-l.TestingCoordsAddedCh:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "tracker did not take the update")
	}
	require.Equal(t, []gregor1.UID{watchBugsTestUID}, helper.recorded())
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

// Start restores only the trackers its own user saved.
func TestLiveLocationRestoresOwnUserTrackers(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationRestoreUser", 0)
	l := newLiveLocationBugsTestTracker(t, tc, &fakeWatchChatUI{})
	ctx := context.Background()
	var devices kbtest.TestDevices
	uid := devices.SwitchTo(tc, "testuser")

	other := newLocationTrack(watchBugsTestConvID, 1, time.Now().Add(time.Hour), false, 10, false)
	other.uid = watchBugsTestUID
	own := newLocationTrack(watchBugsTestConvID, 2, time.Now().Add(time.Hour), false, 10, false)
	own.uid = uid
	require.NoError(t, l.storage.Save(ctx, []*locationTrack{other, own}))

	l.Start(ctx, uid)
	l.Lock()
	defer l.Unlock()
	require.Len(t, l.trackers, 1)
	for _, tr := range l.trackers {
		require.Equal(t, chat1.MessageID(2), tr.msgID)
		require.Equal(t, uid, tr.uid)
	}
}

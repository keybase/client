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

var liveLocationTestOtherUID = gregor1.UID([]byte{0, 2})

// The last coordinate is the previous user's location: the next user's maps
// must not show it.
func TestLiveLocationStopForgetsLastCoord(t *testing.T) {
	tc := libkb.SetupTest(t, "LiveLocationStopForgetsLastCoord", 0)
	l := newLiveLocationBugsTestTracker(t, tc, &fakeWatchChatUI{})
	ctx := context.Background()

	l.LocationUpdate(ctx, chat1.Coordinate{Lat: 1, Lon: 2})
	l.Start(ctx, liveLocationTestOtherUID)
	require.Equal(t, []chat1.Coordinate{{}}, l.GetCoordinates(ctx, "none"))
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

package maps

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"

	"github.com/keybase/client/go/libkb"
)

func TestTrackStorage(t *testing.T) {
	tc := libkb.SetupTest(t, "TestTrackStorage", 1)
	defer tc.Cleanup()
	u, err := kbtest.CreateAndSignupFakeUser("t", tc.G)
	require.NoError(t, err)
	uid := gregor1.UID(u.User.GetUID().ToBytes())
	ts := newTrackStorage(&globals.Context{GlobalContext: tc.G, ChatContext: nil})
	trackers := []*locationTrack{
		{
			convID:  chat1.ConversationID([]byte{0, 0, 1}),
			msgID:   5,
			endTime: time.Now().Add(time.Hour),
			allCoords: []chat1.Coordinate{
				{
					Lat: -41.8983,
					Lon: 79.882,
				},
			},
		},
	}
	require.NoError(t, ts.Save(context.TODO(), uid, trackers))
	res, err := ts.Restore(context.TODO(), uid)
	require.NoError(t, err)
	require.Len(t, res, 1)
	require.Len(t, res[0].allCoords, len(trackers[0].allCoords))
	require.InDelta(t, trackers[0].allCoords[0].Lat, res[0].allCoords[0].Lat, 0)
}

// failFirstDeleteDb fails the first Delete, as a disk error would.
type failFirstDeleteDb struct {
	libkb.LocalDb
	failed bool
}

func (d *failFirstDeleteDb) Delete(id libkb.DbKey) error {
	if !d.failed {
		d.failed = true
		return errors.New("disk error")
	}
	return d.LocalDb.Delete(id)
}

// One failed delete must not leave the other users' saved trackers behind.
func TestTrackStorageClearAllExceptKeepsGoingPastErrors(t *testing.T) {
	tc := libkb.SetupTest(t, "TrackStorageClearAllExceptErrors", 0)
	defer tc.Cleanup()
	ts := newTrackStorage(globals.NewContext(tc.G, &globals.ChatContext{}))
	uids := []gregor1.UID{{0, 1}, {0, 2}, {0, 3}}
	for _, uid := range uids {
		require.NoError(t, tc.G.LocalChatDb.PutRaw(ts.dbKey(uid), []byte("trackers")))
	}
	db := tc.G.LocalChatDb
	tc.G.LocalChatDb = libkb.NewJSONLocalDb(&failFirstDeleteDb{LocalDb: db.GetEngine()})
	err := ts.ClearAllExcept(nil)
	tc.G.LocalChatDb = db

	require.Error(t, err)
	var left int
	for _, uid := range uids {
		_, found, err := db.GetRaw(ts.dbKey(uid))
		require.NoError(t, err)
		if found {
			left++
		}
	}
	require.Equal(t, 1, left, "a failed delete stopped the rest")
}

// ClearAllExcept deletes the per-user trackers and the legacy shared ones,
// and no other key of their type.
func TestTrackStorageClearAllExceptOnlyTrackers(t *testing.T) {
	tc := libkb.SetupTest(t, "TrackStorageClearAllExceptOnlyTrackers", 0)
	defer tc.Cleanup()
	ts := newTrackStorage(globals.NewContext(tc.G, &globals.ChatContext{}))
	legacy := libkb.DbKey{Typ: libkb.DBChatLocation, Key: "tracks"}
	other := libkb.DbKey{Typ: libkb.DBChatLocation, Key: "tracksettings"}
	user := ts.dbKey(gregor1.UID{0, 1})
	for _, key := range []libkb.DbKey{legacy, other, user} {
		require.NoError(t, tc.G.LocalChatDb.PutRaw(key, []byte("data")))
	}
	require.NoError(t, ts.ClearAllExcept(nil))
	for key, want := range map[libkb.DbKey]bool{legacy: false, other: true, user: false} {
		_, found, err := tc.G.LocalChatDb.GetRaw(key)
		require.NoError(t, err)
		require.Equal(t, want, found, key.Key)
	}
}

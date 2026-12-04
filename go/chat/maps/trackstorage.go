package maps

import (
	"context"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/chat/storage"
	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
)

const diskTrackStorageVersion = 1

type diskLocationTrack struct {
	ConvID             chat1.ConversationID `codec:"C"`
	MsgID              chat1.MessageID      `codec:"M"`
	EndTime            gregor1.Time         `codec:"E"`
	Coords             []chat1.Coordinate   `codec:"O"`
	GetCurrentPosition bool                 `codec:"P"`
	MaxCoords          int                  `codec:"MC"`
	Stopped            bool                 `codec:"S"`
}

type diskTrackStorage struct {
	Version  int                 `codec:"V"`
	Trackers []diskLocationTrack `codec:"T"`
}

// trackStorage keeps each user's trackers under their own key, encrypted with
// their own device key.
type trackStorage struct {
	globals.Contextified
}

func newTrackStorage(g *globals.Context) *trackStorage {
	return &trackStorage{
		Contextified: globals.NewContextified(g),
	}
}

func (t *trackStorage) encryptedDB(uid gregor1.UID) *encrypteddb.EncryptedDB {
	return storage.NewUserEncryptedDB(t.G().ExternalG(), uid)
}

func (t *trackStorage) dbKey(uid gregor1.UID) libkb.DbKey {
	return libkb.DbKey{
		Typ: libkb.DBChatLocation,
		Key: "tracks:" + uid.String(),
	}
}

// ClearLegacy deletes the trackers saved before they were kept per user.
func (t *trackStorage) ClearLegacy() error {
	return t.G().LocalChatDb.Delete(libkb.DbKey{
		Typ: libkb.DBChatLocation,
		Key: "tracks",
	})
}

// Clear deletes uid's trackers. It needs no key, so it works mid-logout.
func (t *trackStorage) Clear(ctx context.Context, uid gregor1.UID) error {
	return t.encryptedDB(uid).Delete(ctx, t.dbKey(uid))
}

func (t *trackStorage) Save(ctx context.Context, uid gregor1.UID, trackers []*locationTrack) error {
	var dat []diskLocationTrack
	for _, t := range trackers {
		dat = append(dat, t.ToDisk())
	}
	return t.encryptedDB(uid).Put(ctx, t.dbKey(uid), diskTrackStorage{
		Version:  diskTrackStorageVersion,
		Trackers: dat,
	})
}

func (t *trackStorage) Restore(ctx context.Context, uid gregor1.UID) (res []*locationTrack, err error) {
	var dat diskTrackStorage
	found, err := t.encryptedDB(uid).Get(ctx, t.dbKey(uid), &dat)
	if err != nil {
		return res, err
	}
	if !found {
		return nil, nil
	}
	if dat.Version != diskTrackStorageVersion {
		return nil, nil
	}
	for _, dt := range dat.Trackers {
		res = append(res, newLocationTrackFromDisk(dt))
	}
	return res, nil
}

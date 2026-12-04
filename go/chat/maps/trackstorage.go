package maps

import (
	"context"
	"errors"
	"strings"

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

const (
	// legacyTracksKey is the key of the trackers saved before they were kept
	// per user; each user's key is this, a colon and the uid.
	legacyTracksKey     = "tracks"
	userTracksKeyPrefix = legacyTracksKey + ":"
)

func (t *trackStorage) dbKey(uid gregor1.UID) libkb.DbKey {
	return libkb.DbKey{
		Typ: libkb.DBChatLocation,
		Key: userTracksKeyPrefix + uid.String(),
	}
}

// ClearAllExcept deletes the saved trackers of every user but keep (of
// everyone, if keep is nil), and those saved before they were kept per user.
// It finds them by key prefix, so it needs no key and works mid-logout and
// for users whose key this device no longer has. A failed delete does not
// stop the rest; the failures are returned together.
func (t *trackStorage) ClearAllExcept(keep gregor1.UID) error {
	prefix := libkb.DbKey{Typ: libkb.DBChatLocation, Key: legacyTracksKey}
	keys, err := t.G().LocalChatDb.KeysWithPrefixes(prefix.ToBytes())
	if err != nil {
		return err
	}
	// the zero key, kept when keep is nil, is never one of keys
	var kept libkb.DbKey
	if !keep.IsNil() {
		kept = t.dbKey(keep)
	}
	var errs []error
	for key := range keys {
		// the prefix also matches other keys that start with it
		isTrackers := key.Key == legacyTracksKey || strings.HasPrefix(key.Key, userTracksKeyPrefix)
		if !isTrackers || key == kept {
			continue
		}
		if err := t.G().LocalChatDb.Delete(key); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Clear deletes uid's saved trackers. It needs no key and no context.
func (t *trackStorage) Clear(uid gregor1.UID) error {
	return t.G().LocalChatDb.Delete(t.dbKey(uid))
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
	found, err := t.encryptedDB(uid).GetOrDropUnusable(ctx, t.dbKey(uid), &dat)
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

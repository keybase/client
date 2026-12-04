package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/keybase/client/go/chat/utils"
	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
)

// errMemCacheCleared is returned for a write dropped because a logout or DB
// nuke cleared the data it was based on.
var errMemCacheCleared = errors.New("local data was cleared during the update")

var errNoUID = errors.New("no user given")

// userDiskEntry is how a userMemCache's data is stored on disk.
type userDiskEntry[T any] struct {
	Version int
	Data    T
}

// userMemCache holds the active user's data in memory, and reads and writes
// it on disk as a userDiskEntry of version. It stores and hands out copies, so
// no caller ever holds the cached value.
type userMemCache[T interface{ deepCopy() T }] struct {
	version int

	// opMu serializes get and update, across every store that shares this
	// cache. Clears do not take it, so a logout or DB nuke never waits on a
	// key fetch or disk read.
	opMu sync.Mutex

	// mu guards the fields below.
	mu sync.Mutex
	// gen counts clears (the logout and DB nuke hooks). Data read before a
	// clear is never cached after it, and is not written back once the clear
	// has run; a write can still land between a logout or DB nuke starting
	// and its hook (see writeLocked).
	gen  uint64
	uid  gregor1.UID
	data T
	// failedUID's entry can never be read by this client (a newer client
	// wrote it), and failErr is the error reading it gave. Kept until a clear,
	// so reads don't go to disk on every call.
	failedUID gregor1.UID
	failErr   error
}

// get returns a private copy of uid's data; see loadLocked.
func (c *userMemCache[T]) get(ctx context.Context, db *encrypteddb.EncryptedDB, key libkb.DbKey,
	uid gregor1.UID, fixup func(*T),
) (T, error) {
	if uid.IsNil() {
		var zero T
		return zero, errNoUID
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	data, _, err := c.loadLocked(ctx, db, key, uid, fixup)
	return data, err
}

// update loads uid's data (see loadLocked), applies edit to a private copy of
// it, and writes the result (see writeLocked). A read error is returned
// without writing anything.
func (c *userMemCache[T]) update(ctx context.Context, db *encrypteddb.EncryptedDB, key libkb.DbKey,
	uid gregor1.UID, fixup func(*T), edit func(*T),
) error {
	if uid.IsNil() {
		return errNoUID
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	data, gen, err := c.loadLocked(ctx, db, key, uid, fixup)
	if err != nil {
		return err
	}
	edit(&data)
	return c.writeLocked(ctx, db, key, uid, data, gen)
}

// cached returns a private copy of uid's data, or the error kept for it, if
// either is in memory, and the current generation.
func (c *userMemCache[T]) cached(uid gregor1.UID) (data T, gen uint64, found bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case uid.Eq(c.uid):
		return c.data.deepCopy(), c.gen, true, nil
	case uid.Eq(c.failedUID):
		return data, c.gen, true, c.failErr
	default:
		return data, c.gen, false, nil
	}
}

// keepReadFailure keeps err, from reading uid's entry, for later reads, unless
// a clear has happened since gen was read or uid is not the active user. It
// returns err.
func (c *userMemCache[T]) keepReadFailure(g *libkb.GlobalContext, uid gregor1.UID, gen uint64,
	err error,
) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen == c.gen && utils.IsActiveUser(g, uid) {
		c.failedUID = uid
		c.failErr = err
	}
	return err
}

// newerOnDisk reports whether key's entry in db has a version newer than c's.
// It reads only the version, so it works when Data can't be decoded (a newer
// client changed its layout).
func (c *userMemCache[T]) newerOnDisk(ctx context.Context, db *encrypteddb.EncryptedDB, key libkb.DbKey) bool {
	var entry struct{ Version int }
	found, err := db.Get(ctx, key, &entry)
	return err == nil && found && entry.Version > c.version
}

// loadLocked returns a private copy of uid's data and the generation to pass
// to writeLocked, from memory or else from key in db. Data read from disk is
// copied (so its maps are made), passed through fixup if it is not nil, and
// cached if uid is the active user. An entry written by a newer client (a
// newer box, or a newer entry version, even one whose data this client can't
// decode) fails, and is kept failing in memory until a clear. Any other entry
// that can never be read (corrupt, or boxed with a key this device no longer
// has) or that is in an older format is deleted and treated as missing. Other
// read errors (such as no key yet) are returned, delete nothing (so a later
// write cannot replace the history with a near-empty one), and are tried
// again on the next call. Callers hold opMu.
func (c *userMemCache[T]) loadLocked(ctx context.Context, db *encrypteddb.EncryptedDB, key libkb.DbKey,
	uid gregor1.UID, fixup func(*T),
) (T, uint64, error) {
	data, gen, found, err := c.cached(uid)
	if found {
		return data, gen, err
	}

	var entry userDiskEntry[T]
	found, err = db.Get(ctx, key, &entry)
	switch {
	case errors.Is(err, encrypteddb.ErrUnsupportedVersion):
		return data, gen, c.keepReadFailure(db.G(), uid, gen, err)
	case errors.Is(err, encrypteddb.ErrUndecodable) && c.newerOnDisk(ctx, db, key):
		return data, gen, c.keepReadFailure(db.G(), uid, gen,
			fmt.Errorf("entry from a newer client can't be decoded: %v", err))
	case err != nil && !encrypteddb.IsUnusableData(err):
		return data, gen, err
	case found && entry.Version > c.version:
		return data, gen, c.keepReadFailure(db.G(), uid, gen,
			fmt.Errorf("entry version %d is newer than %d", entry.Version, c.version))
	case found && entry.Version == c.version:
		data = entry.Data.deepCopy()
		if fixup != nil {
			fixup(&data)
		}
	default:
		// missing, unusable, or in an older format
		if err != nil || found {
			if err := db.Delete(ctx, key); err != nil {
				return data, gen, err
			}
		}
		// T's empty value, with its maps made
		data = data.deepCopy()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if gen == c.gen {
		c.cacheLocked(db.G(), uid, data)
	}
	return data, gen, nil
}

// cacheLocked keeps a copy of data in memory, if uid is the active user.
// Callers hold mu.
func (c *userMemCache[T]) cacheLocked(g *libkb.GlobalContext, uid gregor1.UID, data T) {
	if !utils.IsActiveUser(g, uid) {
		return
	}
	c.uid = uid
	c.data = data.deepCopy()
}

// writeLocked stores data for uid under key in db and, if uid is the active
// user, caches a copy of it. If a clear's hook has run since gen was read, it
// writes nothing and fails with errMemCacheCleared. data is encoded (the
// device key fetch, which fails unless uid is the active user, and boxing)
// before mu is taken; the gen check and the disk write then run together under
// mu, so a logout or DB nuke hook waits on at most one leveldb write. Both
// clears begin before their hooks run (a logout clears the active device, a DB
// nuke the files), so a write encoded before that can still land in between:
// after a logout it is that user's own data under their own key, and after a
// DB nuke it goes into the fresh DB. Callers hold opMu.
func (c *userMemCache[T]) writeLocked(ctx context.Context, db *encrypteddb.EncryptedDB, key libkb.DbKey,
	uid gregor1.UID, data T, gen uint64,
) error {
	dat, err := db.Encode(ctx, userDiskEntry[T]{Version: c.version, Data: data})
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return errMemCacheCleared
	}
	if err := db.PutRaw(key, dat); err != nil {
		return err
	}
	c.cacheLocked(db.G(), uid, data)
	return nil
}

func (c *userMemCache[T]) clearMemCaches() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	var zero T
	c.data = zero
	c.uid = nil
	c.failedUID = nil
	c.failErr = nil
}

func (c *userMemCache[T]) OnLogout(mctx libkb.MetaContext) error {
	c.clearMemCaches()
	return nil
}

func (c *userMemCache[T]) OnDbNuke(mctx libkb.MetaContext) error {
	c.clearMemCaches()
	return nil
}

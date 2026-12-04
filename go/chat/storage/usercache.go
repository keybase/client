package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
)

// errMemCacheCleared is returned for a write dropped because a logout or DB
// nuke cleared the data it was based on.
var errMemCacheCleared = errors.New("local data was cleared during the update")

// userDiskEntry is how a userMemCache's data is stored on disk.
type userDiskEntry[T any] struct {
	Version int
	Data    T
}

// userMemCache holds one user's data in memory, and reads and writes it on
// disk as a userDiskEntry of version. It stores and hands out copies, so no
// caller ever holds the cached value.
type userMemCache[T interface{ deepCopy() T }] struct {
	version int

	// opMu serializes get and update, across every store that shares this
	// cache. Clears do not take it, so a logout or DB nuke never waits on a
	// key fetch or disk read.
	opMu sync.Mutex

	mu sync.Mutex
	// gen counts clears (logout, DB nuke). Data read before a clear is never
	// cached after it, and is written back only if the write lands between a
	// DB nuke and its hooks (see writeLocked).
	gen  uint64
	uid  gregor1.UID
	data T
}

// empty returns T's empty value, with its maps made.
func (c *userMemCache[T]) empty() T {
	var zero T
	return zero.deepCopy()
}

// get returns a private copy of uid's data; see loadLocked.
func (c *userMemCache[T]) get(ctx context.Context, db *encrypteddb.EncryptedDB, key libkb.DbKey,
	uid gregor1.UID, fixup func(*T),
) (T, error) {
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
	c.opMu.Lock()
	defer c.opMu.Unlock()
	data, gen, err := c.loadLocked(ctx, db, key, uid, fixup)
	if err != nil {
		return err
	}
	edit(&data)
	return c.writeLocked(ctx, db, key, uid, data, gen)
}

// cached returns a private copy of uid's data if it is in memory, and the
// current generation.
func (c *userMemCache[T]) cached(uid gregor1.UID) (data T, gen uint64, found bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if uid.Eq(c.uid) {
		return c.data.deepCopy(), c.gen, true
	}
	return data, c.gen, false
}

// loadLocked returns a private copy of uid's data and the generation to pass
// to writeLocked, from memory or else from key in db. Data read from disk is
// copied (so its maps are made), passed through fixup if it is not nil, and
// cached. An entry that can never be read (corrupt, or boxed with a key this
// device no longer has) or that is in an older format is deleted and treated
// as missing. Any other read error, including an entry written by a newer
// client, is returned, and nothing is cached or deleted, so a later write
// cannot replace the history with a near-empty one. Callers hold opMu.
func (c *userMemCache[T]) loadLocked(ctx context.Context, db *encrypteddb.EncryptedDB, key libkb.DbKey,
	uid gregor1.UID, fixup func(*T),
) (T, uint64, error) {
	data, gen, found := c.cached(uid)
	if found {
		return data, gen, nil
	}

	data = c.empty()
	var entry userDiskEntry[T]
	found, err := db.Get(ctx, key, &entry)
	switch {
	case errors.Is(err, encrypteddb.ErrUnsupportedVersion):
		return data, gen, err
	case encrypteddb.IsUnusableData(err):
		if err := db.Delete(ctx, key); err != nil {
			return data, gen, err
		}
	case err != nil:
		return data, gen, err
	case !found:
	case entry.Version > c.version:
		return data, gen, fmt.Errorf("entry version %d is newer than %d", entry.Version, c.version)
	case entry.Version < c.version:
		if err := db.Delete(ctx, key); err != nil {
			return data, gen, err
		}
	default:
		data = entry.Data.deepCopy()
		if fixup != nil {
			fixup(&data)
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if gen == c.gen {
		c.uid = uid
		c.data = data.deepCopy()
	}
	return data, gen, nil
}

// writeLocked stores data for uid under key in db, then caches a copy of it,
// unless a logout or DB nuke cleared the cache since gen was read; then it
// writes nothing and fails with errMemCacheCleared. data is encoded (the
// device key lookup, and boxing) before mu is taken. The disk write runs
// under mu, so the gen check and the write are atomic, which means the logout
// and DB nuke hooks can wait on one leveldb write. A DB nuke clears the files
// before it runs its hooks, so a write that lands in between still goes into
// the fresh DB. Callers hold opMu.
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
	c.uid = uid
	c.data = data.deepCopy()
	return nil
}

func (c *userMemCache[T]) clearMemCaches() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	var zero T
	c.data = zero
	c.uid = nil
}

func (c *userMemCache[T]) OnLogout(mctx libkb.MetaContext) error {
	c.clearMemCaches()
	return nil
}

func (c *userMemCache[T]) OnDbNuke(mctx libkb.MetaContext) error {
	c.clearMemCaches()
	return nil
}

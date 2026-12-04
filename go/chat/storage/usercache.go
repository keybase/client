package storage

import (
	"context"
	"errors"
	"sync"

	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
)

// errMemCacheCleared is returned for a write dropped because a logout or DB
// nuke cleared the data it was based on.
var errMemCacheCleared = errors.New("local data was cleared during the update")

// userMemCache holds one user's data in memory. It stores and hands out
// copies, so no caller ever holds the cached value.
type userMemCache[T interface{ deepCopy() T }] struct {
	sync.RWMutex

	// gen counts clears (logout, DB nuke), so data read before one is never
	// written back after it.
	gen  uint64
	uid  gregor1.UID
	data T
}

// empty returns T's empty value, with its maps made.
func (c *userMemCache[T]) empty() T {
	var zero T
	return zero.deepCopy()
}

// Get returns a copy of uid's data, if cached, and the generation to pass to
// Put or write.
func (c *userMemCache[T]) Get(uid gregor1.UID) (bool, T, uint64) {
	c.RLock()
	defer c.RUnlock()
	if !uid.Eq(c.uid) {
		return false, c.empty(), c.gen
	}
	return true, c.data.deepCopy(), c.gen
}

// Put caches a copy of data for uid, unless the cache was cleared since gen
// was read; then it does nothing.
func (c *userMemCache[T]) Put(uid gregor1.UID, data T, gen uint64) {
	c.Lock()
	defer c.Unlock()
	if gen != c.gen {
		return
	}
	c.uid = uid
	c.data = data.deepCopy()
}

// write stores entry under key in db, then caches a copy of data for uid,
// unless a logout or DB nuke cleared the cache since gen was read; then it
// writes nothing and fails with errMemCacheCleared. entry is encoded (an
// in-memory key lookup, and boxing) before the cache lock is taken. The disk
// write runs under the cache lock, so the gen check and the write are atomic,
// which means the logout and DB nuke hooks can wait on one leveldb write. A DB
// nuke clears the files before it runs its hooks, so a write that lands in
// between still goes into the fresh DB.
func (c *userMemCache[T]) write(ctx context.Context, db *encrypteddb.EncryptedDB, key libkb.DbKey,
	uid gregor1.UID, data T, entry any, gen uint64,
) error {
	dat, err := db.Encode(ctx, entry)
	if err != nil {
		return err
	}
	c.Lock()
	defer c.Unlock()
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
	c.Lock()
	defer c.Unlock()
	c.gen++
	c.data = c.empty()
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

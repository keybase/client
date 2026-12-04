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

	mu sync.RWMutex
	// gen counts clears (logout, DB nuke). Data read before a clear is never
	// cached after it, and is written back only if the write lands between a
	// DB nuke and its hooks (see write).
	gen  uint64
	uid  gregor1.UID
	data T
}

// empty returns T's empty value, with its maps made.
func (c *userMemCache[T]) empty() T {
	var zero T
	return zero.deepCopy()
}

// load returns a private copy of uid's data and the generation to pass to
// write, from memory or else from key in db. Data read from disk goes through
// fixup, and is cached. An entry that can never be read (corrupt, or boxed
// with a key this device no longer has) or that is in an older format is
// deleted and treated as missing. Any other read error, including an entry
// written by a newer client, is returned, and nothing is cached or deleted,
// so a later write cannot replace the history with a near-empty one.
func (c *userMemCache[T]) load(ctx context.Context, db *encrypteddb.EncryptedDB, key libkb.DbKey,
	uid gregor1.UID, fixup func(T) T,
) (T, uint64, error) {
	c.mu.RLock()
	gen := c.gen
	found := uid.Eq(c.uid)
	data := c.empty()
	if found {
		data = c.data.deepCopy()
	}
	c.mu.RUnlock()
	if found {
		return data, gen, nil
	}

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
		data = fixup(entry.Data)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if gen == c.gen {
		c.uid = uid
		c.data = data.deepCopy()
	}
	return data, gen, nil
}

// write stores data for uid under key in db, then caches a copy of it, unless
// a logout or DB nuke cleared the cache since gen was read; then it writes
// nothing and fails with errMemCacheCleared. data is encoded (an in-memory key
// lookup, and boxing) before the cache lock is taken. The disk write runs
// under the cache lock, so the gen check and the write are atomic, which means
// the logout and DB nuke hooks can wait on one leveldb write. A DB nuke clears
// the files before it runs its hooks, so a write that lands in between still
// goes into the fresh DB.
func (c *userMemCache[T]) write(ctx context.Context, db *encrypteddb.EncryptedDB, key libkb.DbKey,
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

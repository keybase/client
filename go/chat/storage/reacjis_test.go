package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

// testKey is the secretbox key edge for stores in tests with no server-signed-up
// user. onFetch, if set, runs once at the next key fetch, which a put does
// after reading its data and before writing it back.
type testKey struct {
	key     [32]byte
	err     error
	onFetch func()
}

// db is a store's encryptedDB, boxed with k.
func (k *testKey) db(g *libkb.GlobalContext) func(gregor1.UID) *encrypteddb.EncryptedDB {
	return func(gregor1.UID) *encrypteddb.EncryptedDB {
		return encrypteddb.New(g, func(g *libkb.GlobalContext) *libkb.JSONLocalDb { return g.LocalChatDb },
			func(context.Context) ([32]byte, error) {
				if f := k.onFetch; f != nil {
					k.onFetch = nil
					f()
				}
				return k.key, k.err
			})
	}
}

// setupReacjiTest returns the devices it switched to "testuser" with, for a
// test to switch users and back.
func setupReacjiTest(t *testing.T, name string) (kbtest.ChatTestContext, *testKey, gregor1.UID,
	*kbtest.TestDevices,
) {
	tc := setupCommonTest(t, name)
	tc.ChatG.EmojiSource = types.DummyEmojiSource{}
	reacjiMemCache.clearMemCaches()
	t.Cleanup(reacjiMemCache.clearMemCaches)
	// the cache keeps only the active user's data
	devices := &kbtest.TestDevices{}
	uid := devices.SwitchTo(tc.TestContext, "testuser")
	return tc, &testKey{key: [32]byte{1}}, uid, devices
}

func newTestReacjiStore(tc kbtest.ChatTestContext, k *testKey) *ReacjiStore {
	s := NewReacjiStore(tc.Context())
	s.encryptedDB = k.db(tc.G)
	return s
}

// Callers make a fresh ReacjiStore per call while the data lives in the
// package-level reacjiMemCache, so stores used from different goroutines must
// not share (or hand out) the cached maps.
func TestReacjiStoreConcurrentStores(t *testing.T) {
	tc, k, uid, _ := setupReacjiTest(t, "reacjiConcurrent")
	defer tc.Cleanup()
	ctx := context.TODO()

	const workers = 8
	const iters = 25
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iters {
				if err := newTestReacjiStore(tc, k).PutReacji(ctx, uid, ":tada:"); err != nil {
					t.Error(err)
					return
				}
				newTestReacjiStore(tc, k).UserReacjis(ctx, uid)
				data := newTestReacjiStore(tc, k).GetInternalStore(ctx, uid)
				// callers own what they are handed
				data.FrequencyMap[":joy:"]++
				data.MtimeMap[":joy:"] = 0
			}
		}()
	}
	wg.Wait()

	data := newTestReacjiStore(tc, k).GetInternalStore(ctx, uid)
	require.Equal(t, workers*iters, data.FrequencyMap[":tada:"])
	require.Zero(t, data.FrequencyMap[":joy:"])
}

func TestReacjiStoreUserReacjisOrder(t *testing.T) {
	tc, k, uid, _ := setupReacjiTest(t, "reacjiOrder")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestReacjiStore(tc, k)

	require.Equal(t, keybase1.UserReacjis{TopReacjis: DefaultTopReacjis}, store.UserReacjis(ctx, uid))

	// sorted so that ties on score order newest first
	reactions := []keybase1.UserReacji{
		{Name: ":third_place_medal:"},
		{Name: ":second_place_medal:"},
		{Name: ":first_place_medal:"},
		{Name: ":a:"},
		{Name: ":8ball:"},
		{Name: ":1234:"},
		{Name: ":100:"},
	}
	for i, r := range reactions {
		require.NoError(t, store.PutReacji(ctx, uid, r.Name))
		var expected keybase1.UserReacjis
		for j := i; j >= 0; j-- {
			expected.TopReacjis = append(expected.TopReacjis, reactions[j])
		}
		expected.TopReacjis = append(expected.TopReacjis,
			DefaultTopReacjis[:max(0, len(DefaultTopReacjis)-i-1)]...)
		require.Equal(t, expected, store.UserReacjis(ctx, uid), "after %s", r.Name)
	}

	require.NoError(t, store.PutReacji(ctx, uid, ":a:"))
	expected := keybase1.UserReacjis{TopReacjis: []keybase1.UserReacji{
		{Name: ":a:"},
		{Name: ":100:"},
		{Name: ":1234:"},
		{Name: ":8ball:"},
		{Name: ":first_place_medal:"},
		{Name: ":second_place_medal:"},
		{Name: ":third_place_medal:"},
	}}
	require.Equal(t, expected, store.UserReacjis(ctx, uid))

	require.NoError(t, store.PutSkinTone(ctx, uid, 4))
	expected.SkinTone = 4
	require.Equal(t, expected, store.UserReacjis(ctx, uid))
}

// A logout or DB nuke that lands while a put waits on the device key must not
// have the cleared data written back to memory or disk.
func TestReacjiStoreNukeDuringPut(t *testing.T) {
	tc, k, uid, _ := setupReacjiTest(t, "reacjiNukeDuringPut")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestReacjiStore(tc, k)

	require.NoError(t, store.PutReacji(ctx, uid, ":tada:"))
	k.onFetch = func() {
		_, err := tc.G.LocalChatDb.Nuke()
		require.NoError(t, err)
		require.NoError(t, reacjiMemCache.OnDbNuke(libkb.NewMetaContextForTest(tc.TestContext)))
	}
	// dropped, so the caller must not report it saved
	require.ErrorIs(t, store.PutReacji(ctx, uid, ":tada:"), errMemCacheCleared)

	_, found, err := tc.G.LocalChatDb.GetRaw(store.dbKey(uid))
	require.NoError(t, err)
	require.False(t, found, "the nuked entry was written back to disk")
	require.Empty(t, store.GetInternalStore(ctx, uid).FrequencyMap)

	k.onFetch = func() { reacjiMemCache.clearMemCaches() }
	require.ErrorIs(t, store.PutSkinTone(ctx, uid, 3), errMemCacheCleared)
	require.Zero(t, store.GetInternalStore(ctx, uid).SkinTone)
}

// An entry that cannot be read right now (here: the key is unavailable) must
// not be replaced by a near-empty map, nor cached as empty.
func TestReacjiStoreReadErrorKeepsHistory(t *testing.T) {
	tc, k, uid, _ := setupReacjiTest(t, "reacjiReadError")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestReacjiStore(tc, k)

	for range 3 {
		require.NoError(t, store.PutReacji(ctx, uid, ":tada:"))
	}
	reacjiMemCache.clearMemCaches()

	k.err = errors.New("key unavailable")
	require.Error(t, store.PutReacji(ctx, uid, ":joy:"))
	require.Error(t, store.PutSkinTone(ctx, uid, 3))
	require.Equal(t, keybase1.UserReacjis{TopReacjis: DefaultTopReacjis}, store.UserReacjis(ctx, uid))

	k.err = nil
	data := store.GetInternalStore(ctx, uid)
	require.Equal(t, map[string]int{":tada:": 3}, data.FrequencyMap)
	require.Zero(t, data.SkinTone)
}

// An entry that can never be read (corrupt, or boxed with a key this device no
// longer has) is dropped, so puts start a fresh history instead of failing
// forever.
func TestReacjiStoreUnusableEntryIsDropped(t *testing.T) {
	for _, tt := range []struct {
		name  string
		spoil func(t *testing.T, tc kbtest.ChatTestContext, store *ReacjiStore, uid gregor1.UID, k *testKey)
	}{
		{"corrupt", func(t *testing.T, tc kbtest.ChatTestContext, store *ReacjiStore, uid gregor1.UID, _ *testKey) {
			require.NoError(t, tc.G.LocalChatDb.PutRaw(store.dbKey(uid), []byte("not a box")))
		}},
		{"other key", func(_ *testing.T, _ kbtest.ChatTestContext, _ *ReacjiStore, _ gregor1.UID, k *testKey) {
			k.key = [32]byte{2}
		}},
		{"undecodable data", func(t *testing.T, _ kbtest.ChatTestContext, store *ReacjiStore, uid gregor1.UID, _ *testKey) {
			require.NoError(t, store.encryptedDB(uid).Put(context.TODO(), store.dbKey(uid),
				userDiskEntry[string]{Version: reacjiDiskVersion, Data: "not reacjis"}))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tc, k, uid, _ := setupReacjiTest(t, "reacjiUnusable")
			defer tc.Cleanup()
			ctx := context.TODO()
			store := newTestReacjiStore(tc, k)

			require.NoError(t, store.PutReacji(ctx, uid, ":tada:"))
			reacjiMemCache.clearMemCaches()
			tt.spoil(t, tc, store, uid, k)

			require.NoError(t, store.PutReacji(ctx, uid, ":joy:"))
			reacjiMemCache.clearMemCaches()
			require.Equal(t, map[string]int{":joy:": 1}, store.GetInternalStore(ctx, uid).FrequencyMap)
		})
	}
}

// An entry a newer client wrote (after a downgrade) is that client's history:
// read it as an error, and never delete or overwrite it. The failure is kept
// in memory until a logout or DB nuke, so reads don't go to disk every time.
func TestReacjiStoreNewerEntryIsKept(t *testing.T) {
	for _, tt := range []struct {
		name  string
		write func(t *testing.T, tc kbtest.ChatTestContext, store *ReacjiStore, uid gregor1.UID)
	}{
		{"newer box", func(t *testing.T, tc kbtest.ChatTestContext, store *ReacjiStore, uid gregor1.UID) {
			dat, err := libkb.MPackEncode(struct{ V int }{V: 2})
			require.NoError(t, err)
			require.NoError(t, tc.G.LocalChatDb.PutRaw(store.dbKey(uid), dat))
		}},
		{"newer format", func(t *testing.T, _ kbtest.ChatTestContext, store *ReacjiStore, uid gregor1.UID) {
			require.NoError(t, store.encryptedDB(uid).Put(context.TODO(), store.dbKey(uid),
				userDiskEntry[ReacjiInternalStorage]{Version: reacjiDiskVersion + 1}))
		}},
		{"newer format, data this client can't decode", func(t *testing.T, _ kbtest.ChatTestContext, store *ReacjiStore, uid gregor1.UID) {
			require.NoError(t, store.encryptedDB(uid).Put(context.TODO(), store.dbKey(uid),
				userDiskEntry[string]{Version: reacjiDiskVersion + 1, Data: "a newer layout"}))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tc, k, uid, _ := setupReacjiTest(t, "reacjiNewerEntry")
			defer tc.Cleanup()
			ctx := context.TODO()
			store := newTestReacjiStore(tc, k)
			tt.write(t, tc, store, uid)
			before, found, err := tc.G.LocalChatDb.GetRaw(store.dbKey(uid))
			require.NoError(t, err)
			require.True(t, found)

			require.Error(t, store.PutReacji(ctx, uid, ":joy:"))
			require.Empty(t, store.GetInternalStore(ctx, uid).FrequencyMap)
			after, found, err := tc.G.LocalChatDb.GetRaw(store.dbKey(uid))
			require.NoError(t, err)
			require.True(t, found, "the newer client's entry was deleted")
			require.Equal(t, before, after)

			// a readable entry put straight on disk is not seen until a clear
			require.NoError(t, store.encryptedDB(uid).Put(ctx, store.dbKey(uid), userDiskEntry[ReacjiInternalStorage]{
				Version: reacjiDiskVersion,
				Data:    ReacjiInternalStorage{FrequencyMap: map[string]int{":tada:": 1}},
			}))
			require.Empty(t, store.GetInternalStore(ctx, uid).FrequencyMap, "the read failure was not kept")
			require.Error(t, store.PutSkinTone(ctx, uid, 3))
			reacjiMemCache.clearMemCaches()
			require.Equal(t, map[string]int{":tada:": 1}, store.GetInternalStore(ctx, uid).FrequencyMap)
		})
	}
}

// failingCustomEmojiSource treats one emoji as custom and fails to harvest it,
// as a transient emoji source error would.
type failingCustomEmojiSource struct {
	types.DummyEmojiSource
}

func (failingCustomEmojiSource) IsStockEmoji(alias string) bool { return alias != ":custom-one:" }

func (failingCustomEmojiSource) Harvest(context.Context, string, gregor1.UID, chat1.ConversationID,
	types.EmojiHarvestMode,
) ([]chat1.HarvestedEmoji, error) {
	return nil, errors.New("harvest failed")
}

func TestReacjiStoreFailedHarvestKeepsHistory(t *testing.T) {
	tc, k, uid, _ := setupReacjiTest(t, "reacjiFailedHarvest")
	defer tc.Cleanup()
	tc.ChatG.EmojiSource = failingCustomEmojiSource{}
	ctx := context.TODO()
	store := newTestReacjiStore(tc, k)

	require.NoError(t, store.PutReacji(ctx, uid, ":custom-one:"))
	require.Equal(t, keybase1.UserReacjis{TopReacjis: DefaultTopReacjis}, store.UserReacjis(ctx, uid))
	require.Equal(t, 1, store.GetInternalStore(ctx, uid).FrequencyMap[":custom-one:"])

	// the next put saves whatever is in memory
	require.NoError(t, store.PutReacji(ctx, uid, ":tada:"))
	reacjiMemCache.clearMemCaches()
	require.Equal(t, map[string]int{":custom-one:": 1, ":tada:": 1},
		store.GetInternalStore(ctx, uid).FrequencyMap)
}

// A call still running for the previous user must not read or write that
// user's entry with the new user's key.
func TestReacjiStoreLeftoverCallAfterSwitch(t *testing.T) {
	tc, _, alice, devices := setupReacjiTest(t, "reacjiLeftoverCall")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := NewReacjiStore(tc.Context())

	require.NoError(t, store.PutReacji(ctx, alice, ":tada:"))

	// the memory cache still holds alice's data, as it does for a call that
	// read it just before the switch
	devices.SwitchTo(tc.TestContext, "testuser2")
	require.Error(t, store.PutReacji(ctx, alice, ":tada:"))
	reacjiMemCache.clearMemCaches()
	require.Error(t, store.PutReacji(ctx, alice, ":tada:"))

	// logged out
	require.NoError(t, tc.G.ActiveDevice.Clear())
	require.ErrorAs(t, store.PutReacji(ctx, alice, ":tada:"), &libkb.LoginRequiredError{})

	devices.SwitchTo(tc.TestContext, "testuser")
	reacjiMemCache.clearMemCaches()
	require.Equal(t, map[string]int{":tada:": 1}, store.GetInternalStore(ctx, alice).FrequencyMap)
}

func (c *userMemCache[T]) cachedUID() gregor1.UID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.uid
}

// A late call for a user who is no longer logged in must not take the cache
// from the active user.
func TestReacjiStoreCachesOnlyActiveUser(t *testing.T) {
	tc, k, uid, _ := setupReacjiTest(t, "reacjiCachesOnlyActiveUser")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestReacjiStore(tc, k)

	require.NoError(t, store.PutReacji(ctx, uid, ":tada:"))
	require.Empty(t, store.GetInternalStore(ctx, gregor1.UID(libkb.UsernameToUID("testuser2").ToBytes())).FrequencyMap)
	require.Equal(t, uid, reacjiMemCache.cachedUID(), "another user's read took the cache")
}

// An empty uid is nobody's: refuse it rather than serve or save under it.
func TestReacjiStoreRefusesEmptyUID(t *testing.T) {
	tc, k, _, _ := setupReacjiTest(t, "reacjiRefusesEmptyUID")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestReacjiStore(tc, k)

	require.Error(t, store.PutReacji(ctx, nil, ":tada:"))
	_, found, err := tc.G.LocalChatDb.GetRaw(store.dbKey(nil))
	require.NoError(t, err)
	require.False(t, found, "a put for an empty uid was saved")
}

// The history is capped, but never by evicting the reacji being saved: a new
// one scores below every reacji used more than once.
func TestReacjiStoreHistoryIsCapped(t *testing.T) {
	tc, k, uid, _ := setupReacjiTest(t, "reacjiCapped")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestReacjiStore(tc, k)

	for i := range reacjiMaxHistory {
		name := fmt.Sprintf(":custom%03d:", i)
		require.NoError(t, store.PutReacji(ctx, uid, name))
		require.NoError(t, store.PutReacji(ctx, uid, name))
	}
	require.NoError(t, store.PutReacji(ctx, uid, ":custom-fresh:"))

	reacjiMemCache.clearMemCaches()
	data := store.GetInternalStore(ctx, uid)
	require.Len(t, data.FrequencyMap, reacjiMaxHistory)
	require.Contains(t, data.FrequencyMap, ":custom-fresh:")
	// the rest tie on score, so the alphabetically last one went
	require.NotContains(t, data.FrequencyMap, fmt.Sprintf(":custom%03d:", reacjiMaxHistory-1))
	require.Len(t, data.MtimeMap, reacjiMaxHistory)
	for name := range data.FrequencyMap {
		require.Contains(t, data.MtimeMap, name)
	}
}

// History read from disk counts every alias of an emoji under one name, with
// the latest mtime of any of them.
func TestReacjiStoreMergesAliasesOnRead(t *testing.T) {
	tc, k, uid, _ := setupReacjiTest(t, "reacjiMergesAliases")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestReacjiStore(tc, k)
	normalized, alias := ":ok_woman:", ":woman-gesturing-ok:"
	require.Equal(t, normalized, NormalizeShortCode(alias))
	require.NoError(t, store.encryptedDB(uid).Put(ctx, store.dbKey(uid), userDiskEntry[ReacjiInternalStorage]{
		Version: reacjiDiskVersion,
		Data: ReacjiInternalStorage{
			FrequencyMap: map[string]int{normalized: 2, alias: 3, ":tada:": 1},
			MtimeMap:     map[string]gregor1.Time{normalized: 1, alias: 5, ":tada:": 2},
		},
	}))

	data := store.GetInternalStore(ctx, uid)
	require.Equal(t, map[string]int{normalized: 5, ":tada:": 1}, data.FrequencyMap)
	require.Equal(t, map[string]gregor1.Time{normalized: 5, ":tada:": 2}, data.MtimeMap)
}

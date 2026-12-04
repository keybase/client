package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

func setupGiphyTest(t *testing.T, name string) (kbtest.ChatTestContext, *testKey, gregor1.UID) {
	tc := setupCommonTest(t, name)
	giphyMemCache.clearMemCaches()
	t.Cleanup(giphyMemCache.clearMemCaches)
	return tc, &testKey{key: [32]byte{1}}, gregor1.UID(libkb.UsernameToUID("testuser").ToBytes())
}

func newTestGiphyStore(tc kbtest.ChatTestContext, k *testKey) *GiphyStore {
	s := NewGiphyStore(tc.Context())
	s.keyFn = k.userFn
	return s
}

// Callers make a fresh GiphyStore per call while the data lives in the
// package-level giphyMemCache, so stores used from different goroutines must
// not share the cached map.
func TestGiphyStoreConcurrentStores(t *testing.T) {
	tc, k, uid := setupGiphyTest(t, "giphyConcurrent")
	defer tc.Cleanup()
	ctx := context.TODO()
	giphy := chat1.GiphySearchResult{TargetUrl: "url1"}

	const workers = 8
	const iters = 25
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iters {
				if err := newTestGiphyStore(tc, k).Put(ctx, uid, giphy); err != nil {
					t.Error(err)
					return
				}
				newTestGiphyStore(tc, k).GiphyResults(ctx, uid, 5)
			}
		}()
	}
	wg.Wait()

	var entry userDiskEntry[GiphyInternalStorage]
	store := newTestGiphyStore(tc, k)
	found, err := store.encryptedDB(uid).Get(ctx, store.dbKey(uid), &entry)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, workers*iters, entry.Data.Results[giphy.TargetUrl].Count)
}

// A logout or DB nuke that lands while a put waits on the device key must not
// have the cleared data written back to memory or disk.
func TestGiphyStoreNukeDuringPut(t *testing.T) {
	tc, k, uid := setupGiphyTest(t, "giphyNukeDuringPut")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestGiphyStore(tc, k)

	require.NoError(t, store.Put(ctx, uid, chat1.GiphySearchResult{TargetUrl: "url1"}))
	k.onFetch = func() {
		_, err := tc.G.LocalChatDb.Nuke()
		require.NoError(t, err)
		require.NoError(t, giphyMemCache.OnDbNuke(libkb.NewMetaContextForTest(tc.TestContext)))
	}
	// dropped, so the caller must not report it saved
	require.ErrorIs(t, store.Put(ctx, uid, chat1.GiphySearchResult{TargetUrl: "url2"}), errMemCacheCleared)

	_, found, err := tc.G.LocalChatDb.GetRaw(store.dbKey(uid))
	require.NoError(t, err)
	require.False(t, found, "the nuked entry was written back to disk")
	require.Empty(t, store.GiphyResults(ctx, uid, 5))
}

// An entry that cannot be read right now (here: the key is unavailable) must
// not be replaced by a near-empty map, nor cached as empty.
func TestGiphyStoreReadErrorKeepsHistory(t *testing.T) {
	tc, k, uid := setupGiphyTest(t, "giphyReadError")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestGiphyStore(tc, k)

	giphy1 := chat1.GiphySearchResult{TargetUrl: "url1"}
	require.NoError(t, store.Put(ctx, uid, giphy1))
	giphyMemCache.clearMemCaches()

	k.err = errors.New("key unavailable")
	require.Error(t, store.Put(ctx, uid, chat1.GiphySearchResult{TargetUrl: "url2"}))
	require.Empty(t, store.GiphyResults(ctx, uid, 5))

	k.err = nil
	require.Equal(t, []chat1.GiphySearchResult{giphy1}, store.GiphyResults(ctx, uid, 5))
}

// A corrupt entry is dropped, so puts start a fresh history instead of
// failing forever.
func TestGiphyStoreCorruptEntryIsDropped(t *testing.T) {
	tc, k, uid := setupGiphyTest(t, "giphyCorrupt")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestGiphyStore(tc, k)

	require.NoError(t, store.Put(ctx, uid, chat1.GiphySearchResult{TargetUrl: "url1"}))
	giphyMemCache.clearMemCaches()
	require.NoError(t, tc.G.LocalChatDb.PutRaw(store.dbKey(uid), []byte("not a box")))

	giphy2 := chat1.GiphySearchResult{TargetUrl: "url2"}
	require.NoError(t, store.Put(ctx, uid, giphy2))
	giphyMemCache.clearMemCaches()
	require.Equal(t, []chat1.GiphySearchResult{giphy2}, store.GiphyResults(ctx, uid, 5))
}

// The history is capped, but never by evicting the pick being saved: a new
// pick scores below every result used more than once.
func TestGiphyStoreResultsAreCapped(t *testing.T) {
	tc, k, uid := setupGiphyTest(t, "giphyCapped")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestGiphyStore(tc, k)

	for i := range giphyMaxResults {
		res := chat1.GiphySearchResult{TargetUrl: fmt.Sprintf("url%03d", i)}
		require.NoError(t, store.Put(ctx, uid, res))
		require.NoError(t, store.Put(ctx, uid, res))
	}
	fresh := chat1.GiphySearchResult{TargetUrl: "url-fresh"}
	require.NoError(t, store.Put(ctx, uid, fresh))

	giphyMemCache.clearMemCaches()
	results := store.GiphyResults(ctx, uid, giphyMaxResults+1)
	require.Len(t, results, giphyMaxResults)
	require.Equal(t, fresh, results[len(results)-1])
	// the rest tie on score, so the alphabetically last one went
	require.Equal(t, fmt.Sprintf("url%03d", giphyMaxResults-2), results[len(results)-2].TargetUrl)
}

package storage

import (
	"context"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

// Callers make a fresh GiphyStore per call while the data lives in the
// package-level giphyMemCache, so stores used from different goroutines must
// share one lock.
func TestGiphyStoreConcurrentStores(t *testing.T) {
	tc := setupCommonTest(t, "giphyConcurrent")
	defer tc.Cleanup()
	giphyMemCache.clearMemCaches()
	defer giphyMemCache.clearMemCaches()

	var key [32]byte
	key[0] = 1
	newStore := func() *GiphyStore {
		s := NewGiphyStore(tc.Context())
		db := encrypteddb.New(tc.G,
			func(g *libkb.GlobalContext) *libkb.JSONLocalDb { return g.LocalChatDb }, fixedKeyFn(&key))
		s.encryptedDB = func(gregor1.UID) *encrypteddb.EncryptedDB { return db }
		return s
	}
	uid := gregor1.UID(libkb.UsernameToUID("testuser").ToBytes())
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
				if err := newStore().Put(ctx, uid, giphy); err != nil {
					t.Error(err)
					return
				}
				newStore().GiphyResults(ctx, uid, 5)
			}
		}()
	}
	wg.Wait()

	data := newStore().populateCacheLocked(ctx, uid)
	require.Equal(t, workers*iters, data.Results[giphy.TargetUrl].Count)
}

// A write for one user that runs after another user became active must not
// encrypt that user's history with the new user's key, and the failed read
// before it must not leave an empty history for a later write to save.
func TestHistoryStoresUseUIDKey(t *testing.T) {
	for _, store := range []struct {
		name  string
		clear func()
		put   func(context.Context, *globals.Context, gregor1.UID, string) error
		get   func(context.Context, *globals.Context, gregor1.UID) []string
	}{{
		name:  "reacji",
		clear: reacjiMemCache.clearMemCaches,
		put: func(ctx context.Context, g *globals.Context, uid gregor1.UID, item string) error {
			return NewReacjiStore(g).PutReacji(ctx, uid, item)
		},
		get: func(ctx context.Context, g *globals.Context, uid gregor1.UID) []string {
			return slices.Sorted(maps.Keys(NewReacjiStore(g).GetInternalStore(ctx, uid).FrequencyMap))
		},
	}, {
		name:  "giphy",
		clear: giphyMemCache.clearMemCaches,
		put: func(ctx context.Context, g *globals.Context, uid gregor1.UID, item string) error {
			return NewGiphyStore(g).Put(ctx, uid, chat1.GiphySearchResult{TargetUrl: item})
		},
		get: func(ctx context.Context, g *globals.Context, uid gregor1.UID) (res []string) {
			for _, r := range NewGiphyStore(g).GiphyResults(ctx, uid, 5) {
				res = append(res, r.TargetUrl)
			}
			slices.Sort(res)
			return res
		},
	}} {
		t.Run(store.name, func(t *testing.T) {
			tc := setupCommonTest(t, store.name+"UIDKey")
			defer tc.Cleanup()
			store.clear()
			defer store.clear()
			ctx := context.TODO()
			g := tc.Context()
			var devices kbtest.TestDevices

			uidA := devices.SwitchTo(tc.TestContext, "testuser")
			require.NoError(t, store.put(ctx, g, uidA, ":tada:"))

			store.clear()
			devices.SwitchTo(tc.TestContext, "testuser2")
			require.Error(t, store.put(ctx, g, uidA, ":joy:"))

			devices.SwitchTo(tc.TestContext, "testuser")
			require.NoError(t, store.put(ctx, g, uidA, ":+1:"))
			store.clear()
			require.Equal(t, []string{":+1:", ":tada:"}, store.get(ctx, g, uidA))
		})
	}
}

func TestGiphyMemCacheClearedOnDbNuke(t *testing.T) {
	tc := setupCommonTest(t, "giphyHooks")
	defer tc.Cleanup()
	SetupGlobalHooks(tc.Context())
	defer giphyMemCache.clearMemCaches()
	uid := gregor1.UID(libkb.UsernameToUID("testuser").ToBytes())

	giphyMemCache.Put(uid, NewGiphyInternalStorage())
	tc.G.CallDbNukeHooks(libkb.NewMetaContextForTest(tc.TestContext))
	found, _ := giphyMemCache.Get(uid)
	require.False(t, found)
}

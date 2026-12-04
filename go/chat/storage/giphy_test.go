package storage

import (
	"context"
	"sync"
	"testing"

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
// encrypt that user's history with the new user's key.
func TestGiphyStoreUsesUIDKey(t *testing.T) {
	tc := setupCommonTest(t, "giphyUIDKey")
	defer tc.Cleanup()
	giphyMemCache.clearMemCaches()
	defer giphyMemCache.clearMemCaches()
	ctx := context.TODO()
	var devices kbtest.TestDevices
	first := chat1.GiphySearchResult{TargetUrl: "url1"}

	uidA := devices.SwitchTo(tc.TestContext, "testuser")
	require.NoError(t, NewGiphyStore(tc.Context()).Put(ctx, uidA, first))

	giphyMemCache.clearMemCaches()
	devices.SwitchTo(tc.TestContext, "testuser2")
	lateErr := NewGiphyStore(tc.Context()).Put(ctx, uidA, chat1.GiphySearchResult{TargetUrl: "url2"})

	giphyMemCache.clearMemCaches()
	devices.SwitchTo(tc.TestContext, "testuser")
	require.Equal(t, []chat1.GiphySearchResult{first}, NewGiphyStore(tc.Context()).GiphyResults(ctx, uidA, 5))
	require.Error(t, lateErr)
}

func TestGiphyMemCacheClearedOnLogoutAndDbNuke(t *testing.T) {
	tc := setupCommonTest(t, "giphyHooks")
	defer tc.Cleanup()
	SetupGlobalHooks(tc.Context())
	defer giphyMemCache.clearMemCaches()
	uid := gregor1.UID(libkb.UsernameToUID("testuser").ToBytes())
	mctx := libkb.NewMetaContextForTest(tc.TestContext)

	giphyMemCache.Put(uid, NewGiphyInternalStorage())
	tc.G.CallLogoutHooks(mctx)
	found, _ := giphyMemCache.Get(uid)
	require.False(t, found)

	giphyMemCache.Put(uid, NewGiphyInternalStorage())
	tc.G.CallDbNukeHooks(mctx)
	found, _ = giphyMemCache.Get(uid)
	require.False(t, found)
}

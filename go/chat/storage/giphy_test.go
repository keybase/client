package storage

import (
	"context"
	"sync"
	"testing"

	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

// Callers make a fresh GiphyStore per call while the data lives in the
// package-level giphyMemCache, so stores used from different goroutines must
// not share the cached map.
func TestGiphyStoreConcurrentStores(t *testing.T) {
	tc := setupCommonTest(t, "giphyConcurrent")
	defer tc.Cleanup()
	giphyMemCache.clearMemCaches()
	defer giphyMemCache.clearMemCaches()

	var key [32]byte
	key[0] = 1
	newStore := func() *GiphyStore {
		s := NewGiphyStore(tc.Context())
		s.encryptedDB = encrypteddb.New(tc.G,
			func(g *libkb.GlobalContext) *libkb.JSONLocalDb { return g.LocalChatDb }, fixedKeyFn(&key))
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

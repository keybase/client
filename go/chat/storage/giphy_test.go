package storage

import (
	"context"
	"fmt"
	"testing"

	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

func setupGiphyTest(t *testing.T, name string) (kbtest.ChatTestContext, *testKey, gregor1.UID) {
	tc := setupCommonTest(t, name)
	giphyMemCache.clearMemCaches()
	t.Cleanup(giphyMemCache.clearMemCaches)
	// the cache keeps only the active user's data
	var devices kbtest.TestDevices
	uid := devices.SwitchTo(tc.TestContext, "testuser")
	return tc, &testKey{key: [32]byte{1}}, uid
}

func newTestGiphyStore(tc kbtest.ChatTestContext, k *testKey) *GiphyStore {
	s := NewGiphyStore(tc.Context())
	s.encryptedDB = k.db(tc.G)
	return s
}

// The loading, caching and failure handling is shared with ReacjiStore and
// tested there; this checks that picks are saved and ranked.
func TestGiphyStorePutAndRank(t *testing.T) {
	tc, k, uid := setupGiphyTest(t, "giphyPutAndRank")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestGiphyStore(tc, k)
	require.Empty(t, store.GiphyResults(ctx, uid, 5))

	giphy1 := chat1.GiphySearchResult{TargetUrl: "url1"}
	giphy2 := chat1.GiphySearchResult{TargetUrl: "url2"}
	require.NoError(t, store.Put(ctx, uid, giphy1))
	require.NoError(t, store.Put(ctx, uid, giphy2))
	require.NoError(t, store.Put(ctx, uid, giphy2))
	require.Equal(t, []chat1.GiphySearchResult{giphy2, giphy1}, store.GiphyResults(ctx, uid, 5))
	require.Equal(t, []chat1.GiphySearchResult{giphy2}, store.GiphyResults(ctx, uid, 1))

	giphyMemCache.clearMemCaches()
	require.Equal(t, []chat1.GiphySearchResult{giphy2, giphy1}, store.GiphyResults(ctx, uid, 5))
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

package storage

import (
	"context"
	"sync"
	"testing"

	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

// Callers make a fresh ReacjiStore per call while the data lives in the
// package-level reacjiMemCache, so stores used from different goroutines must
// share one lock.
func TestReacjiStoreConcurrentStores(t *testing.T) {
	tc := setupCommonTest(t, "reacjiConcurrent")
	defer tc.Cleanup()
	tc.ChatG.EmojiSource = types.DummyEmojiSource{}
	reacjiMemCache.clearMemCaches()
	defer reacjiMemCache.clearMemCaches()

	var key [32]byte
	key[0] = 1
	newStore := func() *ReacjiStore {
		s := NewReacjiStore(tc.Context())
		db := encrypteddb.New(tc.G,
			func(g *libkb.GlobalContext) *libkb.JSONLocalDb { return g.LocalChatDb }, fixedKeyFn(&key))
		s.encryptedDB = func(gregor1.UID) *encrypteddb.EncryptedDB { return db }
		return s
	}
	uid := gregor1.UID(libkb.UsernameToUID("testuser").ToBytes())
	ctx := context.TODO()

	const workers = 8
	const iters = 25
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iters {
				if err := newStore().PutReacji(ctx, uid, ":tada:"); err != nil {
					t.Error(err)
					return
				}
				newStore().UserReacjis(ctx, uid)
			}
		}()
	}
	wg.Wait()

	data := newStore().GetInternalStore(ctx, uid)
	require.Equal(t, workers*iters, data.FrequencyMap[":tada:"])
}

package storage

import (
	"context"
	"sync"
	"testing"

	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/kbtest"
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

// A write for one user that runs after another user became active must not
// encrypt that user's history with the new user's key.
func TestReacjiStoreUsesUIDKey(t *testing.T) {
	tc := setupCommonTest(t, "reacjiUIDKey")
	defer tc.Cleanup()
	tc.ChatG.EmojiSource = types.DummyEmojiSource{}
	reacjiMemCache.clearMemCaches()
	defer reacjiMemCache.clearMemCaches()
	ctx := context.TODO()
	var devices kbtest.TestDevices

	uidA := devices.SwitchTo(tc.TestContext, "testuser")
	require.NoError(t, NewReacjiStore(tc.Context()).PutReacji(ctx, uidA, ":tada:"))

	reacjiMemCache.clearMemCaches()
	devices.SwitchTo(tc.TestContext, "testuser2")
	lateErr := NewReacjiStore(tc.Context()).PutReacji(ctx, uidA, ":joy:")

	reacjiMemCache.clearMemCaches()
	devices.SwitchTo(tc.TestContext, "testuser")
	data := NewReacjiStore(tc.Context()).GetInternalStore(ctx, uidA)
	require.Equal(t, map[string]int{":tada:": 1}, data.FrequencyMap)
	require.Error(t, lateErr)
}

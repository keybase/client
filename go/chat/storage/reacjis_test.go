package storage

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

// testKey is the secretbox key edge for stores in tests with no server-signed-up
// user. onFetch, if set, runs once at the next key fetch: that is where a real
// store waits on the device key while a logout or DB nuke can run.
type testKey struct {
	key     [32]byte
	err     error
	onFetch func()
}

func (k *testKey) fn(context.Context) ([32]byte, error) {
	if f := k.onFetch; f != nil {
		k.onFetch = nil
		f()
	}
	return k.key, k.err
}

func (k *testKey) userFn(ctx context.Context, _ gregor1.UID) ([32]byte, error) {
	return k.fn(ctx)
}

func setupReacjiTest(t *testing.T, name string) (kbtest.ChatTestContext, *testKey, gregor1.UID) {
	tc := setupCommonTest(t, name)
	tc.ChatG.EmojiSource = types.DummyEmojiSource{}
	reacjiMemCache.clearMemCaches()
	t.Cleanup(reacjiMemCache.clearMemCaches)
	return tc, &testKey{key: [32]byte{1}}, gregor1.UID(libkb.UsernameToUID("testuser").ToBytes())
}

func newTestReacjiStore(tc kbtest.ChatTestContext, k *testKey) *ReacjiStore {
	s := NewReacjiStore(tc.Context())
	s.keyFn = k.userFn
	return s
}

// Callers make a fresh ReacjiStore per call while the data lives in the
// package-level reacjiMemCache, so stores used from different goroutines must
// not share (or hand out) the cached maps.
func TestReacjiStoreConcurrentStores(t *testing.T) {
	tc, k, uid := setupReacjiTest(t, "reacjiConcurrent")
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
	tc, k, uid := setupReacjiTest(t, "reacjiOrder")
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
	tc, k, uid := setupReacjiTest(t, "reacjiNukeDuringPut")
	defer tc.Cleanup()
	ctx := context.TODO()
	store := newTestReacjiStore(tc, k)

	require.NoError(t, store.PutReacji(ctx, uid, ":tada:"))
	k.onFetch = func() {
		_, err := tc.G.LocalChatDb.Nuke()
		require.NoError(t, err)
		require.NoError(t, reacjiMemCache.OnDbNuke(libkb.NewMetaContextForTest(tc.TestContext)))
	}
	require.NoError(t, store.PutReacji(ctx, uid, ":tada:"))

	_, found, err := tc.G.LocalChatDb.GetRaw(store.dbKey(uid))
	require.NoError(t, err)
	require.False(t, found, "the nuked entry was written back to disk")
	require.Empty(t, store.GetInternalStore(ctx, uid).FrequencyMap)
}

// An entry that cannot be read right now (here: the key is unavailable) must
// not be replaced by a near-empty map, nor cached as empty.
func TestReacjiStoreReadErrorKeepsHistory(t *testing.T) {
	tc, k, uid := setupReacjiTest(t, "reacjiReadError")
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
	} {
		t.Run(tt.name, func(t *testing.T) {
			tc, k, uid := setupReacjiTest(t, "reacjiUnusable")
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
	tc, k, uid := setupReacjiTest(t, "reacjiFailedHarvest")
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

// testDevices switches the active device between users without a server
// signup. Each user keeps one device encryption key, so data a user wrote
// stays readable when the test switches back to them.
type testDevices struct {
	t    *testing.T
	tc   kbtest.ChatTestContext
	keys map[string]libkb.NaclDHKeyPair
}

func (d *testDevices) switchTo(username string) gregor1.UID {
	if d.keys == nil {
		d.keys = make(map[string]libkb.NaclDHKeyPair)
	}
	key, ok := d.keys[username]
	if !ok {
		var err error
		key, err = libkb.GenerateNaclDHKeyPair()
		require.NoError(d.t, err)
		d.keys[username] = key
	}
	require.NoError(d.t, d.tc.G.ActiveDevice.Clear())
	kuid := libkb.UsernameToUID(username)
	deviceID, err := libkb.NewDeviceID()
	require.NoError(d.t, err)
	require.NoError(d.t, d.tc.G.ActiveDevice.Set(libkb.NewMetaContextForTest(d.tc.TestContext),
		keybase1.UserVersion{Uid: kuid, EldestSeqno: 1}, deviceID, nil, key, username+"-mac", 0,
		libkb.KeychainModeNone))
	return gregor1.UID(kuid.ToBytes())
}

// A call still running for the previous user must not read or write that
// user's entry with the new user's key.
func TestReacjiStoreLeftoverCallAfterSwitch(t *testing.T) {
	tc, _, _ := setupReacjiTest(t, "reacjiLeftoverCall")
	defer tc.Cleanup()
	ctx := context.TODO()
	devices := &testDevices{t: t, tc: tc}
	store := NewReacjiStore(tc.Context())

	alice := devices.switchTo("testuser")
	require.NoError(t, store.PutReacji(ctx, alice, ":tada:"))

	// the memory cache still holds alice's data, as it does for a call that
	// read it just before the switch
	devices.switchTo("testuser2")
	require.Error(t, store.PutReacji(ctx, alice, ":tada:"))
	reacjiMemCache.clearMemCaches()
	require.Error(t, store.PutReacji(ctx, alice, ":tada:"))

	// logged out
	require.NoError(t, tc.G.ActiveDevice.Clear())
	require.ErrorAs(t, store.PutReacji(ctx, alice, ":tada:"), &libkb.LoginRequiredError{})

	devices.switchTo("testuser")
	reacjiMemCache.clearMemCaches()
	require.Equal(t, map[string]int{":tada:": 1}, store.GetInternalStore(ctx, alice).FrequencyMap)
}

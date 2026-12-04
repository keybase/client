package chat

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"testing"
	"time"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/chat/storage"
	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/externalstest"
	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

func stockAliasEmoji(alias, stock string) chat1.Emoji {
	return chat1.Emoji{
		Alias:        alias,
		RemoteSource: chat1.NewEmojiRemoteSourceWithStockalias(chat1.EmojiStockAlias{Text: stock}),
	}
}

// putAliasLookupNow saves lookup as a fetch that started now would.
func (s *DevConvEmojiSource) putAliasLookupNow(ctx context.Context, uid gregor1.UID,
	lookup map[string]chat1.Emoji, opts chat1.EmojiFetchOpts,
) error {
	return s.putAliasLookup(ctx, uid, lookup, opts, s.startAliasFetch())
}

func harvestsAlias(t *testing.T, s *DevConvEmojiSource, uid gregor1.UID, alias string) bool {
	res, err := s.Harvest(context.TODO(), ":"+alias+":", uid, chat1.ConversationID{}, types.EmojiHarvestModeFast)
	require.NoError(t, err)
	return len(res) > 0
}

// Each user resolves emoji through their own alias lookup, saved with their
// own key, whatever a fetch still running for another user does.
func TestEmojiSourceAliasLookupIsPerUser(t *testing.T) {
	tc := externalstest.SetupTest(t, "emojiAliasPerUser", 1)
	defer tc.Cleanup()
	g := globals.NewContext(tc.G, &globals.ChatContext{})
	ctx := context.TODO()
	var devices kbtest.TestDevices
	full := chat1.EmojiFetchOpts{}

	alice := devices.SwitchTo(tc, "testuser")
	s := NewDevConvEmojiSource(g, nil)
	require.NoError(t, s.putAliasLookupNow(ctx, alice, map[string]chat1.Emoji{
		"party": stockAliasEmoji("party", ":tada:"),
		"cake":  stockAliasEmoji("cake", ":cake:"),
	}, full))

	// a team-only fetch holds only that team's emoji
	s = NewDevConvEmojiSource(g, nil)
	require.NoError(t, s.putAliasLookupNow(ctx, alice, map[string]chat1.Emoji{
		"party": stockAliasEmoji("party", ":tada:"),
	}, chat1.EmojiFetchOpts{OnlyInTeam: true}))
	require.True(t, harvestsAlias(t, s, alice, "cake"), "a team-only fetch replaced the whole lookup")

	bob := devices.SwitchTo(tc, "testuser2")
	require.False(t, harvestsAlias(t, s, bob, "party"), "the next user resolved the previous user's emoji")
	require.NoError(t, s.putAliasLookupNow(ctx, bob, map[string]chat1.Emoji{
		"wave": stockAliasEmoji("wave", ":wave:"),
	}, full))

	// a full fetch that finishes for alice after the switch
	_ = s.putAliasLookupNow(ctx, alice, map[string]chat1.Emoji{"stale": stockAliasEmoji("stale", ":x:")}, full)
	require.True(t, bob.Eq(s.aliasLookupUID), "a fetch for the previous user replaced the next user's lookup")
	require.True(t, harvestsAlias(t, s, bob, "wave"))

	devices.SwitchTo(tc, "testuser")
	s = NewDevConvEmojiSource(g, nil)
	require.True(t, harvestsAlias(t, s, alice, "cake"), "the previous user's lookup was lost")
	require.False(t, harvestsAlias(t, s, alice, "stale"))
}

// Harvesting resolves every custom reacji on each call, so the lookup read
// from disk is kept in memory, and so is a lookup the current user failed to
// save; a logout or DB nuke drops it.
func TestEmojiSourceAliasLookupStaysInMemory(t *testing.T) {
	tc := externalstest.SetupTest(t, "emojiAliasInMemory", 1)
	defer tc.Cleanup()
	g := globals.NewContext(tc.G, &globals.ChatContext{})
	ctx := context.TODO()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")
	party := map[string]chat1.Emoji{"party": stockAliasEmoji("party", ":tada:")}

	require.NoError(t, NewDevConvEmojiSource(g, nil).putAliasLookupNow(ctx, alice, party, chat1.EmojiFetchOpts{}))
	s := NewDevConvEmojiSource(g, nil)
	require.True(t, harvestsAlias(t, s, alice, "party"))
	require.NoError(t, tc.G.LocalChatDb.Delete(s.dbKey(alice)))
	require.True(t, harvestsAlias(t, s, alice, "party"), "the lookup read from disk was not kept")

	require.NoError(t, s.OnLogout(libkb.NewMetaContextForTest(tc)))
	require.False(t, harvestsAlias(t, s, alice, "party"), "the lookup outlived the logout")

	s = NewDevConvEmojiSource(g, nil)
	s.encryptedDB = func(gregor1.UID) *encrypteddb.EncryptedDB {
		return testEncryptedDB(g, func(context.Context) ([32]byte, error) {
			return [32]byte{}, errors.New("disk unavailable")
		})
	}
	require.Error(t, s.putAliasLookupNow(ctx, alice, party, chat1.EmojiFetchOpts{}))
	require.True(t, harvestsAlias(t, s, alice, "party"), "a lookup that failed to save was dropped")
	require.NoError(t, s.OnDbNuke(libkb.NewMetaContextForTest(tc)))
	s.aliasLookupLock.Lock()
	require.Nil(t, s.aliasLookup, "the lookup outlived the DB nuke")
	s.aliasLookupLock.Unlock()
}

// The logout and DB nuke hooks must not wait on a lookup read that is waiting
// on its key, and what that read returns must not be kept after them.
func TestEmojiSourceAliasLookupClearDoesNotWaitOnDisk(t *testing.T) {
	tc := externalstest.SetupTest(t, "emojiAliasClearNoWait", 1)
	defer tc.Cleanup()
	g := globals.NewContext(tc.G, &globals.ChatContext{})
	ctx := context.TODO()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")
	party := map[string]chat1.Emoji{"party": stockAliasEmoji("party", ":tada:")}
	require.NoError(t, NewDevConvEmojiSource(g, nil).putAliasLookupNow(ctx, alice, party, chat1.EmojiFetchOpts{}))

	s := NewDevConvEmojiSource(g, nil)
	fetching := make(chan struct{})
	release := make(chan struct{})
	s.encryptedDB = func(gregor1.UID) *encrypteddb.EncryptedDB {
		return testEncryptedDB(g, func(ctx context.Context) ([32]byte, error) {
			close(fetching)
			<-release
			return storage.GetSecretBoxKeyWithUID(ctx, tc.G, alice)
		})
	}
	read := make(chan bool)
	go func() {
		res, err := s.Harvest(ctx, ":party:", alice, chat1.ConversationID{}, types.EmojiHarvestModeFast)
		read <- err == nil && len(res) > 0
	}()
	<-fetching

	cleared := make(chan struct{})
	go func() {
		_ = s.OnLogout(libkb.NewMetaContextForTest(tc))
		close(cleared)
	}()
	select {
	case <-cleared:
	case <-time.After(time.Second):
		close(release)
		<-read
		require.FailNow(t, "the logout hook waited on the lookup read")
	}
	close(release)
	require.True(t, <-read)
	s.aliasLookupLock.Lock()
	defer s.aliasLookupLock.Unlock()
	require.Nil(t, s.aliasLookup, "a lookup read before the logout was kept after it")
}

// readHookInboxSource runs onRead at each Read, and returns an empty inbox.
type readHookInboxSource struct {
	types.InboxSource
	onRead func()
}

func (s readHookInboxSource) Read(context.Context, gregor1.UID, types.ConversationLocalizerTyp,
	types.InboxSourceDataSourceTyp, *int, *chat1.GetInboxLocalQuery,
) (types.Inbox, chan types.AsyncInboxResult, error) {
	s.onRead()
	return types.Inbox{}, nil, nil
}

// A full emoji fetch that a logout or DB nuke overtakes must not keep or save
// what it read before the clear.
func TestEmojiSourceAliasLookupFetchOvertakenByClear(t *testing.T) {
	tc := externalstest.SetupTest(t, "emojiAliasFetchOvertaken", 1)
	defer tc.Cleanup()
	ctx := context.TODO()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")
	mctx := libkb.NewMetaContextForTest(tc)

	for name, clear := range map[string]func(*DevConvEmojiSource) error{
		"logout":  func(s *DevConvEmojiSource) error { return s.OnLogout(mctx) },
		"DB nuke": func(s *DevConvEmojiSource) error { return s.OnDbNuke(mctx) },
	} {
		g := globals.NewContext(tc.G, &globals.ChatContext{})
		s := NewDevConvEmojiSource(g, nil)
		g.InboxSource = readHookInboxSource{onRead: func() { require.NoError(t, clear(s)) }}
		_, err := s.Get(ctx, alice, nil, chat1.EmojiFetchOpts{})
		require.NoError(t, err)
		s.aliasLookupLock.Lock()
		require.Nil(t, s.aliasLookup, "a fetch overtaken by a %s kept its lookup", name)
		s.aliasLookupLock.Unlock()
		_, found, err := tc.G.LocalChatDb.GetRaw(s.dbKey(alice))
		require.NoError(t, err)
		require.False(t, found, "a fetch overtaken by a %s saved its lookup", name)
	}
}

// harvestBytes returns the bytes allocated per fast harvest of one alias, with
// lookup saved as uid's alias lookup.
func harvestBytes(t *testing.T, g *globals.Context, uid gregor1.UID, lookup map[string]chat1.Emoji) uint64 {
	ctx := context.TODO()
	s := NewDevConvEmojiSource(g, nil)
	require.NoError(t, s.putAliasLookupNow(ctx, uid, lookup, chat1.EmojiFetchOpts{}))
	require.True(t, harvestsAlias(t, s, uid, "party"))
	const calls = 50
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for range calls {
		if _, err := s.Harvest(ctx, ":party:", uid, chat1.ConversationID{}, types.EmojiHarvestModeFast); err != nil {
			require.NoError(t, err)
		}
	}
	runtime.ReadMemStats(&after)
	return (after.TotalAlloc - before.TotalAlloc) / calls
}

// Showing the reacji picker harvests each custom reacji in the user's history
// on every call, so one harvest must not cost more with a larger alias lookup.
func TestEmojiSourceHarvestCostIsIndependentOfLookupSize(t *testing.T) {
	tc := externalstest.SetupTest(t, "emojiHarvestCost", 1)
	defer tc.Cleanup()
	g := globals.NewContext(tc.G, &globals.ChatContext{})
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")

	small := map[string]chat1.Emoji{"party": stockAliasEmoji("party", ":tada:")}
	large := maps.Clone(small)
	for i := range 20000 {
		alias := fmt.Sprintf("emoji%d", i)
		large[alias] = stockAliasEmoji(alias, ":tada:")
	}
	smallBytes := harvestBytes(t, g, alice, small)
	largeBytes := harvestBytes(t, g, alice, large)
	require.Less(t, largeBytes, 2*smallBytes+64*1024,
		"a harvest allocated %d bytes with a large lookup, %d with a small one", largeBytes, smallBytes)
}

// A full fetch that started before the one whose lookup was last saved
// finishes later: it must not replace the newer lookup, in memory or on disk.
func TestEmojiSourceAliasLookupOlderFetchDoesNotOverwrite(t *testing.T) {
	tc := externalstest.SetupTest(t, "emojiAliasOlderFetch", 1)
	defer tc.Cleanup()
	g := globals.NewContext(tc.G, &globals.ChatContext{})
	ctx := context.TODO()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")
	full := chat1.EmojiFetchOpts{}

	s := NewDevConvEmojiSource(g, nil)
	older := s.startAliasFetch()
	newer := s.startAliasFetch()
	require.NoError(t, s.putAliasLookup(ctx, alice, map[string]chat1.Emoji{
		"new": stockAliasEmoji("new", ":tada:"),
	}, full, newer))
	require.NoError(t, s.putAliasLookup(ctx, alice, map[string]chat1.Emoji{
		"old": stockAliasEmoji("old", ":x:"),
	}, full, older))
	require.True(t, harvestsAlias(t, s, alice, "new"), "an older fetch replaced the lookup in memory")

	s = NewDevConvEmojiSource(g, nil)
	require.True(t, harvestsAlias(t, s, alice, "new"), "an older fetch replaced the saved lookup")
}

// A fetch that finishes for a user who is no longer active keeps nothing, so
// it must not stop the active user's older fetches from being turned away.
func TestEmojiSourceAliasLookupStaleUserFetchKeepsOrder(t *testing.T) {
	tc := externalstest.SetupTest(t, "emojiAliasStaleUserFetch", 1)
	defer tc.Cleanup()
	g := globals.NewContext(tc.G, &globals.ChatContext{})
	ctx := context.TODO()
	var devices kbtest.TestDevices
	alice := devices.SwitchTo(tc, "testuser")
	bob := gregor1.UID(libkb.UsernameToUID("testuser2").ToBytes())
	full := chat1.EmojiFetchOpts{}

	s := NewDevConvEmojiSource(g, nil)
	older := s.startAliasFetch()
	newer := s.startAliasFetch()
	stale := s.startAliasFetch()
	require.NoError(t, s.putAliasLookup(ctx, alice, map[string]chat1.Emoji{
		"new": stockAliasEmoji("new", ":tada:"),
	}, full, newer))
	_ = s.putAliasLookup(ctx, bob, map[string]chat1.Emoji{"bob": stockAliasEmoji("bob", ":x:")}, full, stale)
	require.NoError(t, s.putAliasLookup(ctx, alice, map[string]chat1.Emoji{
		"old": stockAliasEmoji("old", ":x:"),
	}, full, older))
	require.True(t, harvestsAlias(t, s, alice, "new"), "an older fetch replaced the lookup in memory")
}

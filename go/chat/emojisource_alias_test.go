package chat

import (
	"context"
	"errors"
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
	require.NoError(t, s.putAliasLookup(ctx, alice, map[string]chat1.Emoji{
		"party": stockAliasEmoji("party", ":tada:"),
		"cake":  stockAliasEmoji("cake", ":cake:"),
	}, full))

	// a team-only fetch holds only that team's emoji
	s = NewDevConvEmojiSource(g, nil)
	require.NoError(t, s.putAliasLookup(ctx, alice, map[string]chat1.Emoji{
		"party": stockAliasEmoji("party", ":tada:"),
	}, chat1.EmojiFetchOpts{OnlyInTeam: true}))
	require.True(t, harvestsAlias(t, s, alice, "cake"), "a team-only fetch replaced the whole lookup")

	bob := devices.SwitchTo(tc, "testuser2")
	require.False(t, harvestsAlias(t, s, bob, "party"), "the next user resolved the previous user's emoji")
	require.NoError(t, s.putAliasLookup(ctx, bob, map[string]chat1.Emoji{
		"wave": stockAliasEmoji("wave", ":wave:"),
	}, full))

	// a full fetch that finishes for alice after the switch
	_ = s.putAliasLookup(ctx, alice, map[string]chat1.Emoji{"stale": stockAliasEmoji("stale", ":x:")}, full)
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

	require.NoError(t, NewDevConvEmojiSource(g, nil).putAliasLookup(ctx, alice, party, chat1.EmojiFetchOpts{}))
	s := NewDevConvEmojiSource(g, nil)
	require.True(t, harvestsAlias(t, s, alice, "party"))
	require.NoError(t, tc.G.LocalChatDb.Delete(s.dbKey(alice)))
	require.True(t, harvestsAlias(t, s, alice, "party"), "the lookup read from disk was not kept")

	require.NoError(t, s.OnLogout(libkb.NewMetaContextForTest(tc)))
	require.False(t, harvestsAlias(t, s, alice, "party"), "the lookup outlived the logout")

	s = NewDevConvEmojiSource(g, nil)
	s.encryptedDB = func(gregor1.UID) *encrypteddb.EncryptedDB {
		return encrypteddb.New(tc.G, func(g *libkb.GlobalContext) *libkb.JSONLocalDb { return g.LocalChatDb },
			func(context.Context) ([32]byte, error) { return [32]byte{}, errors.New("disk unavailable") })
	}
	require.Error(t, s.putAliasLookup(ctx, alice, party, chat1.EmojiFetchOpts{}))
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
	require.NoError(t, NewDevConvEmojiSource(g, nil).putAliasLookup(ctx, alice, party, chat1.EmojiFetchOpts{}))

	s := NewDevConvEmojiSource(g, nil)
	fetching := make(chan struct{})
	release := make(chan struct{})
	s.encryptedDB = func(gregor1.UID) *encrypteddb.EncryptedDB {
		return encrypteddb.New(tc.G, func(g *libkb.GlobalContext) *libkb.JSONLocalDb { return g.LocalChatDb },
			func(ctx context.Context) ([32]byte, error) {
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

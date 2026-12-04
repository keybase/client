package chat

import (
	"context"
	"testing"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/externalstest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

// After an account switch the next user must not resolve emoji through the
// previous user's in-memory alias lookup.
func TestEmojiSourceAliasLookupIsPerUser(t *testing.T) {
	tc := externalstest.SetupTest(t, "emojiAliasPerUser", 1)
	defer tc.Cleanup()
	s := NewDevConvEmojiSource(globals.NewContext(tc.G, &globals.ChatContext{}), nil)
	ctx := context.TODO()
	alice := gregor1.UID(libkb.UsernameToUID("testuser").ToBytes())
	bob := gregor1.UID(libkb.UsernameToUID("testuser2").ToBytes())

	party := chat1.Emoji{
		Alias:        "party",
		RemoteSource: chat1.NewEmojiRemoteSourceWithStockalias(chat1.EmojiStockAlias{Text: ":tada:"}),
	}
	// a team-only fetch keeps the lookup in memory without saving it
	require.NoError(t, s.putAliasLookup(ctx, alice, map[string]chat1.Emoji{"party": party},
		chat1.EmojiFetchOpts{OnlyInTeam: true}))

	res, err := s.Harvest(ctx, ":party:", alice, chat1.ConversationID{}, types.EmojiHarvestModeFast)
	require.NoError(t, err)
	require.Len(t, res, 1)

	res, err = s.Harvest(ctx, ":party:", bob, chat1.ConversationID{}, types.EmojiHarvestModeFast)
	require.NoError(t, err)
	require.Empty(t, res)
}

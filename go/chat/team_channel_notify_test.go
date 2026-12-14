package chat

import (
	"testing"
	"time"

	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

type teamChangedListener struct {
	libkb.NoopNotifyListener
	ch chan keybase1.TeamChangedArg
}

func (l *teamChangedListener) TeamChanged(teamID keybase1.TeamID, kinds keybase1.TeamChangedKinds,
	_ keybase1.UserTeamVersion,
) {
	select {
	case l.ch <- keybase1.TeamChangedArg{TeamID: teamID, Kinds: kinds}:
	default:
	}
}

func (l *teamChangedListener) drain() {
	for {
		select {
		case <-l.ch:
		default:
			return
		}
	}
}

// requireChannelsChanged waits for the channels-only teamChanged that a channel
// change sends; other team changes (server team.change notices) are skipped.
func (l *teamChangedListener) requireChannelsChanged(t *testing.T, teamID keybase1.TeamID, what string) {
	timeout := time.After(20 * time.Second)
	for {
		select {
		case arg := <-l.ch:
			if arg.TeamID.Eq(teamID) && arg.Kinds == (keybase1.TeamChangedKinds{Channels: true}) {
				return
			}
		case <-timeout:
			require.Fail(t, "no teamChanged after "+what)
		}
	}
}

func TestChatSrvTeamChannelChangesNotifyTeam(t *testing.T) {
	useRemoteMock = false
	defer func() { useRemoteMock = true }()
	ctc := makeChatTestContext(t, "TestChatSrvTeamChannelChangesNotifyTeam", 1)
	defer ctc.cleanup()
	users := ctc.users()
	tc := ctc.as(t, users[0])
	ctx := tc.startCtx

	listener := &teamChangedListener{ch: make(chan keybase1.TeamChangedArg, 100)}
	tc.h.G().NotifyRouter.AddListener(listener)

	general := mustCreateConversationForTest(t, ctc, users[0], chat1.TopicType_CHAT,
		chat1.ConversationMembersType_TEAM)
	teamID, err := keybase1.TeamIDFromString(general.Triple.Tlfid.String())
	require.NoError(t, err)

	listener.drain()
	topicName := "notifyme"
	channel, err := tc.chatLocalHandler().NewConversationLocal(ctx, chat1.NewConversationLocalArg{
		TlfName:       general.TlfName,
		TopicName:     &topicName,
		TopicType:     chat1.TopicType_CHAT,
		TlfVisibility: keybase1.TLFVisibility_PRIVATE,
		MembersType:   chat1.ConversationMembersType_TEAM,
	})
	require.NoError(t, err)
	listener.requireChannelsChanged(t, teamID, "create")
	channelID := channel.Conv.GetConvID()

	listener.drain()
	_, err = tc.chatLocalHandler().PostMetadata(ctx, chat1.PostMetadataArg{
		ConversationID:   channelID,
		TlfName:          general.TlfName,
		ChannelName:      "notifyme2",
		IdentifyBehavior: keybase1.TLFIdentifyBehavior_CHAT_CLI,
	})
	require.NoError(t, err)
	listener.requireChannelsChanged(t, teamID, "rename")

	listener.drain()
	_, err = tc.chatLocalHandler().PostHeadline(ctx, chat1.PostHeadlineArg{
		ConversationID:   channelID,
		TlfName:          general.TlfName,
		Headline:         "about",
		IdentifyBehavior: keybase1.TLFIdentifyBehavior_CHAT_CLI,
	})
	require.NoError(t, err)
	listener.requireChannelsChanged(t, teamID, "headline")

	listener.drain()
	_, err = tc.chatLocalHandler().DeleteConversationLocal(ctx, chat1.DeleteConversationLocalArg{
		ConvID:    channelID,
		Confirmed: true,
	})
	require.NoError(t, err)
	listener.requireChannelsChanged(t, teamID, "delete")
}

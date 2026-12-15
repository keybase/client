package client

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

type searchTestTerminal struct {
	libkb.TerminalUI
	out bytes.Buffer
}

func (t *searchTestTerminal) Output(s string) error {
	_, err := t.out.WriteString(s)
	return err
}
func (t *searchTestTerminal) OutputWriter() io.Writer          { return &t.out }
func (t *searchTestTerminal) UnescapedOutputWriter() io.Writer { return &t.out }
func (t *searchTestTerminal) ErrorWriter() io.Writer           { return &t.out }
func (t *searchTestTerminal) TerminalSize() (int, int)         { return 80, 24 }

// A conversation-scoped `keybase chat search --conv` gets its hits only as ChatSearchHit.
func TestChatCLIUISearchInboxPrintsConvScopedHits(t *testing.T) {
	tc := libkb.SetupTest(t, "chat_cli_search", 0)
	defer tc.Cleanup()
	term := &searchTestTerminal{}
	ui := &ChatCLIUI{Contextified: libkb.NewContextified(tc.G), terminal: term}
	hit := chat1.ChatSearchHit{
		HitMessage: chat1.NewUIMessageWithValid(chat1.UIMessageValid{
			MessageID:      1,
			Ctime:          gregor1.ToTime(tc.G.Clock().Now()),
			SenderUsername: "testuser",
			MessageBody:    chat1.NewMessageBodyWithText(chat1.MessageText{Body: "hello there"}),
		}),
		Matches: []chat1.ChatSearchMatch{{StartIndex: 0, EndIndex: 5, Match: "hello"}},
	}
	require.NoError(t, ui.ChatSearchHit(context.TODO(), chat1.ChatSearchHitArg{SearchHit: hit}))
	require.Contains(t, term.out.String(), "there")
}

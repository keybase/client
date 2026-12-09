package globals

import (
	"context"
	"testing"

	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

func TestChatSessionGate(t *testing.T) {
	c := &ChatContext{}
	g := &Context{ChatContext: c}
	require.True(t, c.ChatSessionReady())
	require.NoError(t, c.AssertChatSessionReady())

	c.BeginChatLogout()
	require.False(t, c.ChatSessionReady())
	err := c.AssertChatSessionReady()
	require.Error(t, err)
	_, ok := err.(libkb.LoginRequiredError)
	require.True(t, ok)
	_, err = BindChatSession(context.Background(), g)
	require.Error(t, err)

	ctx := CtxStampChatSession(context.Background(), g)
	require.True(t, ChatSessionStale(ctx, g))

	c.MarkChatReady()
	require.True(t, c.ChatSessionReady())
	ctx2, err := BindChatSession(context.Background(), g)
	require.NoError(t, err)
	require.False(t, ChatSessionStale(ctx2, g))
	require.True(t, ChatSessionStale(ctx, g), "old epoch must be stale after login")
}

func TestChatSessionContextCancelledOnLogout(t *testing.T) {
	c := &ChatContext{}
	ctx := c.SessionContext()
	require.NoError(t, ctx.Err())

	c.BeginChatLogout()
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.ErrorIs(t, c.SessionContext().Err(), context.Canceled)

	c.PrepareChatSession(gregor1.UID{1})
	next := c.SessionContext()
	require.NoError(t, next.Err())
	// The logged-out context stays cancelled after the next session is prepared.
	require.ErrorIs(t, ctx.Err(), context.Canceled)

	c.MarkChatReady()
	require.NoError(t, c.SessionContext().Err())
}

// Preparing again for the same user keeps the live session, as chat starts
// twice at startup; preparing for another user ends it.
func TestPrepareChatSessionKeepsSameUser(t *testing.T) {
	c := &ChatContext{}
	c.PrepareChatSession(gregor1.UID{1})
	ctx := c.SessionContext()

	c.PrepareChatSession(gregor1.UID{1})
	require.NoError(t, ctx.Err())
	require.Equal(t, ctx, c.SessionContext())

	c.PrepareChatSession(gregor1.UID{2})
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.NoError(t, c.SessionContext().Err())
}

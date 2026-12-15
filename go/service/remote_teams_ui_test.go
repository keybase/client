package service

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/keybase/go-framed-msgpack-rpc/rpc"
	"github.com/stretchr/testify/require"
)

type blockingTeamsUI struct {
	keybase1.TeamsUiInterface
	got     chan keybase1.TeamTreeMembershipsPartialArg
	release chan struct{}
}

func (u *blockingTeamsUI) TeamTreeMembershipsPartial(_ context.Context, arg keybase1.TeamTreeMembershipsPartialArg) error {
	u.got <- arg
	<-u.release
	return nil
}

// The tree load sends each result from its only reader of the results, so a send must not wait for
// the UI to answer.
func TestTeamTreeMembershipsPartialDoesNotWaitForTheUI(t *testing.T) {
	tc := libkb.SetupTest(t, "RemoteTeamsUI", 0)
	defer tc.Cleanup()
	g := tc.G

	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	newXP := func(c net.Conn) rpc.Transporter {
		return rpc.NewTransport(c, libkb.NewRPCLogFactory(g), g.LocalNetworkInstrumenterStorage,
			libkb.MakeWrapError(g), rpc.DefaultMaxFrameLength)
	}
	ui := &blockingTeamsUI{got: make(chan keybase1.TeamTreeMembershipsPartialArg, 1), release: make(chan struct{})}
	defer close(ui.release)
	srv := rpc.NewServer(newXP(server), libkb.MakeWrapError(g))
	require.NoError(t, srv.Register(keybase1.TeamsUiProtocol(ui)))
	srv.Run()

	remote := NewRemoteTeamsUI(7, rpc.NewClient(newXP(client), libkb.NewContextifiedErrorUnwrapper(g), nil))
	sent := make(chan error, 1)
	go func() {
		sent <- remote.TeamTreeMembershipsPartial(context.Background(), keybase1.TeamTreeMembershipsPartialArg{
			Membership: keybase1.TeamTreeMembership{TeamName: "t"},
		})
	}()
	select {
	case arg := <-ui.got:
		require.Equal(t, 7, arg.SessionID)
		require.Equal(t, "t", arg.Membership.TeamName)
	case <-time.After(5 * time.Second):
		t.Fatal("the UI never got the result")
	}
	select {
	case err := <-sent:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the send waited for the UI to answer")
	}
}

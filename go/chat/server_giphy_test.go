package chat

import (
	"context"
	"testing"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/externalstest"
	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/stretchr/testify/require"
)

// Tracking a giphy pick is a side note to sending it: a failure to save it
// must not fail the RPC.
func TestTrackGiphySelectIgnoresStoreErrors(t *testing.T) {
	tc := externalstest.SetupTest(t, "trackGiphySelect", 1)
	defer tc.Cleanup()
	g := globals.NewContext(tc.G, &globals.ChatContext{})
	g.CtxFactory = NewCtxFactory(g)
	h := NewServer(g, nil, nil)

	// the configured user is not the active device's, so the store cannot get
	// the configured user's key
	var devices kbtest.TestDevices
	devices.SwitchTo(tc, "testuser2")
	deviceID, err := libkb.NewDeviceID()
	require.NoError(t, err)
	require.NoError(t, tc.G.Env.GetConfigWriter().SetUserConfig(
		libkb.NewUserConfig(libkb.UsernameToUID("testuser"), "testuser", nil, deviceID), true))

	_, err = h.TrackGiphySelect(context.TODO(), chat1.TrackGiphySelectArg{
		Result: chat1.GiphySearchResult{TargetUrl: "url1"},
	})
	require.NoError(t, err)
}

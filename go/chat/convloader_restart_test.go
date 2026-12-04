package chat

import (
	"context"
	"testing"
	"time"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/externalstest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/stretchr/testify/require"
)

// Start while already started (a login hook run twice, or a login racing a
// logout) must not leave the previous run's goroutines reading the queue and
// load channel the new run uses.
func TestConvLoaderRestartWhileRunning(t *testing.T) {
	tc := externalstest.SetupTest(t, "convLoaderRestart", 1)
	defer tc.Cleanup()
	tc.G.ConnectionManager = libkb.NewConnectionManager()
	loader := NewBackgroundConvLoader(globals.NewContext(tc.G, &globals.ChatContext{}))
	ctx := context.TODO()
	alice := gregor1.UID(libkb.UsernameToUID("testuser").ToBytes())
	bob := gregor1.UID(libkb.UsernameToUID("testuser2").ToBytes())

	for i := range 20 {
		if i%2 == 0 {
			loader.Start(ctx, alice)
		} else {
			loader.Start(ctx, bob)
		}
	}
	select {
	case <-loader.Stop(ctx):
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Stop timed out")
	}
}

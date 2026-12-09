package chat

import (
	"context"
	"testing"
	"time"

	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

// blockingLoad is a job that skips the thread pull; its post load hook reports
// its context on started and then blocks until release is closed.
func blockingLoad(convID byte, started chan context.Context, release chan struct{}) *clTask {
	return &clTask{job: types.ConvLoaderJob{
		ConvID:     chat1.ConversationID{convID},
		Pagination: &chat1.Pagination{Num: 0},
		PostLoadHook: func(ctx context.Context, _ chat1.ThreadView, _ types.ConvLoaderJob) {
			started <- ctx
			<-release
		},
	}}
}

func setupConvLoaderNoSignupTest(t *testing.T, name string) (*kbtest.ChatTestContext, *BackgroundConvLoader) {
	ctc, _ := setupChatTest(t, name)
	ctc.G.ConnectionManager = libkb.NewConnectionManager()
	return ctc, NewBackgroundConvLoader(ctc.Context())
}

func (b *BackgroundConvLoader) isRunning() bool {
	b.Lock()
	defer b.Unlock()
	return b.started
}

func receiveCtx(t *testing.T, ch chan context.Context) context.Context {
	select {
	case ctx := <-ch:
		return ctx
	case <-time.After(5 * time.Second):
		require.FailNow(t, "load did not start")
		return nil
	}
}

// A Start while already started ends the previous run: its in-flight load is
// canceled and its load loop takes none of the new run's jobs.
func TestConvLoaderRestartEndsPreviousRun(t *testing.T) {
	ctc, loader := setupConvLoaderNoSignupTest(t, "convloaderrestart")
	defer ctc.Cleanup()
	ctx := context.TODO()
	loader.loadWait = 0
	uidA := gregor1.UID{1}
	uidB := gregor1.UID{2}

	// Before each run had its own load channel, the previous run's load loop
	// picked between its closed stop channel and a waiting job at random, so
	// repeat to catch it taking a job.
	for range 10 {
		startedA := make(chan context.Context, 1)
		releaseA := make(chan struct{})
		loader.Start(ctx, uidA)
		loader.Lock()
		loader.loadCh <- blockingLoad(1, startedA, releaseA)
		loader.Unlock()
		ctxA := receiveCtx(t, startedA)

		loader.Start(ctx, uidB)
		require.Error(t, ctxA.Err(), "the previous run's load must be canceled")

		startedB := make(chan context.Context, 2)
		releaseB := make(chan struct{})
		loader.Lock()
		loadCh := loader.loadCh
		loader.Unlock()
		loadCh <- blockingLoad(2, startedB, releaseB)
		receiveCtx(t, startedB)
		loadCh <- blockingLoad(3, startedB, releaseB)
		close(releaseA)
		// The new run's loader runs one load at a time, so the second job can
		// only start now if the previous run's loop took it.
		select {
		case <-startedB:
			require.FailNow(t, "the previous run's load loop ran a job of the new run")
		case <-time.After(100 * time.Millisecond):
		}
		close(releaseB)
		<-loader.Stop(ctx)
	}
}

// A Start for the same user, as at startup, leaves the running loader alone:
// its in-flight load and its queue are kept.
func TestConvLoaderSameUserStartIsNoop(t *testing.T) {
	ctc, loader := setupConvLoaderNoSignupTest(t, "convloadersameuser")
	defer ctc.Cleanup()
	ctx := context.TODO()
	loader.loadWait = 0
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	loader.Start(ctx, gregor1.UID{1})
	loader.Lock()
	loader.loadCh <- blockingLoad(1, started, release)
	queue := loader.queue
	loader.Unlock()
	loadCtx := receiveCtx(t, started)

	loader.Start(ctx, gregor1.UID{1})
	require.NoError(t, loadCtx.Err())
	loader.Lock()
	require.Same(t, queue, loader.queue)
	loader.Unlock()
	close(release)
	<-loader.Stop(ctx)
}

// Logout cancels an in-flight load before the loader is stopped.
func TestConvLoaderLogoutCancelsLoad(t *testing.T) {
	ctc, loader := setupConvLoaderNoSignupTest(t, "convloaderlogout")
	defer ctc.Cleanup()
	ctx := context.TODO()
	loader.loadWait = 0
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	loader.Start(ctx, gregor1.UID{1})
	loader.Lock()
	loader.loadCh <- blockingLoad(1, started, release)
	loader.Unlock()
	loadCtx := receiveCtx(t, started)

	ctc.Context().BeginChatLogout()
	require.Error(t, loadCtx.Err())
	close(release)
	<-loader.Stop(ctx)
}

// A load that reaches the loader after its run ended does not run.
func TestConvLoaderLoadAfterRunEnded(t *testing.T) {
	ctc, loader := setupConvLoaderNoSignupTest(t, "convloaderloadafterend")
	defer ctc.Cleanup()
	started := make(chan context.Context, 1)
	stopCh := make(chan struct{})
	close(stopCh)
	require.Nil(t, loader.load(context.TODO(), *blockingLoad(1, started, stopCh), gregor1.UID{1}, stopCh))
	require.Empty(t, started)
}

// Backgrounding the app suspends the loader after it was stopped and started
// again.
func TestConvLoaderAppStateAfterRestart(t *testing.T) {
	ctc, loader := setupConvLoaderNoSignupTest(t, "convloaderappstate")
	defer ctc.Cleanup()
	ctx := context.TODO()
	appStateCh := make(chan struct{}, 1)
	loader.appStateCh = appStateCh

	loader.Start(ctx, gregor1.UID{1})
	<-loader.Stop(ctx)
	loader.Start(ctx, gregor1.UID{1})
	defer func() { <-loader.Stop(ctx) }()

	ctc.G.MobileAppState.Update(keybase1.MobileAppState_BACKGROUND)
	select {
	case <-appStateCh:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "app state change was not handled")
	}
	require.True(t, loader.isSuspended())
}

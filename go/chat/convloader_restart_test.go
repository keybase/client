package chat

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/externalstest"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/keybase/clockwork"
	"github.com/stretchr/testify/require"
)

var (
	convLoaderTestAlice = gregor1.UID(libkb.UsernameToUID("testuser").ToBytes())
	convLoaderTestBob   = gregor1.UID(libkb.UsernameToUID("testuser2").ToBytes())
)

func newConvLoaderRestartTest(t *testing.T, name string) (*BackgroundConvLoader, clockwork.FakeClock) {
	tc := externalstest.SetupTest(t, name, 1)
	t.Cleanup(tc.Cleanup)
	tc.G.ConnectionManager = libkb.NewConnectionManager()
	g := globals.NewContext(tc.G, &globals.ChatContext{})
	g.CtxFactory = NewCtxFactory(g)
	loader := NewBackgroundConvLoader(g)
	clock := clockwork.NewFakeClock()
	loader.clock = clock
	return loader, clock
}

// countedJob needs no server: it skips the thread pull and only counts the
// loads that reach its hook.
func countedJob(loads *atomic.Int32) types.ConvLoaderJob {
	return types.ConvLoaderJob{
		ConvID:     chat1.ConversationID(bytes.Repeat([]byte{1}, 32)),
		Pagination: &chat1.Pagination{Num: 0},
		PostLoadHook: func(context.Context, chat1.ThreadView, types.ConvLoaderJob) {
			loads.Add(1)
		},
	}
}

func stopConvLoader(t *testing.T, loader *BackgroundConvLoader) {
	select {
	case <-loader.Stop(context.TODO()):
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Stop timed out")
	}
}

// Start while already started (a login hook run twice, or a login racing a
// logout) must not leave the previous run's goroutines reading the queue and
// load channel the new run uses.
func TestConvLoaderRestartWhileRunning(t *testing.T) {
	loader, _ := newConvLoaderRestartTest(t, "convLoaderRestart")
	ctx := context.TODO()
	for i := range 20 {
		if i%2 == 0 {
			loader.Start(ctx, convLoaderTestAlice)
		} else {
			loader.Start(ctx, convLoaderTestBob)
		}
	}
	stopConvLoader(t, loader)
}

// A run waiting out the delay before a task must still stop when the next
// run starts.
func TestConvLoaderStopDuringTaskDelay(t *testing.T) {
	loader, clock := newConvLoaderRestartTest(t, "convLoaderStopDuringTaskDelay")
	ctx := context.TODO()
	var loads atomic.Int32

	loader.Start(ctx, convLoaderTestAlice)
	require.NoError(t, loader.Queue(ctx, countedJob(&loads)))
	clock.BlockUntil(1)
	loader.Start(ctx, convLoaderTestBob)
	stopConvLoader(t, loader)
	require.Zero(t, loads.Load(), "the stopped run loaded its task")
}

// A run pausing after a load must still stop when the next run starts.
func TestConvLoaderStopDuringLoadPause(t *testing.T) {
	loader, clock := newConvLoaderRestartTest(t, "convLoaderStopDuringLoadPause")
	ctx := context.TODO()
	var loads atomic.Int32

	loader.Start(ctx, convLoaderTestAlice)
	require.NoError(t, loader.Queue(ctx, countedJob(&loads)))
	clock.BlockUntil(1)
	clock.Advance(time.Hour)
	require.Eventually(t, func() bool { return loads.Load() == 1 }, 5*time.Second, time.Millisecond)
	clock.BlockUntil(1)
	loader.Start(ctx, convLoaderTestBob)
	stopConvLoader(t, loader)
}

// Backgrounding the app suspends the loader for every run, not only the
// first one.
func TestConvLoaderSuspendsOnBackgroundAfterRestart(t *testing.T) {
	loader, _ := newConvLoaderRestartTest(t, "convLoaderSuspendAfterRestart")
	ctx := context.TODO()
	appStateCh := make(chan struct{}, 10)
	loader.appStateCh = appStateCh

	loader.Start(ctx, convLoaderTestAlice)
	stopConvLoader(t, loader)
	loader.Start(ctx, convLoaderTestBob)
	loader.Start(ctx, convLoaderTestAlice)

	loader.G().MobileAppState.Update(keybase1.MobileAppState_BACKGROUND)
	select {
	case <-appStateCh:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the app state change was never handled")
	}
	require.True(t, loader.isSuspended())
	stopConvLoader(t, loader)
}

// A background while stopped still holds the next run until the foreground.
func TestConvLoaderSuspendWhileStopped(t *testing.T) {
	loader, _ := newConvLoaderRestartTest(t, "convLoaderSuspendWhileStopped")
	ctx := context.TODO()

	loader.Suspend(ctx)
	loader.Start(ctx, convLoaderTestAlice)
	require.True(t, loader.isSuspended(), "the suspend was lost")
	require.True(t, loader.Resume(ctx))
	require.False(t, loader.isSuspended())
	stopConvLoader(t, loader)
}

// A load still running for the previous user is cancelled when the next
// user's run starts.
func TestConvLoaderRestartCancelsActiveLoad(t *testing.T) {
	loader, clock := newConvLoaderRestartTest(t, "convLoaderRestartCancelsLoad")
	ctx := context.TODO()
	loading := make(chan struct{})
	cancelled := make(chan struct{})
	job := countedJob(new(atomic.Int32))
	job.PostLoadHook = func(ctx context.Context, _ chat1.ThreadView, _ types.ConvLoaderJob) {
		close(loading)
		<-ctx.Done()
		close(cancelled)
	}

	loader.Start(ctx, convLoaderTestAlice)
	require.NoError(t, loader.Queue(ctx, job))
	clock.BlockUntil(1)
	clock.Advance(time.Hour)
	<-loading
	loader.Start(ctx, convLoaderTestBob)
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the previous user's load kept running")
	}
	stopConvLoader(t, loader)
}

// A load the load loop took just before its run stopped does not start.
func TestConvLoaderStoppedRunStartsNoLoad(t *testing.T) {
	loader, _ := newConvLoaderRestartTest(t, "convLoaderStoppedRunStartsNoLoad")
	var loads atomic.Int32
	run := newConvLoaderRun()
	close(run.stopCh)
	require.Nil(t, loader.load(context.TODO(), clTask{job: countedJob(&loads)}, convLoaderTestAlice, run))
	require.Zero(t, loads.Load())
}

// Stop waits for its own run only: a Start right after it must not hold
// Stop's channel open on the next run's loops.
func TestConvLoaderStopWaitsOnlyForItsRun(t *testing.T) {
	loader, clock := newConvLoaderRestartTest(t, "convLoaderStopWaitsOnlyForItsRun")
	ctx := context.TODO()
	loading := make(chan struct{})
	release := make(chan struct{})
	job := countedJob(new(atomic.Int32))
	job.PostLoadHook = func(context.Context, chat1.ThreadView, types.ConvLoaderJob) {
		close(loading)
		<-release
	}

	loader.Start(ctx, convLoaderTestAlice)
	require.NoError(t, loader.Queue(ctx, job))
	clock.BlockUntil(1)
	clock.Advance(time.Hour)
	<-loading
	stopped := loader.Stop(ctx)
	loader.Start(ctx, convLoaderTestBob)
	close(release)
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Stop waited on the next run")
	}
	stopConvLoader(t, loader)
}

// A Start while started ends the previous run; a later Stop (logout, or test
// cleanup) still waits for that run's load to exit.
func TestConvLoaderStopWaitsForSupersededRun(t *testing.T) {
	loader, clock := newConvLoaderRestartTest(t, "convLoaderStopWaitsForSupersededRun")
	ctx := context.TODO()
	loading := make(chan struct{})
	release := make(chan struct{})
	job := countedJob(new(atomic.Int32))
	job.PostLoadHook = func(context.Context, chat1.ThreadView, types.ConvLoaderJob) {
		close(loading)
		<-release
	}

	loader.Start(ctx, convLoaderTestAlice)
	require.NoError(t, loader.Queue(ctx, job))
	clock.BlockUntil(1)
	clock.Advance(time.Hour)
	<-loading
	loader.Start(ctx, convLoaderTestBob)
	stopped := loader.Stop(ctx)
	select {
	case <-stopped:
		close(release)
		require.FailNow(t, "Stop did not wait for the superseded run's load")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Stop timed out")
	}
}

// A load whose run has ended (a logout, or the next user's Start) finishes
// its hook, which queues the next page: that job must not land in the queue
// the loader uses now, which may be the next user's.
func TestConvLoaderEndedRunQueuesNoPage(t *testing.T) {
	loader, _ := newConvLoaderRestartTest(t, "convLoaderEndedRunQueuesNoPage")
	loader.G().ConvLoader = loader
	loader.Start(context.TODO(), convLoaderTestAlice)
	t.Cleanup(func() { stopConvLoader(t, loader) })
	run := newConvLoaderRun()
	job := countedJob(new(atomic.Int32))
	job.PostLoadHook = func(ctx context.Context, _ chat1.ThreadView, job types.ConvLoaderJob) {
		close(run.stopCh)
		tv := chat1.ThreadView{Pagination: &chat1.Pagination{Next: []byte("next")}}
		newConvLoaderPagebackHook(loader.G(), 0, 2)(ctx, tv, job)
	}
	require.Nil(t, loader.load(context.TODO(), clTask{job: job}, convLoaderTestAlice, run))
	loader.Lock()
	defer loader.Unlock()
	require.Zero(t, loader.run.queue.queue.Len(), "the ended run's next page was queued")
}

// Nothing runs the jobs queued between a Stop and the next Start, and that
// Start begins with an empty queue, so they are dropped rather than held.
func TestConvLoaderQueueWhileStoppedHoldsNothing(t *testing.T) {
	loader, _ := newConvLoaderRestartTest(t, "convLoaderQueueWhileStopped")
	ctx := context.TODO()
	loader.Start(ctx, convLoaderTestAlice)
	loader.Lock()
	ended := loader.run
	loader.Unlock()
	stopConvLoader(t, loader)

	require.NoError(t, loader.Queue(ctx, countedJob(new(atomic.Int32))))
	ended.queue.Lock()
	defer ended.queue.Unlock()
	require.Zero(t, ended.queue.queue.Len(), "a job queued while stopped was held")
}

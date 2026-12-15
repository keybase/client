package chat

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/kbtest"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/clockwork"
	"github.com/stretchr/testify/require"
)

var (
	unboxConvA = chat1.ConversationID("aaaa")
	unboxConvB = chat1.ConversationID("bbbb")
)

// passRecorder is the pass handed to an inboxUnboxer: it records each call and returns once the test
// releases it when gated.
type passRecorder struct {
	sync.Mutex
	calls  [][]chat1.ConversationID
	gate   chan struct{}
	called chan struct{}
}

func newPassRecorder() *passRecorder {
	return &passRecorder{called: make(chan struct{}, 100)}
}

func (p *passRecorder) pass(ctx context.Context, convIDs []chat1.ConversationID) {
	p.Lock()
	p.calls = append(p.calls, convIDs)
	gate := p.gate
	p.Unlock()
	p.called <- struct{}{}
	if gate != nil {
		<-gate
	}
}

func (p *passRecorder) getCalls() [][]chat1.ConversationID {
	p.Lock()
	defer p.Unlock()
	return append([][]chat1.ConversationID(nil), p.calls...)
}

func (p *passRecorder) waitCalled(t *testing.T) {
	select {
	case <-p.called:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "no pass")
	}
}

func waitDone(t *testing.T, done chan struct{}) {
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "run did not return")
	}
}

func TestInboxUnboxerJoinsRunningPass(t *testing.T) {
	u := newInboxUnboxer(newPassRecorder().pass)
	require.Equal(t, []chat1.ConversationID{unboxConvA, unboxConvB},
		u.request([]chat1.ConversationID{unboxConvA, unboxConvB, unboxConvA}))
	// another screen asking for a conv already being unboxed waits for that pass
	require.Empty(t, u.request([]chat1.ConversationID{unboxConvA}))
	require.Empty(t, u.request([]chat1.ConversationID{unboxConvA}))
	// the running pass may have answered A before the request: A gets one more pass
	require.Equal(t, []chat1.ConversationID{unboxConvA}, u.finish([]chat1.ConversationID{unboxConvA, unboxConvB}))
	// B is done; A is still running for the rerun
	require.Equal(t, []chat1.ConversationID{unboxConvB}, u.request([]chat1.ConversationID{unboxConvB}))
	require.Empty(t, u.finish([]chat1.ConversationID{unboxConvA}))
	require.Equal(t, []chat1.ConversationID{unboxConvA}, u.request([]chat1.ConversationID{unboxConvA}))
}

func TestInboxUnboxerDuplicateInOneRequestIsOnePass(t *testing.T) {
	u := newInboxUnboxer(newPassRecorder().pass)
	require.Equal(t, []chat1.ConversationID{unboxConvA},
		u.request([]chat1.ConversationID{unboxConvA, unboxConvA}))
	require.Empty(t, u.finish([]chat1.ConversationID{unboxConvA}))
}

func TestInboxUnboxerRunRerunsRequestedConvs(t *testing.T) {
	rec := newPassRecorder()
	rec.gate = make(chan struct{})
	u := newInboxUnboxer(rec.pass)
	start := u.request([]chat1.ConversationID{unboxConvA, unboxConvB})
	done := make(chan struct{})
	go func() {
		u.run(context.Background(), start)
		close(done)
	}()
	rec.waitCalled(t)
	u.request([]chat1.ConversationID{unboxConvA})
	rec.gate <- struct{}{}
	rec.waitCalled(t)
	rec.gate <- struct{}{}
	waitDone(t, done)
	calls := rec.getCalls()
	require.Len(t, calls, 2)
	require.Equal(t, []chat1.ConversationID{unboxConvA}, calls[1])
	require.Equal(t, []chat1.ConversationID{unboxConvA}, u.request([]chat1.ConversationID{unboxConvA}))
}

func localizedResult(convID chat1.ConversationID) types.AsyncInboxResult {
	return types.AsyncInboxResult{
		Conv: types.RemoteConversation{Conv: chat1.Conversation{
			Metadata: chat1.ConversationMetadata{ConversationID: convID},
		}},
		ConvLocal: chat1.ConversationLocal{Info: chat1.ConversationInfoLocal{Id: convID}},
	}
}

type collectResult struct {
	localized   []chat1.ConversationID
	undelivered []chat1.ConversationID
	err         error
}

func startCollect(ctx context.Context, clock clockwork.Clock, timeout time.Duration,
	localizeCb chan types.AsyncInboxResult, want ...chat1.ConversationID,
) chan collectResult {
	ch := make(chan collectResult, 1)
	go func() {
		var res collectResult
		res.undelivered, res.err = collectLocalized(ctx, clock, timeout, localizeCb, want,
			func(conv chat1.ConversationLocal) { res.localized = append(res.localized, conv.GetConvID()) })
		ch <- res
	}()
	return ch
}

func waitCollect(t *testing.T, ch chan collectResult) collectResult {
	select {
	case res := <-ch:
		return res
	case <-time.After(5 * time.Second):
		require.FailNow(t, "collectLocalized did not return")
		return collectResult{}
	}
}

func TestCollectLocalizedReturnsOnceEveryConvIsLocalized(t *testing.T) {
	localizeCb := make(chan types.AsyncInboxResult, 4)
	localizeCb <- types.AsyncInboxResult{InboxRes: &types.Inbox{}}
	localizeCb <- localizedResult(chat1.ConversationID("cccc"))
	localizeCb <- localizedResult(unboxConvA)
	localizeCb <- localizedResult(unboxConvB)
	// left open: the job may still be localizing convs nobody asked for
	res := waitCollect(t, startCollect(context.Background(), clockwork.NewFakeClock(), inboxUnboxLocalizeTimeout,
		localizeCb, unboxConvA, unboxConvB))
	require.NoError(t, res.err)
	require.Equal(t, []chat1.ConversationID{unboxConvA, unboxConvB}, res.localized)
	require.Empty(t, res.undelivered)
}

func TestCollectLocalizedGivesUpOnASuspendedLocalizer(t *testing.T) {
	clock := clockwork.NewFakeClock()
	localizeCb := make(chan types.AsyncInboxResult, 2)
	localizeCb <- localizedResult(unboxConvA)
	ch := startCollect(context.Background(), clock, inboxUnboxLocalizeTimeout, localizeCb, unboxConvA, unboxConvB)
	clock.BlockUntil(1)
	clock.Advance(inboxUnboxLocalizeTimeout)
	res := waitCollect(t, ch)
	require.NoError(t, res.err)
	require.Equal(t, []chat1.ConversationID{unboxConvA}, res.localized)
	require.Equal(t, []chat1.ConversationID{unboxConvB}, res.undelivered)
}

// the big-team unbox waits on the localizer for as long as it takes
func TestCollectLocalizedWithoutATimeoutWaitsForEveryConv(t *testing.T) {
	clock := clockwork.NewFakeClock()
	localizeCb := make(chan types.AsyncInboxResult, 2)
	localizeCb <- localizedResult(unboxConvA)
	ch := startCollect(context.Background(), clock, 0, localizeCb, unboxConvA, unboxConvB)
	clock.Advance(time.Hour)
	select {
	case res := <-ch:
		require.FailNow(t, "collectLocalized gave up", "undelivered: %v", res.undelivered)
	case <-time.After(100 * time.Millisecond):
	}
	localizeCb <- localizedResult(unboxConvB)
	res := waitCollect(t, ch)
	require.NoError(t, res.err)
	require.Equal(t, []chat1.ConversationID{unboxConvA, unboxConvB}, res.localized)
	require.Empty(t, res.undelivered)
}

func TestCollectLocalizedReturnsTheConvsAClosedChannelNeverDelivered(t *testing.T) {
	// what a localizer that isn't running leaves: the channel closed with nothing on it
	localizeCb := make(chan types.AsyncInboxResult)
	close(localizeCb)
	res := waitCollect(t, startCollect(context.Background(), clockwork.NewFakeClock(), inboxUnboxLocalizeTimeout,
		localizeCb, unboxConvA))
	require.NoError(t, res.err)
	require.Empty(t, res.localized)
	require.Equal(t, []chat1.ConversationID{unboxConvA}, res.undelivered)
}

func TestCollectLocalizedStopsWhenSessionEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := startCollect(ctx, clockwork.NewFakeClock(), inboxUnboxLocalizeTimeout,
		make(chan types.AsyncInboxResult), unboxConvA)
	cancel()
	require.ErrorIs(t, waitCollect(t, ch).err, context.Canceled)
}

func TestInboxUnboxerStopsWhenSessionEnds(t *testing.T) {
	rec := newPassRecorder()
	rec.gate = make(chan struct{})
	u := newInboxUnboxer(rec.pass)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		u.run(ctx, u.request([]chat1.ConversationID{unboxConvA}))
		close(done)
	}()
	rec.waitCalled(t)
	// would get a pass of its own if the session were still on
	u.request([]chat1.ConversationID{unboxConvA})
	cancel()
	rec.gate <- struct{}{}
	waitDone(t, done)
	require.Len(t, rec.getCalls(), 1)
}

// The tests below run against kbweb.

type flakyInboxRemote struct {
	chat1.RemoteInterface
	failures atomic.Int32
}

func (f *flakyInboxRemote) GetInboxRemote(ctx context.Context, arg chat1.GetInboxRemoteArg) (chat1.GetInboxRemoteRes, error) {
	if f.failures.Add(-1) >= 0 {
		return chat1.GetInboxRemoteRes{}, errors.New("flaky inbox remote")
	}
	return f.RemoteInterface.GetInboxRemote(ctx, arg)
}

func startUnboxLoader(t *testing.T, ctc *chatTestContext, user *kbtest.FakeUser) (context.Context, *kbtest.ChatUI,
	*UIInboxLoader,
) {
	chatUI := kbtest.NewChatUI()
	ctx := ctc.as(t, user).startCtx
	tc := ctc.world.Tcs[user.Username]
	tc.G.UIRouter = kbtest.NewMockUIRouter(chatUI)
	loader := NewUIInboxLoader(tc.Context())
	tc.ChatG.UIInboxLoader = loader
	loader.Start(ctx, gregor1.UID(user.GetUID().ToBytes()))
	t.Cleanup(func() { <-loader.Stop(ctx) })
	return ctx, chatUI, loader
}

// one inbox result per conv, keyed by conv; fails on anything past n
func recvUnboxResults(t *testing.T, chatUI *kbtest.ChatUI, n int, wait time.Duration) map[chat1.ConvIDStr]kbtest.NonblockInboxResult {
	res := make(map[chat1.ConvIDStr]kbtest.NonblockInboxResult)
	deadline := time.After(wait)
	for {
		select {
		case r := <-chatUI.InboxCb:
			require.NotContains(t, res, r.ConvID.ConvIDStr())
			res[r.ConvID.ConvIDStr()] = r
			require.LessOrEqual(t, len(res), n)
		case <-deadline:
			return res
		}
	}
}

func TestUIInboxLoaderUnboxAnswersEveryConv(t *testing.T) {
	ctc := makeChatTestContext(t, "TestUIInboxLoaderUnboxAnswersEveryConv", 2)
	defer ctc.cleanup()
	users := ctc.users()
	conv := mustCreateConversationForTest(t, ctc, users[0], chat1.TopicType_CHAT,
		chat1.ConversationMembersType_IMPTEAMNATIVE, users[1])
	ctx, chatUI, loader := startUnboxLoader(t, ctc, users[0])
	unknown := chat1.ConversationID("not-a-conv")

	require.NoError(t, loader.UnboxConvs(ctx, []chat1.ConversationID{conv.Id, unknown}, false))
	res := recvUnboxResults(t, chatUI, 2, 5*time.Second)
	require.Len(t, res, 2)
	require.NotNil(t, res[conv.Id.ConvIDStr()].ConvRes)
	require.Error(t, res[unknown.ConvIDStr()].Err)
}

func TestUIInboxLoaderUnboxJoinsConcurrentRequests(t *testing.T) {
	ctc := makeChatTestContext(t, "TestUIInboxLoaderUnboxJoinsConcurrentRequests", 2)
	defer ctc.cleanup()
	users := ctc.users()
	conv := mustCreateConversationForTest(t, ctc, users[0], chat1.TopicType_CHAT,
		chat1.ConversationMembersType_IMPTEAMNATIVE, users[1])
	ctx, chatUI, loader := startUnboxLoader(t, ctc, users[0])
	tc := ctc.world.Tcs[users[0].Username]

	loader.Lock()
	pass := loader.unboxer.pass
	var passes atomic.Int32
	loader.unboxer.pass = func(ctx context.Context, convIDs []chat1.ConversationID) {
		passes.Add(1)
		pass(ctx, convIDs)
	}
	loader.Unlock()

	// hold the pass in the localizer so the later requests find it running
	tc.Context().InboxSource.Suspend(ctx)
	for range 3 {
		require.NoError(t, loader.UnboxConvs(ctx, []chat1.ConversationID{conv.Id}, false))
	}
	tc.Context().InboxSource.Resume(ctx)
	// the joined requests share one more pass, whose answer can land in the same batch as the first
	var answers int
	deadline := time.After(5 * time.Second)
	for done := false; !done; {
		select {
		case r := <-chatUI.InboxCb:
			require.Equal(t, conv.Id.ConvIDStr(), r.ConvID.ConvIDStr())
			require.NotNil(t, r.ConvRes)
			answers++
		case <-deadline:
			done = true
		}
	}
	require.GreaterOrEqual(t, answers, 1)
	require.LessOrEqual(t, answers, 2)
	// the joined requests got a second pass, since the first may have read the conv before they came in
	require.EqualValues(t, 2, passes.Load())
}

// A LoadNonblock result that arrives after the session it was read for has stopped is dropped, not
// sent as the next session's.
func TestUIInboxLoaderLoadNonblockDropsResultsOfAStoppedSession(t *testing.T) {
	ctc := makeChatTestContext(t, "TestUIInboxLoaderLoadNonblockDropsResultsOfAStoppedSession", 2)
	defer ctc.cleanup()
	users := ctc.users()
	conv := mustCreateConversationForTest(t, ctc, users[0], chat1.TopicType_CHAT,
		chat1.ConversationMembersType_IMPTEAMNATIVE, users[1])
	ctx, chatUI, loader := startUnboxLoader(t, ctc, users[0])
	tc := ctc.world.Tcs[users[0].Username]
	uid := gregor1.UID(users[0].GetUID().ToBytes())

	// hold the localizer so the load's results arrive after the restart
	tc.Context().InboxSource.Suspend(ctx)
	loadDone := make(chan error, 1)
	go func() {
		// as the RPC does: the suspend holds only localizer-cancelable jobs
		loadDone <- loader.LoadNonblock(globals.CtxAddLocalizerCancelable(ctx), &chat1.GetInboxLocalQuery{ConvIDs: []chat1.ConversationID{conv.Id}},
			nil, false)
	}()
	select {
	case r := <-chatUI.InboxCb:
		require.NotNil(t, r.InboxRes)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "no unverified inbox")
	}
	<-loader.Stop(ctx)
	loader.Start(ctx, uid)
	tc.Context().InboxSource.Resume(ctx)
	select {
	case err := <-loadDone:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "LoadNonblock did not return")
	}
	select {
	case r := <-chatUI.InboxCb:
		require.FailNow(t, "the stopped session's result reached the UI", "conv: %s", r.ConvID)
	case <-time.After(2 * time.Second):
	}
}

func TestUIInboxLoaderUnboxAnswersAFailedReadWithAFailure(t *testing.T) {
	ctc := makeChatTestContext(t, "TestUIInboxLoaderUnboxAnswersAFailedReadWithAFailure", 2)
	defer ctc.cleanup()
	users := ctc.users()
	conv := mustCreateConversationForTest(t, ctc, users[0], chat1.TopicType_CHAT,
		chat1.ConversationMembersType_IMPTEAMNATIVE, users[1])
	ctx, chatUI, loader := startUnboxLoader(t, ctc, users[0])
	tc := ctc.world.Tcs[users[0].Username]
	uid := gregor1.UID(users[0].GetUID().ToBytes())

	require.NoError(t, tc.Context().InboxSource.Clear(ctx, uid, &types.ClearOpts{SendLocalAdminNotification: false}))
	flaky := &flakyInboxRemote{RemoteInterface: ctc.as(t, users[0]).ri}
	flaky.failures.Store(1)
	tc.Context().InboxSource.SetRemoteInterface(func() chat1.RemoteInterface { return flaky })
	require.NoError(t, loader.UnboxConvs(ctx, []chat1.ConversationID{conv.Id}, false))
	res := recvUnboxResults(t, chatUI, 1, 10*time.Second)
	require.Len(t, res, 1)
	require.Error(t, res[conv.Id.ConvIDStr()].Err)
}

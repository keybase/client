package service

import (
	"context"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/keybase/go-framed-msgpack-rpc/rpc"
	"github.com/stretchr/testify/require"
)

func gregorStateOf(items ...gregor1.Item) gregor1.State {
	var s gregor1.State
	for i := range items {
		s.Items_ = append(s.Items_, gregor1.ItemAndMetadata{Item_: &items[i]})
	}
	return s
}

func gregorItem(category, body string) gregor1.Item {
	return gregor1.Item{Category_: gregor1.Category(category), Body_: gregor1.Body(body)}
}

func TestBuildGregorUIPrefs(t *testing.T) {
	empty := buildGregorUIPrefs(gregor1.State{})
	require.True(t, empty.AllowAnimatedEmojis)
	require.Empty(t, empty.PinnedConvs)

	prefs := buildGregorUIPrefs(gregorStateOf(
		gregorItem("chatPinnedConvs", `["c1",7,"","c2","c1"]`),
		gregorItem("chatPinnedConvsOther", `["nope"]`),
		gregorItem("exploding:c1", "300"),
		gregorItem("exploding:c2", "garbage"),
		gregorItem("exploding:c3", " 60\n"),
		gregorItem("chosenChannelsForTeam", `["team1",2,"team2","team1"]`),
		gregorItem("blockButtons.t1", `{"adder":"testuser"}`),
		gregorItem("blockButtons.t2", `{"adder":3}`),
		gregorItem("blockButtons.t3", `not json`),
		gregorItem("team.request_access:a", `{"id":"t1","username":"testuser-mac"}`),
		gregorItem("team.request_access:b", `{"id":"t1","username":"testuser"}`),
		gregorItem("team.request_access:c", `{"id":"t1","username":"testuser"}`),
		gregorItem("team.request_access:d", `{"id":"t2"}`),
		gregorItem("emojianimations", "\x01"),
		gregorItem("unrelated", "x"),
	))
	require.Equal(t, keybase1.GregorUIPrefs{
		PinnedConvs:             []string{"c1", "c2"},
		ExplodingModes:          map[string]int{"c1": 300, "c3": 60},
		ChosenChannelsTeamnames: []string{"team1", "team2"},
		BlockButtonsAdders:      map[string]string{"t1": "testuser"},
		TeamAccessRequests:      map[string][]string{"t1": {"testuser", "testuser-mac"}},
		AllowAnimatedEmojis:     false,
	}, prefs)
}

// recordingCli is the transport edge to the GUI: it records each notification sent on it, after
// onSend returns.
type recordingCli struct {
	mu     sync.Mutex
	sent   []keybase1.PushUIPrefsArg
	onSend func()
}

func (c *recordingCli) Call(context.Context, string, any, any, time.Duration) error { return nil }

func (c *recordingCli) CallCompressed(context.Context, string, any, any, rpc.CompressionType, time.Duration) error {
	return nil
}

func (c *recordingCli) Notify(_ context.Context, method string, arg any, _ time.Duration) error {
	if c.onSend != nil {
		c.onSend()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if method == "keybase.1.gregorUI.pushUIPrefs" {
		c.sent = append(c.sent, arg.([]any)[0].(keybase1.PushUIPrefsArg))
	}
	return nil
}

func (c *recordingCli) pinned() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var res [][]string
	for _, a := range c.sent {
		res = append(res, a.Prefs.PinnedConvs)
	}
	return res
}

// newTestGregorUIPrefsHandler gives a handler on an open connection.
func newTestGregorUIPrefsHandler(t *testing.T, g *libkb.GlobalContext) (*gregorUIPrefsHandler, *recordingCli) {
	server, client := net.Pipe()
	t.Cleanup(func() {
		_ = server.Close()
		_ = client.Close()
	})
	xp := libkb.NewTransportFromSocket(g, server, keybase1.NetworkSource_LOCAL)
	h := newGregorUIPrefsHandler(g, g.ConnectionManager.AddConnection(xp), xp)
	cli := &recordingCli{}
	h.cli = keybase1.GregorUIClient{Cli: cli}
	return h, cli
}

func firehoseHandlers(gh *gregorHandler) []libkb.GregorFirehoseHandler {
	gh.Lock()
	defer gh.Unlock()
	return slices.Clone(gh.firehoseHandlers)
}

func waitForSignal(t *testing.T, ch <-chan struct{}, what string) {
	select {
	case <-ch:
	case <-time.After(20 * time.Second):
		require.Fail(t, "timed out waiting for "+what)
	}
}

// setupLocalGregor gives a gregor handler whose client state is changed directly, with no server.
func setupLocalGregor(t *testing.T) (libkb.TestContext, *gregorHandler, gregor1.UID, func(cat, body string)) {
	tc, g := setupGregorTest(t)
	tc.G.SetService()
	uid := gregor1.UID(newMsgID())
	h := newGregorHandler(g)
	h.Init()
	t.Cleanup(func() { h.Shutdown(context.Background()) })
	_, err := h.resetGregorClient(context.TODO(), uid, gregor1.DeviceID{})
	require.NoError(t, err)
	msgs := newGregordMock(g.ExternalG().Log)
	last := map[string]gregor1.Message{}
	set := func(cat, body string) {
		if prev, ok := last[cat]; ok {
			dismissal := msgs.newDismissal(uid, prev).(gregor1.Message)
			require.NoError(t, h.gregorCli.StateMachineConsumeMessage(context.TODO(), dismissal))
		}
		m := msgs.newIbm2(uid, gregor1.Category(cat), gregor1.Body(body))
		require.NoError(t, h.gregorCli.StateMachineConsumeMessage(context.TODO(), m))
		last[cat] = m
	}
	return tc, h, uid, set
}

// While one push is being sent the state changes and another push starts: the newer state goes out
// second, whether the first push is the one a registering handler gets or a later one.
func TestGregorUIPrefsPushesKeepReadOrder(t *testing.T) {
	for name, firstPush := range map[string]func(*gregorHandler, libkb.GregorFirehoseHandler){
		"registering": func(gh *gregorHandler, h libkb.GregorFirehoseHandler) { gh.PushFirehoseHandler(h) },
		"new data": func(gh *gregorHandler, h libkb.GregorFirehoseHandler) {
			gh.firehoseHandlers = []libkb.GregorFirehoseHandler{h}
			gh.pushStateOnce(keybase1.PushReason_NEW_DATA)
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc, gh, uid, set := setupLocalGregor(t)
			defer tc.Cleanup()
			h, cli := newTestGregorUIPrefsHandler(t, tc.G)

			set("chatPinnedConvs", `["c1"]`)
			secondDone := make(chan struct{})
			var sends atomic.Int32
			cli.onSend = func() {
				if sends.Add(1) > 1 {
					return
				}
				set("chatPinnedConvs", `["c2"]`)
				go func() {
					defer close(secondDone)
					gh.pushStateOnce(keybase1.PushReason_NEW_DATA)
				}()
				// long enough for the second push to be sent first if it didn't wait for this one
				select {
				case <-secondDone:
				case <-time.After(200 * time.Millisecond):
				}
			}
			firstPush(gh, h)
			waitForSignal(t, secondDone, "the second push")
			require.Equal(t, [][]string{{"c1"}, {"c2"}}, cli.pinned())
			for _, arg := range cli.sent {
				require.Equal(t, keybase1.UID(uid.String()), arg.Uid)
			}
		})
	}
}

// A handler that registers while a push is going out gets the later pushes, and one whose
// connection closed is removed.
func TestGregorFirehoseHandlersChangeDuringAPush(t *testing.T) {
	tc, gh, _, set := setupLocalGregor(t)
	defer tc.Cleanup()
	set("chatPinnedConvs", `["c1"]`)
	first, firstCli := newTestGregorUIPrefsHandler(t, tc.G)
	late, lateCli := newTestGregorUIPrefsHandler(t, tc.G)
	closed := newGregorUIPrefsHandler(tc.G, 0, nil)
	gh.firehoseHandlers = []libkb.GregorFirehoseHandler{closed, first}

	registered := make(chan struct{})
	firstCli.onSend = sync.OnceFunc(func() {
		go func() {
			defer close(registered)
			gh.PushFirehoseHandler(late)
		}()
		require.Eventually(t, func() bool { return slices.Contains(firehoseHandlers(gh), libkb.GregorFirehoseHandler(late)) },
			20*time.Second, time.Millisecond)
	})
	gh.pushStateOnce(keybase1.PushReason_NEW_DATA)
	waitForSignal(t, registered, "the registration")

	set("chatPinnedConvs", `["c2"]`)
	gh.pushStateOnce(keybase1.PushReason_NEW_DATA)
	require.Equal(t, [][]string{{"c1"}, {"c2"}}, firstCli.pinned())
	require.Equal(t, [][]string{{"c1"}, {"c2"}}, lateCli.pinned())
	require.Equal(t, []libkb.GregorFirehoseHandler{first, late}, firehoseHandlers(gh))
}

// Reset doesn't wait for a send that is stuck on a client, and the rest of that push reaches
// neither the other handlers nor the layout. The next session starts with unknown layout pins.
func TestGregorPushStopsWhenItsSessionEnds(t *testing.T) {
	tc, gh, uid, set := setupLocalGregor(t)
	defer tc.Cleanup()
	layout := &layoutRecorder{shown: true}
	gh.G().UIInboxLoader = layout
	set("chatPinnedConvs", `["c1"]`)
	gh.pushStateOnce(keybase1.PushReason_NEW_DATA)
	require.Equal(t, 1, layout.count())

	stuck, stuckCli := newTestGregorUIPrefsHandler(t, tc.G)
	next, nextCli := newTestGregorUIPrefsHandler(t, tc.G)
	gh.firehoseHandlers = []libkb.GregorFirehoseHandler{stuck, next}
	sending, release := make(chan struct{}), make(chan struct{})
	stuckCli.onSend = sync.OnceFunc(func() {
		close(sending)
		<-release
	})
	set("chatPinnedConvs", `["c2"]`)
	pushed, reset := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(pushed)
		gh.pushStateOnce(keybase1.PushReason_NEW_DATA)
	}()
	waitForSignal(t, sending, "the send")
	go func() {
		defer close(reset)
		_ = gh.Reset()
	}()
	waitForSignal(t, reset, "Reset")
	close(release)
	waitForSignal(t, pushed, "the push")
	require.Empty(t, nextCli.pinned())
	require.Equal(t, 1, layout.count())

	_, err := gh.resetGregorClient(context.TODO(), uid, gregor1.DeviceID{})
	require.NoError(t, err)
	set("chatPinnedConvs", `["c1"]`)
	gh.pushStateOnce(keybase1.PushReason_NEW_DATA)
	require.Equal(t, [][]string{{"c1"}}, nextCli.pinned())
	require.Equal(t, 2, layout.count())
}

type layoutRecorder struct {
	types.DummyUIInboxLoader
	mu      sync.Mutex
	shown   bool
	updates int
}

func (l *layoutRecorder) UpdateShownLayout(context.Context, chat1.InboxLayoutReselectMode, string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.shown {
		return false
	}
	l.updates++
	return true
}

func (l *layoutRecorder) setShown(shown bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.shown = shown
}

func (l *layoutRecorder) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.updates
}

// No layout is rebuilt before one is shown, and the pins only count as applied once a rebuild
// was queued, so the first push after the layout is shown still catches a change.
func TestGregorPinChangesWaitForAShownLayout(t *testing.T) {
	tc, gh, _, set := setupLocalGregor(t)
	defer tc.Cleanup()
	layout := &layoutRecorder{}
	gh.G().UIInboxLoader = layout
	push := func() { gh.pushStateOnce(keybase1.PushReason_NEW_DATA) }

	set("chatPinnedConvs", `["c1"]`)
	push()
	require.Equal(t, 0, layout.count())

	layout.setShown(true)
	push()
	require.Equal(t, 1, layout.count())
	push()
	require.Equal(t, 1, layout.count())

	set("chatPinnedConvs", `["c2"]`)
	push()
	require.Equal(t, 2, layout.count())
}

// The layout was built before any rebuild was queued here, so its pins aren't known: removing the
// last pin from another device must still rebuild it.
func TestGregorRemoteUnpinOfLastPinUpdatesLayout(t *testing.T) {
	tc, gh, _, set := setupLocalGregor(t)
	defer tc.Cleanup()
	layout := &layoutRecorder{}
	gh.G().UIInboxLoader = layout
	push := func() { gh.pushStateOnce(keybase1.PushReason_NEW_DATA) }

	set("chatPinnedConvs", `["a"]`)
	push()
	require.Equal(t, 0, layout.count())

	layout.setShown(true)
	set("chatPinnedConvs", `[]`)
	push()
	require.Equal(t, 1, layout.count())
	push()
	require.Equal(t, 1, layout.count())
}

// A pin change that arrives in a connect-time sync rebuilds the layout, including a
// dismissal, which the state machine consumes before the in-band replay could see it.
func TestGregorSyncedPinChangesUpdateLayout(t *testing.T) {
	tc, g := setupGregorTest(t)
	defer tc.Cleanup()
	tc.G.SetService()
	layout := &layoutRecorder{shown: true}
	g.UIInboxLoader = layout

	uid := gregor1.UID(newMsgID())
	h := newGregorHandler(g)
	h.Init()
	h.testingEvents = newTestingEvents()
	defer h.Shutdown(context.Background())
	_, err := h.resetGregorClient(context.TODO(), uid, gregor1.DeviceID{})
	require.NoError(t, err)
	server := newGregordMock(g.ExternalG().Log)

	sync := func() {
		ctime := gregor1.Time(0)
		if pctime := h.gregorCli.StateMachineLatestCTime(context.TODO()); pctime != nil {
			ctime = gregor1.ToTime(*pctime)
		}
		sres, err := server.SyncAll(context.TODO(), chat1.SyncAllArg{Uid: uid, DeviceID: gregor1.DeviceID{}, Ctime: ctime})
		require.NoError(t, err)
		_, err = h.serverSync(context.TODO(), server, h.gregorCli, &sres.Notification)
		require.NoError(t, err)
		select {
		case r := <-h.testingEvents.replayThreadCh:
			require.NoError(t, r.err)
		case <-time.After(20 * time.Second):
			require.Fail(t, "no replay event received")
		}
	}

	pins := server.newIbm2(uid, "chatPinnedConvs", gregor1.Body(`["c1"]`))
	require.NoError(t, server.ConsumeMessage(context.TODO(), pins))
	sync()
	require.Equal(t, 1, layout.count())

	// nothing changed: no rebuild
	sync()
	require.Equal(t, 1, layout.count())

	require.NoError(t, server.ConsumeMessage(context.TODO(), server.newDismissal(uid, pins).(gregor1.Message)))
	sync()
	require.Equal(t, 2, layout.count())
}

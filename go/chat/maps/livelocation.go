package maps

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/keybase/client/go/chat/globals"
	"github.com/keybase/client/go/chat/storage"
	"github.com/keybase/client/go/chat/types"
	"github.com/keybase/client/go/chat/utils"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/chat1"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/keybase/clockwork"
	"golang.org/x/sync/errgroup"
)

// clearWatchTimeout bounds the call that clears a tracker's position watch.
const clearWatchTimeout = 5 * time.Second

type LiveLocationTracker struct {
	globals.Contextified
	utils.DebugLabeler
	sync.Mutex

	clock          clockwork.Clock
	storage        *trackStorage
	updateInterval time.Duration
	uid            gregor1.UID
	// run is what tracker goroutines run on, and nil while l is stopped;
	// ended holds the ended runs whose trackers have not exited, for Stop to
	// wait on.
	run       *trackerRun
	ended     utils.StoppedGroups
	trackers  map[types.LiveLocationKey]*locationTrack
	lastCoord chat1.Coordinate
	maxCoords int
	// restorePending is set while the running user's saved trackers are yet
	// to be read: Start could not read them (no device key yet).
	restorePending bool

	// testing only
	TestingCoordsAddedCh chan struct{}
}

// trackerRun is one context that tracker goroutines run on, and the group
// they run in.
type trackerRun struct {
	ctx    context.Context
	cancel context.CancelFunc
	eg     errgroup.Group
}

func NewLiveLocationTracker(g *globals.Context) *LiveLocationTracker {
	return &LiveLocationTracker{
		Contextified: globals.NewContextified(g),
		DebugLabeler: utils.NewDebugLabeler(g.ExternalG(), "LiveLocationTracker", false),

		storage:        newTrackStorage(g),
		trackers:       make(map[types.LiveLocationKey]*locationTrack),
		updateInterval: 30 * time.Second,
		maxCoords:      500,
		clock:          clockwork.NewRealClock(),
	}
}

func (l *LiveLocationTracker) Start(ctx context.Context, uid gregor1.UID) {
	defer l.Trace(ctx, nil, "Start")()
	// with no user, ClearAllExcept would delete every user's saved trackers
	if uid.IsNil() {
		l.Debug(ctx, "Start: no user, not starting")
		return
	}
	l.Lock()
	defer l.Unlock()
	if l.run != nil && l.uid.Eq(uid) {
		// The login hooks ran again for a device that was already logged in.
		// They start a new chat session, which cancels the trackers' context.
		l.Debug(ctx, "Start: already started")
		l.ensureRunLocked()
		l.restoreLocked(ctx)
		return
	}
	// another user's run (a login racing a logout) ends first, and its last
	// coordinate is that user's
	if l.run != nil {
		l.lastCoord = chat1.Coordinate{}
	}
	l.stopLocked()
	// saved trackers outlive a Stop, so a share carries on after a restart;
	// another user's Start ends them
	if err := l.storage.ClearAllExcept(uid); err != nil {
		l.Debug(ctx, "Start: failed to clear other users' trackers: %s", err)
	}
	l.uid = uid
	l.newRunLocked()
	l.restorePending = true
	// bring back any trackers that we have stored. This is most relevant when being woken
	// up on iOS due to a location update. THe app might need to recreate all of its trackers
	// if the app had been killed.
	l.restoreLocked(ctx)
}

func (l *LiveLocationTracker) Stop(ctx context.Context) chan struct{} {
	defer l.Trace(ctx, nil, "Stop")()
	l.Lock()
	defer l.Unlock()
	l.stopLocked()
	// also waits on runs a logout hook ended
	return l.ended.Wait()
}

// stopLocked cancels the running trackers, if l is started, and forgets them
// in memory. Their saved copies stay on disk for the user's next Start.
// Callers hold l's lock.
func (l *LiveLocationTracker) stopLocked() {
	if l.run == nil {
		return
	}
	l.endRunLocked()
	for _, t := range l.trackers {
		t.Stop()
	}
	l.trackers = make(map[types.LiveLocationKey]*locationTrack)
	l.uid = nil
}

// newRunLocked starts a run on the current chat session's context.
func (l *LiveLocationTracker) newRunLocked() {
	run := &trackerRun{}
	run.ctx, run.cancel = context.WithCancel(l.G().SessionContext())
	l.run = run
}

// endRunLocked cancels the current run, if there is one, and leaves it for
// Stop to wait on. Callers hold l's lock.
func (l *LiveLocationTracker) endRunLocked() {
	if l.run == nil {
		return
	}
	l.run.cancel()
	l.ended.Add(&l.run.eg)
	l.run = nil
}

// ensureRunLocked makes sure the trackers run on a live context. A new chat
// session cancels the current one, which ends every tracker goroutine but
// leaves the trackers in memory and on disk; then this runs fresh copies of
// them on a new run, with the coordinates still queued for the old ones (only
// LocationUpdate queues them, under l's lock). Callers hold l's lock and have
// checked that l is started.
func (l *LiveLocationTracker) ensureRunLocked() {
	if l.run.ctx.Err() == nil {
		return
	}
	l.endRunLocked()
	l.newRunLocked()
	old := l.trackers
	l.trackers = make(map[types.LiveLocationKey]*locationTrack)
	for key, t := range old {
		t.Drain(chat1.Coordinate{})
		t = newLocationTrackFromDisk(t.ToDisk())
		l.trackers[key] = t
		l.goTrackerLocked(t)
	}
}

// OnLogout stops the trackers, if the service has not already, and forgets
// the last coordinate and deletes every user's saved trackers. It runs after
// the active device is cleared, so it cannot tell whose they are.
func (l *LiveLocationTracker) OnLogout(mctx libkb.MetaContext) error {
	l.Lock()
	defer l.Unlock()
	l.stopLocked()
	l.lastCoord = chat1.Coordinate{}
	if err := l.storage.ClearAllExcept(nil); err != nil {
		l.Debug(mctx.Ctx(), "OnLogout: failed to clear saved trackers: %s", err)
	}
	return nil
}

// addTrackerLocked saves t and runs it for the current user, stopping any
// tracker it replaces. Callers hold l's lock and have checked that l is
// started.
func (l *LiveLocationTracker) addTrackerLocked(ctx context.Context, t *locationTrack) {
	l.ensureRunLocked()
	// the save below replaces the saved trackers, so read any unread ones first
	l.restoreLocked(ctx)
	if old := l.trackers[t.Key()]; old != nil {
		old.Stop()
	}
	l.trackers[t.Key()] = t
	l.saveLocked(ctx)
	l.goTrackerLocked(t)
}

// goTrackerLocked runs t on the current run. Callers hold l's lock and have
// checked that l is started.
func (l *LiveLocationTracker) goTrackerLocked(t *locationTrack) {
	run := l.run
	uid := l.uid
	run.eg.Go(func() error { return l.tracker(run.ctx, uid, t) })
}

// isReplaced reports whether another tracker now runs for t's message.
func (l *LiveLocationTracker) isReplaced(t *locationTrack) bool {
	l.Lock()
	defer l.Unlock()
	current := l.trackers[t.Key()]
	return current != nil && current != t
}

// removeTrackerLocked forgets t, which has ended (expired, stopped by the
// user, or unable to watch the position), in memory and on disk. Callers hold
// l's lock. It saves with a background context, so a cancellation that races
// the tracker's exit does not skip the write. It does nothing unless uid is
// still the running user (stopLocked forgot uid's trackers when uid stopped)
// and t is still the tracker under its key (not replaced since, nor forgotten
// by StopAllTracking).
func (l *LiveLocationTracker) removeTrackerLocked(uid gregor1.UID, t *locationTrack) {
	if !uid.Eq(l.uid) || l.trackers[t.Key()] != t {
		return
	}
	delete(l.trackers, t.Key())
	l.saveLocked(context.Background())
}

func (l *LiveLocationTracker) ActivelyTracking(ctx context.Context) bool {
	l.Lock()
	defer l.Unlock()
	return len(l.trackers) > 0
}

func (l *LiveLocationTracker) saveLocked(ctx context.Context) {
	if l.uid.IsNil() {
		return
	}
	var trackers []*locationTrack
	for _, t := range l.trackers {
		trackers = append(trackers, t)
	}
	if err := l.storage.Save(ctx, l.uid, trackers); err != nil {
		l.Debug(ctx, "save: failed to save: %s", err)
	}
}

// restoreLocked runs the running user's saved trackers, if they are yet to be
// read; one whose message already has a tracker is left out. If they can't be
// read, it leaves them to be read on the next call. Callers hold l's lock and
// have checked that l is started.
func (l *LiveLocationTracker) restoreLocked(ctx context.Context) {
	if !l.restorePending {
		return
	}
	trackers, err := l.storage.Restore(ctx, l.uid)
	if err != nil {
		l.Debug(ctx, "restoreLocked: failed to read, will try again: %s", err)
		return
	}
	l.restorePending = false
	if len(trackers) == 0 {
		return
	}
	l.Debug(ctx, "restoreLocked: restored %d trackers", len(trackers))
	for _, t := range trackers {
		// clients that kept stopped trackers saved them with Stopped set
		if t.IsStopped() {
			continue
		}
		if _, ok := l.trackers[t.Key()]; ok {
			continue
		}
		l.trackers[t.Key()] = t
		l.goTrackerLocked(t)
	}
}

func (l *LiveLocationTracker) getChatUI(ctx context.Context) libkb.ChatUI {
	ui, err := l.G().UIRouter.GetChatUI()
	if err != nil || ui == nil {
		l.Debug(ctx, "getChatUI: no chat UI found: err: %s", err)
		return utils.NullChatUI{}
	}
	return ui
}

type unfurlNotifyListener struct {
	globals.Contextified
	utils.DebugLabeler
	libkb.NoopNotifyListener

	outboxID chat1.OutboxID
	doneCh   chan struct{}
}

func newUnfurlNotifyListener(g *globals.Context, outboxID chat1.OutboxID, doneCh chan struct{}) *unfurlNotifyListener {
	return &unfurlNotifyListener{
		Contextified: globals.NewContextified(g),
		DebugLabeler: utils.NewDebugLabeler(g.ExternalG(), "maps.unfurlNotifyListener", false),
		outboxID:     outboxID,
		doneCh:       doneCh,
	}
}

func (n *unfurlNotifyListener) NewChatActivity(uid keybase1.UID, activity chat1.ChatActivity,
	source chat1.ChatActivitySource,
) {
	ctx := context.Background()
	st, err := activity.ActivityType()
	if err != nil {
		n.Debug(ctx, "NewChatActivity: failed to get type: %s", err)
		return
	}
	switch st {
	case chat1.ChatActivityType_INCOMING_MESSAGE:
		msg := activity.IncomingMessage().Message
		if msg.IsOutbox() {
			return
		}
		if n.outboxID.Eq(msg.GetOutboxID()) {
			n.doneCh <- struct{}{}
		}
	case chat1.ChatActivityType_FAILED_MESSAGE:
		recs := activity.FailedMessage().OutboxRecords
		for _, r := range recs {
			if n.outboxID.Eq(&r.OutboxID) {
				n.doneCh <- struct{}{}
				break
			}
		}
	}
}

// updateMapUnfurl posts t's map for uid, the user whose run started t.
func (l *LiveLocationTracker) updateMapUnfurl(ctx context.Context, uid gregor1.UID, t *locationTrack,
	done bool,
) (err error) {
	ctx = globals.ChatCtx(ctx, l.G(), keybase1.TLFIdentifyBehavior_CHAT_GUI, nil, nil)
	defer l.Trace(ctx, &err, "updateMapUnfurl")()
	l.Lock()
	current := uid.Eq(l.uid)
	lastCoord := l.lastCoord
	l.Unlock()
	if !current {
		return errors.New("tracker's user is no longer logged in")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	msg, err := l.G().ChatHelper.GetMessage(ctx, uid, t.convID, t.msgID, true, nil)
	if err != nil {
		return err
	}
	if !msg.IsValid() {
		return errors.New("invalid message")
	}
	mvalid := msg.Valid()
	var coords []chat1.Coordinate
	trackerCoords := t.GetCoords()
	if len(trackerCoords) == 0 {
		if !lastCoord.IsZero() {
			coords = []chat1.Coordinate{lastCoord}
		} else {
			return errors.New("no coordinates")
		}
	} else {
		coords = trackerCoords
	}
	last := coords[len(coords)-1]
	conv, err := utils.GetVerifiedConv(ctx, l.G(), uid, t.convID, types.InboxSourceDataSourceAll)
	if err != nil {
		return err
	}

	// Prefetch the next unfurl, and then delete any others. We do the prefetch so that there isn't
	// a large lag after we delete the unfurl and when we post the next one. We link back to the
	// tracker in the URL so we can get all the coordinates in the scraper. The cb param
	// makes it so the unfurler doesn't think it has already unfurled this URL and skips it.
	body := fmt.Sprintf("https://%s/?lat=%f&lon=%f&acc=%f&cb=%s&done=%v", types.MapsDomain,
		last.Lat, last.Lon, last.Accuracy, libkb.RandStringB64(3), done)
	if !t.getCurrentPosition {
		body += fmt.Sprintf("&livekey=%s", t.Key())
	}
	l.G().Unfurler.Prefetch(ctx, uid, t.convID, body)
	for unfurlMsgID := range mvalid.Unfurls {
		// delete the old unfurl first to make way for the new
		if err := l.G().ChatHelper.DeleteMsg(ctx, t.convID, conv.Info.TlfName, unfurlMsgID); err != nil {
			return err
		}
	}

	// Create a new unfurl on the new URL, and wait for it to complete before charging forward. This way
	// we won't get into a state with multiple unfurls in the thread
	mvalid.MessageBody = chat1.NewMessageBodyWithText(chat1.MessageText{
		Body: body,
	})
	newMsg := chat1.NewMessageUnboxedWithValid(mvalid)
	unfurlDoneCh := make(chan struct{}, 10)
	outboxID := storage.GetOutboxIDFromURL(body, t.convID, newMsg)
	listenerID := l.G().NotifyRouter.AddListener(newUnfurlNotifyListener(l.G(), outboxID, unfurlDoneCh))
	l.G().Unfurler.UnfurlAndSend(ctx, uid, t.convID, newMsg, nil)
	select {
	case <-unfurlDoneCh:
	case <-ctx.Done():
		l.Debug(ctx, "updateMapUnfurl: context cancelled")
	case <-time.After(time.Minute):
		l.Debug(ctx, "updateMapUnfurl: timed out waiting for unfurl callback, charging...")
	}
	l.G().NotifyRouter.RemoveListener(listenerID)
	return nil
}

func (l *LiveLocationTracker) startWatch(ctx context.Context, t *locationTrack) (watchID chat1.LocationWatchID, err error) {
	// try this a couple times in case we are starting fresh and the UI isn't ready yet
	maxWatchAttempts := 20
	watchAttempts := 0
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if watchID, err = l.getChatUI(ctx).ChatWatchPosition(ctx, t.convID, t.perm); err != nil {
			l.Debug(ctx, "startWatch: unable to watch position: attempt: %d msg: %s", watchAttempts, err)
			if watchAttempts > maxWatchAttempts {
				return 0, err
			}
		} else {
			break
		}
		watchAttempts++
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return watchID, nil
}

// clearWatch asks the UI to stop watchID's position watch, giving it up to
// clearWatchTimeout. It touches no tracker state.
func (l *LiveLocationTracker) clearWatch(ctx context.Context, watchID chat1.LocationWatchID) {
	ctx, cancel := context.WithTimeout(ctx, clearWatchTimeout)
	defer cancel()
	if err := l.getChatUI(ctx).ChatClearWatch(ctx, watchID); err != nil {
		l.Debug(ctx, "tracker[%v]: error clearing watch: %+v", watchID, err)
	}
}

func (l *LiveLocationTracker) tracker(ctx context.Context, uid gregor1.UID, t *locationTrack) error {
	// A tracker that ended before it ran (a saved share whose end passed while
	// the service was down, or one whose run was cancelled until after its
	// end) posts its final map as an expiry would, then is deleted. If ctx is
	// cancelled first, it stays saved and posts at the next run.
	if t.endTime.Before(l.clock.Now()) {
		l.Debug(ctx, "tracker: old tracker, not running and clearing")
		if !t.getCurrentPosition {
			_ = l.updateMapUnfurl(ctx, uid, t, true)
		}
		l.Lock()
		defer l.Unlock()
		if ctx.Err() == nil {
			l.removeTrackerLocked(uid, t)
		}
		return errors.New("tracker from the past")
	}

	// Remove the tracker when it ends, including if startWatch fails, so a
	// failed tracker does not linger in l.trackers or on disk. One whose
	// context was cancelled (Stop, logout, a new chat session) stays saved.
	defer func() {
		l.Lock()
		defer l.Unlock()
		if ctx.Err() != nil {
			return
		}
		l.removeTrackerLocked(uid, t)
	}()
	watchID, err := l.startWatch(ctx, t)
	if err != nil {
		return err
	}
	// ctx may be cancelled already (Stop, logout, a new chat session), and the
	// watch must be cleared all the same. The clear runs outside the run's
	// group, so Stop (and the logout hooks) don't wait on the UI answering.
	clearCtx := context.WithoutCancel(ctx)
	defer func() { go l.clearWatch(clearCtx, watchID) }()
	// if this is a live location request, just put whatever the last coord is on the screen, makes it
	// feel more live
	l.Lock()
	lastCoord := l.lastCoord
	l.Unlock()
	if !lastCoord.IsZero() {
		l.Debug(ctx, "tracker[%v]: updating with last coord", watchID)
		// Non-blocking: LocationUpdate may have filled the buffer during startWatch retries.
		select {
		case t.updateCh <- lastCoord:
		default:
		}
	}
	firstUpdate := true
	shouldUpdate := false
	nextUpdate := l.clock.Now().Add(l.updateInterval)
	for {
		select {
		case coord := <-t.updateCh:
			added := t.Drain(coord)
			l.Debug(ctx, "tracker[%v]: got coords", watchID)
			if firstUpdate {
				l.Debug(ctx, "tracker[%v]: updating due to live location first update", watchID)
				_ = l.updateMapUnfurl(ctx, uid, t, false)
			} else {
				shouldUpdate = true
			}
			firstUpdate = false
			l.Lock()
			l.saveLocked(ctx)
			l.Unlock()
			l.Debug(ctx, "tracker[%v]: added %d coords", watchID, added)
			if l.TestingCoordsAddedCh != nil {
				for range added {
					l.TestingCoordsAddedCh <- struct{}{}
				}
			}
		case <-l.clock.AfterTime(nextUpdate):
			// we update the map unfurl on a timer so we don't spam delete and recreate it
			if shouldUpdate {
				// drain anything in the buffer if we are being updated and posting at the same time
				t.Drain(chat1.Coordinate{})
				l.Debug(ctx, "tracker[%v]: updating due to next update", watchID)
				_ = l.updateMapUnfurl(ctx, uid, t, false)
				shouldUpdate = false
			}
			nextUpdate = l.clock.Now().Add(l.updateInterval)
		case <-l.clock.AfterTime(t.endTime):
			l.Debug(ctx, "tracker[%v]: live location complete, updating", watchID)
			added := t.Drain(chat1.Coordinate{})
			if t.getCurrentPosition && !shouldUpdate && added == 0 {
				// only bother for current position if we have a coordinate
				return nil
			}
			_ = l.updateMapUnfurl(ctx, uid, t, true)
			return nil
		case <-t.stopCh:
			l.Debug(ctx, "tracker[%v]: stopped, updating with done status", watchID)
			// a replaced tracker's message is still being shared
			if t.getCurrentPosition || ctx.Err() != nil || l.isReplaced(t) {
				return nil
			}
			_ = l.updateMapUnfurl(ctx, uid, t, true)
			return nil
		case <-ctx.Done():
			l.Debug(ctx, "tracker[%v]: context cancelled", watchID)
			return nil
		}
	}
}

func (l *LiveLocationTracker) GetCurrentPosition(ctx context.Context, uid gregor1.UID,
	convID chat1.ConversationID, msgID chat1.MessageID,
) {
	defer l.Trace(ctx, nil, "GetCurrentPosition")()
	l.Lock()
	defer l.Unlock()
	if l.run == nil || !uid.Eq(l.uid) {
		l.Debug(ctx, "GetCurrentPosition: sender is not the running user, skipping")
		return
	}
	// start up a live location tracker for a small amount of time to make sure we get a good
	// coordinate
	t := newLocationTrack(convID, msgID, l.clock.Now().Add(4*time.Second), true, l.maxCoords, false)
	l.addTrackerLocked(ctx, t)
}

func (l *LiveLocationTracker) StartTracking(ctx context.Context, uid gregor1.UID,
	convID chat1.ConversationID, msgID chat1.MessageID, endTime time.Time,
) {
	defer l.Trace(ctx, nil, "StartTracking")()
	l.Lock()
	defer l.Unlock()
	if l.run == nil || !uid.Eq(l.uid) {
		l.Debug(ctx, "StartTracking: sender is not the running user, skipping")
		return
	}
	t := newLocationTrack(convID, msgID, endTime, false, l.maxCoords, false)
	l.addTrackerLocked(ctx, t)
}

func (l *LiveLocationTracker) LocationUpdate(ctx context.Context, coord chat1.Coordinate) {
	defer l.Trace(ctx, nil, "LocationUpdate")()
	l.Lock()
	defer l.Unlock()
	if l.G().IsMobileAppType() {
		// if the app is woken up as the result of a location update, and we think we are currently
		// backgrounded, then go ahead and mark us as background active so that we can get
		// location updates out
		l.G().MobileAppState.UpdateWithCheck(keybase1.MobileAppState_BACKGROUNDACTIVE,
			func(curState keybase1.MobileAppState) bool {
				return curState == keybase1.MobileAppState_BACKGROUND
			})
	}
	if l.lastCoord.Eq(coord) {
		l.Debug(ctx, "LocationUpdate: ignoring dup coordinate")
		return
	}
	l.lastCoord = coord
	for _, t := range l.trackers {
		select {
		case t.updateCh <- coord:
		default:
			l.Debug(ctx, "LocationUpdate: failed to push coordinate, queue full")
		}
	}
}

func (l *LiveLocationTracker) GetCoordinates(ctx context.Context, key types.LiveLocationKey) (res []chat1.Coordinate) {
	defer l.Trace(ctx, nil, "GetCoordinates")()
	l.Lock()
	defer l.Unlock()
	if t, ok := l.trackers[key]; ok {
		res = t.GetCoords()
	}
	if len(res) == 0 {
		res = append(res, l.lastCoord)
	}
	return res
}

func (l *LiveLocationTracker) GetEndTime(ctx context.Context, key types.LiveLocationKey) *time.Time {
	defer l.Trace(ctx, nil, "GetEndTime")()
	l.Lock()
	defer l.Unlock()
	if t, ok := l.trackers[key]; ok {
		return &t.endTime
	}
	return nil
}

// StopAllTracking ends every share of uid's and deletes uid's saved trackers,
// so the next Start doesn't resume them. uid need not be the running user:
// the saved trackers are deleted even before this process's Start.
func (l *LiveLocationTracker) StopAllTracking(ctx context.Context, uid gregor1.UID) (err error) {
	defer l.Trace(ctx, &err, "StopAllTracking")()
	l.Lock()
	defer l.Unlock()
	if l.run != nil && uid.Eq(l.uid) {
		for _, t := range l.trackers {
			t.Stop()
		}
		// forget them now rather than when their goroutines exit, so a Start
		// before then can't keep them running
		l.trackers = make(map[types.LiveLocationKey]*locationTrack)
	}
	return l.storage.Clear(uid)
}

func (l *LiveLocationTracker) SetClock(clock clockwork.Clock) {
	l.clock = clock
}

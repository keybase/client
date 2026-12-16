package chat

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"strings"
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

type UIInboxLoader struct {
	globals.Contextified
	utils.DebugLabeler
	sync.Mutex

	uid        gregor1.UID
	stopCh     chan struct{}
	workCtx    context.Context
	workCancel context.CancelFunc
	unboxer    *inboxUnboxer
	started    bool
	eg         errgroup.Group
	// closed once the last stop's eg.Wait has returned; a Start waits on it before reusing eg
	stoppedCh chan struct{}
	// bumped by every Start and Stop: a Start that waited on stoppedCh gives up when a later Start or
	// Stop came in meanwhile
	gen uint64

	clock                 clockwork.Clock
	transmitCh            chan any
	layoutCh              chan chat1.InboxLayoutReselectMode
	bigTeamUnboxCh        chan []chat1.ConversationID
	convTransmitBatch     map[chat1.ConvIDStr]chat1.ConversationLocal
	batchDelay            time.Duration
	lastBatchFlush        time.Time
	lastLayoutFlush       time.Time
	smallTeamBound        int
	defaultSmallTeamBound int

	// layout tracking
	lastLayoutMu sync.Mutex
	lastLayout   *chat1.UIInboxLayout

	// share donation: skip fetch/donate when sorted convIDs unchanged
	lastShareDonationMu   sync.Mutex
	lastShareDonationHash uint64

	// testing
	testingLayoutForceMode bool
}

func NewUIInboxLoader(g *globals.Context) *UIInboxLoader {
	defaultSmallTeamBound := 100
	if g.IsMobileAppType() {
		defaultSmallTeamBound = 50
	}
	return &UIInboxLoader{
		Contextified:          globals.NewContextified(g),
		DebugLabeler:          utils.NewDebugLabeler(g.ExternalG(), "UIInboxLoader", false),
		convTransmitBatch:     make(map[chat1.ConvIDStr]chat1.ConversationLocal),
		clock:                 clockwork.NewRealClock(),
		batchDelay:            200 * time.Millisecond,
		smallTeamBound:        defaultSmallTeamBound,
		defaultSmallTeamBound: defaultSmallTeamBound,
	}
}

func (h *UIInboxLoader) Start(ctx context.Context, uid gregor1.UID) {
	defer h.Trace(ctx, nil, "Start")()
	h.Lock()
	waitCh := h.doStopLocked(ctx)
	h.gen++
	gen := h.gen
	h.Unlock()
	<-waitCh
	h.Lock()
	defer h.Unlock()
	if h.gen != gen {
		h.Debug(ctx, "Start: superseded while waiting for the previous stop")
		return
	}
	h.transmitCh = make(chan any, 1000)
	h.layoutCh = make(chan chat1.InboxLayoutReselectMode, 1000)
	h.bigTeamUnboxCh = make(chan []chat1.ConversationID, 1000)
	h.stopCh = make(chan struct{})
	workCtx, cancel := context.WithCancel(h.G().SessionContext())
	h.workCtx = workCtx
	h.workCancel = cancel
	h.started = true
	h.uid = uid
	h.convTransmitBatch = make(map[chat1.ConvIDStr]chat1.ConversationLocal)
	stopCh := h.stopCh
	transmitCh := h.transmitCh
	h.unboxer = newInboxUnboxer(func(ctx context.Context, convIDs []chat1.ConversationID) {
		h.unboxPass(ctx, transmitCh, inboxUnboxLocalizeTimeout, convIDs)
	})
	h.setLastLayout(nil)
	// registered under the lock, so a Stop never waits on eg while this start is still adding to it
	h.eg.Go(func() error { return h.transmitLoop(workCtx, stopCh) })
	h.eg.Go(func() error { return h.layoutLoop(workCtx, stopCh) })
	h.eg.Go(func() error { return h.bigTeamUnboxLoop(workCtx, stopCh, transmitCh) })
}

func (h *UIInboxLoader) Stop(ctx context.Context) chan struct{} {
	defer h.Trace(ctx, nil, "Stop")()
	h.Lock()
	defer h.Unlock()
	h.gen++
	return h.doStopLocked(ctx)
}

func (h *UIInboxLoader) doStopLocked(ctx context.Context) chan struct{} {
	ch := make(chan struct{})
	if h.started {
		if h.workCancel != nil {
			h.workCancel()
			h.workCancel = nil
		}
		h.workCtx = nil
		h.unboxer = nil
		close(h.stopCh)
		h.started = false
		h.uid = nil
		h.convTransmitBatch = make(map[chat1.ConvIDStr]chat1.ConversationLocal)
		h.stoppedCh = ch
		go func() {
			err := h.eg.Wait()
			if err != nil {
				h.Debug(ctx, "Stop: error waiting: %+v", err)
			}
			close(ch)
		}()
	} else if h.stoppedCh != nil {
		// an earlier stop may still be waiting on eg: hand back its channel
		ch = h.stoppedCh
	} else {
		close(ch)
	}
	h.setLastLayout(nil)
	return ch
}

func (h *UIInboxLoader) sessionUID(ctx context.Context) (gregor1.UID, error) {
	uid, _, _, err := h.session(ctx)
	return uid, err
}

// session returns the running session's uid and the channels its transmitLoop reads and stops on.
func (h *UIInboxLoader) session(ctx context.Context) (uid gregor1.UID, transmitCh chan any,
	stopCh chan struct{}, err error,
) {
	h.Lock()
	started := h.started
	uid, transmitCh, stopCh = h.uid, h.transmitCh, h.stopCh
	h.Unlock()
	if !started || uid.IsNil() || globals.ChatSessionStale(ctx, h.G()) {
		return uid, nil, nil, storage.NewAbortedError()
	}
	return uid, transmitCh, stopCh, nil
}

func (h *UIInboxLoader) getChatUI(ctx context.Context) (libkb.ChatUI, error) {
	if h.G().UIRouter == nil {
		return nil, errors.New("no UI router available")
	}
	ui, err := h.G().UIRouter.GetChatUI()
	if err != nil {
		return nil, err
	}
	if ui == nil {
		h.Debug(ctx, "getChatUI: no chat UI found")
		return nil, errors.New("no chat UI available")
	}
	return ui, nil
}

func (h *UIInboxLoader) presentUnverifiedInbox(ctx context.Context, uid gregor1.UID, convs []types.RemoteConversation,
	offline bool,
) (res chat1.UnverifiedInboxUIItems, err error) {
	for _, rawConv := range convs {
		if len(rawConv.Conv.MaxMsgSummaries) == 0 {
			h.Debug(ctx, "presentUnverifiedInbox: invalid convo, no max msg summaries, skipping: %s",
				rawConv.Conv.GetConvID())
			continue
		}
		res.Items = append(res.Items, utils.PresentRemoteConversation(ctx, h.G(), uid, rawConv))
	}
	res.Offline = offline
	return res, err
}

type unverifiedResponse struct {
	Convs      []types.RemoteConversation
	Query      *chat1.GetInboxLocalQuery
	Pagination *chat1.Pagination
}

type conversationResponse struct {
	Conv chat1.ConversationLocal
}

type failedResponse struct {
	Conv chat1.ConversationLocal
}

func (h *UIInboxLoader) flushConvBatch(ctx context.Context) (err error) {
	if len(h.convTransmitBatch) == 0 {
		return nil
	}
	ctx = globals.ChatCtx(ctx, h.G(), keybase1.TLFIdentifyBehavior_CHAT_GUI, nil, nil)
	defer h.Trace(ctx, &err, "flushConvBatch")()
	uid, sessErr := h.sessionUID(ctx)
	var convs []chat1.ConversationLocal
	for _, conv := range h.convTransmitBatch {
		convs = append(convs, conv)
	}
	h.lastBatchFlush = h.clock.Now()
	h.convTransmitBatch = make(map[chat1.ConvIDStr]chat1.ConversationLocal) // clear batch always
	if sessErr != nil {
		return sessErr
	}
	h.Debug(ctx, "flushConvBatch: transmitting %d convs", len(convs))
	defer func() {
		if _, sessErr := h.sessionUID(ctx); sessErr != nil {
			return
		}
		if err != nil {
			h.Debug(ctx, "flushConvBatch: failed to transmit, retrying convs: num: %d err: %s",
				len(convs), err)
			for _, conv := range convs {
				h.G().FetchRetrier.Failure(ctx, uid,
					NewConversationRetry(h.G(), conv.GetConvID(), &conv.Info.Triple.Tlfid, InboxLoad))
			}
		}
		if err = h.G().InboxSource.MergeLocalMetadata(ctx, uid, convs); err != nil {
			h.Debug(ctx, "flushConvBatch: unable to write inbox local metadata: %s", err)
		}
	}()
	start := time.Now()
	dat, err := json.Marshal(utils.PresentConversationLocals(ctx, h.G(), uid, convs,
		utils.PresentParticipantsModeInclude))
	if err != nil {
		return err
	}
	h.Debug(ctx, "flushConvBatch: present time: %v", time.Since(start))
	ui, err := h.getChatUI(ctx)
	if err != nil {
		return err
	}
	start = time.Now()
	err = ui.ChatInboxConversation(ctx, chat1.ChatInboxConversationArg{
		Convs: string(dat),
		Uid:   keybase1.UID(uid.String()),
	})
	h.Debug(ctx, "flushConvBatch: transmit time: %v", time.Since(start))
	return err
}

func (h *UIInboxLoader) flushUnverified(ctx context.Context, r unverifiedResponse) (err error) {
	uid, sessErr := h.sessionUID(ctx)
	if sessErr != nil {
		return sessErr
	}
	defer func() {
		if err != nil {
			h.Debug(ctx, "flushUnverified: failed to transmit, retrying: %s", err)
			if _, sessErr := h.sessionUID(ctx); sessErr == nil {
				h.G().FetchRetrier.Failure(ctx, uid, NewFullInboxRetry(h.G(), r.Query))
			}
		}
	}()
	start := time.Now()
	uires, err := h.presentUnverifiedInbox(ctx, uid, r.Convs, h.G().InboxSource.IsOffline(ctx))
	if err != nil {
		h.Debug(ctx, "flushUnverified: failed to present untrusted inbox, failing: %s", err.Error())
		return err
	}
	jbody, err := json.Marshal(uires)
	if err != nil {
		h.Debug(ctx, "flushUnverified: failed to JSON up unverified inbox: %s", err.Error())
		return err
	}
	h.Debug(ctx, "flushUnverified: present time: %v", time.Since(start))
	ui, err := h.getChatUI(ctx)
	if err != nil {
		return err
	}
	start = time.Now()
	h.Debug(ctx, "flushUnverified: sending unverified inbox: num convs: %d bytes: %d", len(r.Convs),
		len(jbody))
	if err := ui.ChatInboxUnverified(ctx, chat1.ChatInboxUnverifiedArg{
		Inbox: string(jbody),
	}); err != nil {
		h.Debug(ctx, "flushUnverified: failed to send unverfified inbox: %s", err)
		return err
	}
	h.Debug(ctx, "flushUnverified: sent unverified inbox successfully: %v", time.Since(start))
	return nil
}

func (h *UIInboxLoader) flushFailed(ctx context.Context, r failedResponse) {
	uid, sessErr := h.sessionUID(ctx)
	if sessErr != nil {
		return
	}
	ui, err := h.getChatUI(ctx)
	h.Debug(ctx, "flushFailed: transmitting: %s", r.Conv.GetConvID())
	if err == nil {
		if err := ui.ChatInboxFailed(ctx, chat1.ChatInboxFailedArg{
			ConvID: r.Conv.GetConvID(),
			Error:  utils.PresentConversationErrorLocal(ctx, h.G(), uid, *r.Conv.Error),
			Uid:    keybase1.UID(uid.String()),
		}); err != nil {
			h.Debug(ctx, "flushFailed: failed to send failed conv: %s", err)
		}
	}
	// If we get a transient failure, add this to the retrier queue
	if r.Conv.Error.Typ == chat1.ConversationErrorType_TRANSIENT {
		if _, sessErr := h.sessionUID(ctx); sessErr == nil {
			h.G().FetchRetrier.Failure(ctx, uid,
				NewConversationRetry(h.G(), r.Conv.GetConvID(), &r.Conv.Info.Triple.Tlfid, InboxLoad))
		}
	}
}

func (h *UIInboxLoader) transmitOnce(ctx context.Context, imsg any) {
	switch msg := imsg.(type) {
	case unverifiedResponse:
		_ = h.flushConvBatch(ctx)
		_ = h.flushUnverified(ctx, msg)
	case failedResponse:
		_ = h.flushConvBatch(ctx)
		h.flushFailed(ctx, msg)
	case unboxMissedResponse:
		_ = h.flushConvBatch(ctx)
		h.flushMissed(ctx, msg)
	case conversationResponse:
		h.convTransmitBatch[msg.Conv.GetConvID().ConvIDStr()] = msg.Conv
		if h.clock.Since(h.lastBatchFlush) > h.batchDelay {
			_ = h.flushConvBatch(ctx)
		}
	}
}

func (h *UIInboxLoader) transmitLoop(ctx context.Context, shutdownCh chan struct{}) error {
	for {
		select {
		case msg := <-h.transmitCh:
			h.transmitOnce(ctx, msg)
		case <-h.clock.After(h.batchDelay):
			_ = h.flushConvBatch(ctx)
		case <-shutdownCh:
			h.Debug(context.Background(), "transmitLoop: shutting down")
			return nil
		}
	}
}

func (h *UIInboxLoader) LoadNonblock(ctx context.Context, query *chat1.GetInboxLocalQuery,
	maxUnbox *int, skipUnverified bool,
) (err error) {
	defer h.Trace(ctx, &err, "LoadNonblock")()
	uid, transmitCh, stopCh, err := h.session(ctx)
	if err != nil {
		h.Debug(ctx, "LoadNonblock: rejecting, loader not started for current session")
		return err
	}
	// a result that outlives this session is dropped rather than sent as the next session's
	transmit := func(msg any) {
		select {
		case transmitCh <- msg:
		case <-stopCh:
		}
	}
	// Retry helpers
	retryInboxLoad := func() {
		h.G().FetchRetrier.Failure(ctx, uid, NewFullInboxRetry(h.G(), query))
	}
	retryConvLoad := func(convID chat1.ConversationID, tlfID *chat1.TLFID) {
		h.G().FetchRetrier.Failure(ctx, uid, NewConversationRetry(h.G(), convID, tlfID, InboxLoad))
	}
	defer func() {
		// handle errors on the main processing thread, any errors during localizaton are handled
		// in the goroutine for localization callbacks
		if err != nil {
			if _, ok := err.(storage.AbortedError); ok {
				return
			}
			if _, sessErr := h.sessionUID(ctx); sessErr != nil {
				return
			}
			if query != nil && len(query.ConvIDs) > 0 {
				h.Debug(ctx, "LoadNonblock: failed to load convID query, retrying all convs")
				for _, convID := range query.ConvIDs {
					retryConvLoad(convID, nil)
				}
			} else {
				h.Debug(ctx, "LoadNonblock: failed to load general query, retrying")
				retryInboxLoad()
			}
		}
	}()

	// Invoke nonblocking inbox read and get remote inbox version to send back
	// as our result
	_, localizeCb, err := h.G().InboxSource.Read(ctx, uid, types.ConversationLocalizerNonblocking,
		types.InboxSourceDataSourceAll, maxUnbox, query)
	if err != nil {
		return err
	}

	// Wait for inbox to get sent to us
	var lres types.AsyncInboxResult
	if skipUnverified {
		select {
		case lres = <-localizeCb:
			h.Debug(ctx, "LoadNonblock: received unverified inbox, skipping send")
		case <-time.After(time.Minute):
			return fmt.Errorf("timeout waiting for inbox result")
		case <-ctx.Done():
			h.Debug(ctx, "LoadNonblock: context canceled waiting for unverified (skip): %s")
			return ctx.Err()
		}
	} else {
		select {
		case lres = <-localizeCb:
			if lres.InboxRes == nil {
				return fmt.Errorf("invalid conversation localize callback received")
			}
			transmit(unverifiedResponse{
				Convs: lres.InboxRes.ConvsUnverified,
				Query: query,
			})
		case <-time.After(time.Minute):
			return fmt.Errorf("timeout waiting for inbox result")
		case <-ctx.Done():
			h.Debug(ctx, "LoadNonblock: context canceled waiting for unverified")
			return ctx.Err()
		}
	}

	// Consume localize callbacks and send out to UI.
	for convRes := range localizeCb {
		go func(convRes types.AsyncInboxResult) {
			if convRes.ConvLocal.Error != nil {
				h.Debug(ctx, "LoadNonblock: *** error conv: id: %s err: %s",
					convRes.Conv.ConvIDStr, convRes.ConvLocal.Error.Message)
				transmit(failedResponse{
					Conv: convRes.ConvLocal,
				})
			} else {
				h.Debug(ctx, "LoadNonblock: success: conv: %s", convRes.Conv.ConvIDStr)
				transmit(conversationResponse{
					Conv: convRes.ConvLocal,
				})
			}
		}(convRes)
	}
	return nil
}

func (h *UIInboxLoader) Query() chat1.GetInboxLocalQuery {
	topicType := chat1.TopicType_CHAT
	vis := keybase1.TLFVisibility_PRIVATE
	return chat1.GetInboxLocalQuery{
		ComputeActiveList: true,
		TopicType:         &topicType,
		TlfVisibility:     &vis,
		Status: []chat1.ConversationStatus{
			chat1.ConversationStatus_UNFILED,
			chat1.ConversationStatus_FAVORITE,
			chat1.ConversationStatus_MUTED,
		},
		MemberStatus: []chat1.ConversationMemberStatus{
			chat1.ConversationMemberStatus_ACTIVE,
			chat1.ConversationMemberStatus_PREVIEW,
			chat1.ConversationMemberStatus_RESET,
		},
	}
}

type bigTeam struct {
	name  string
	id    chat1.TLFIDStr
	convs []types.RemoteConversation
}

func newBigTeam(name string, id chat1.TLFIDStr) *bigTeam {
	return &bigTeam{name: name, id: id}
}

func (b *bigTeam) sort() {
	sort.Slice(b.convs, func(i, j int) bool {
		return strings.Compare(strings.ToLower(b.convs[i].GetTopicName()),
			strings.ToLower(b.convs[j].GetTopicName())) < 0
	})
}

type bigTeamCollector struct {
	teams map[string]*bigTeam
}

func newBigTeamCollector() *bigTeamCollector {
	return &bigTeamCollector{
		teams: make(map[string]*bigTeam),
	}
}

func (c *bigTeamCollector) appendConv(conv types.RemoteConversation) {
	name := utils.GetRemoteConvTLFName(conv)
	bt, ok := c.teams[name]
	if !ok {
		bt = newBigTeam(name, conv.Conv.Metadata.IdTriple.Tlfid.TLFIDStr())
		c.teams[name] = bt
	}
	bt.convs = append(bt.convs, conv)
}

func (c *bigTeamCollector) finalize(ctx context.Context) (res []chat1.UIInboxBigTeamRow) {
	var bts []*bigTeam
	for _, bt := range c.teams {
		bt.sort()
		bts = append(bts, bt)
	}
	sort.Slice(bts, func(i, j int) bool {
		return strings.Compare(bts[i].name, bts[j].name) < 0
	})
	for _, bt := range bts {
		res = append(res, chat1.NewUIInboxBigTeamRowWithLabel(chat1.UIInboxBigTeamLabelRow{Name: bt.name, Id: bt.id}))
		for _, conv := range bt.convs {
			row := utils.PresentRemoteConversationAsBigTeamChannelRow(ctx, conv)
			res = append(res, chat1.NewUIInboxBigTeamRowWithChannel(row))
		}
	}
	return res
}

// orderSmallTeamRows puts pinned rows first in pinned-list order, then the
// rest newest first. Pinned IDs with no matching row are ignored.
func orderSmallTeamRows(rows []chat1.UIInboxSmallTeamRow, pinned []chat1.ConvIDStr) {
	pinIndex := make(map[chat1.ConvIDStr]int, len(pinned))
	for i, id := range pinned {
		pinIndex[id] = i
	}
	for i := range rows {
		_, rows[i].IsPinned = pinIndex[rows[i].ConvID]
	}
	sort.SliceStable(rows, func(i, j int) bool {
		pi, iPinned := pinIndex[rows[i].ConvID]
		pj, jPinned := pinIndex[rows[j].ConvID]
		switch {
		case iPinned && jPinned:
			return pi < pj
		case iPinned != jPinned:
			return iPinned
		default:
			return rows[i].Time.After(rows[j].Time)
		}
	})
}

func (h *UIInboxLoader) buildLayout(ctx context.Context, inbox types.Inbox,
	reselectMode chat1.InboxLayoutReselectMode,
) (res chat1.UIInboxLayout) {
	var widgetList []chat1.UIInboxSmallTeamRow
	var btunboxes []chat1.ConversationID
	btcollector := newBigTeamCollector()
	selectedInLayout := false
	selectedConv := h.G().Syncer.GetSelectedConversation()
	username := h.G().Env.GetUsername().String()
	for _, conv := range inbox.ConvsUnverified {
		if conv.Conv.IsSelfFinalized(username) {
			h.Debug(ctx, "buildLayout: skipping self finalized conv: %s", conv.ConvIDStr)
			continue
		}
		if conv.GetConvID().Eq(selectedConv) {
			selectedInLayout = true
		}
		switch conv.GetTeamType() {
		case chat1.TeamType_COMPLEX:
			if conv.LocalMetadata == nil {
				btunboxes = append(btunboxes, conv.GetConvID())
			}
			btcollector.appendConv(conv)
		default:
			// filter empty convs we didn't create
			if utils.IsConvEmpty(conv.Conv) && conv.Conv.CreatorInfo != nil &&
				!conv.Conv.CreatorInfo.Uid.Eq(h.uid) {
				continue
			}
			res.SmallTeams = append(res.SmallTeams,
				utils.PresentRemoteConversationAsSmallTeamRow(ctx, conv,
					h.G().GetEnv().GetUsername().String()))
		}
		widgetList = append(widgetList, utils.PresentRemoteConversationAsSmallTeamRow(ctx, conv,
			h.G().GetEnv().GetUsername().String()))
	}
	pinned, err := utils.GetPinnedConvs(ctx, h.G())
	if err != nil {
		h.Debug(ctx, "buildLayout: failed to get pinned convs: %s", err)
	}
	orderSmallTeamRows(res.SmallTeams, pinned)
	res.BigTeams = btcollector.finalize(ctx)
	res.TotalSmallTeams = len(res.SmallTeams)
	if res.TotalSmallTeams > h.smallTeamBound {
		res.SmallTeams = res.SmallTeams[:h.smallTeamBound]
		// clear extra snippets to keep the payload size manageable
		for i := 50; i < len(res.SmallTeams); i++ {
			res.SmallTeams[i].Snippet = nil
			res.SmallTeams[i].SnippetDecoration = chat1.SnippetDecoration_NONE
		}
	}
	if !selectedInLayout || reselectMode == chat1.InboxLayoutReselectMode_FORCE {
		// select a new conv for the UI
		var reselect chat1.UIInboxReselectInfo
		reselect.OldConvID = selectedConv.ConvIDStr()
		if len(res.SmallTeams) > 0 {
			reselect.NewConvID = &res.SmallTeams[0].ConvID
		}
		h.Debug(ctx, "buildLayout: adding reselect info: %s", reselect)
		res.ReselectInfo = &reselect
	}
	if len(widgetList) > 0 {
		if !h.G().IsMobileAppType() {
			// Sort widgetList by badge then time
			badgeState := h.G().Badger.State()
			sort.Slice(widgetList, func(i, j int) bool {
				ibadged := badgeState.ConversationBadgeStr(ctx, widgetList[i].ConvID) > 0
				jbadged := badgeState.ConversationBadgeStr(ctx, widgetList[j].ConvID) > 0
				if ibadged && !jbadged {
					return true
				} else if !ibadged && jbadged {
					return false
				}
				return widgetList[i].Time.After(widgetList[j].Time)
			})
			// only set widget entries on desktop to the top overall convs
			if len(widgetList) > 5 {
				widgetList = widgetList[:5]
			}
			res.WidgetList = widgetList
		} else if h.G().ShareIntentDonator != nil {
			// Sort by LastSendTime
			sort.Slice(widgetList, func(i, j int) bool {
				return widgetList[i].LastSendTime.After(widgetList[j].LastSendTime)
			})
			go h.prepareShareConversations(ctx, widgetList)
		}
	}
	if len(btunboxes) > 0 {
		h.Debug(ctx, "buildLayout: big teams missing names, unboxing: %v", len(btunboxes))
		h.queueBigTeamUnbox(btunboxes)
	}
	return res
}

// hashSortedConvs returns a rolling hash of the sorted conversation IDs.
// Used to skip avatar fetch and donation when the suggested set is unchanged.
func hashSortedConvs(convs []types.ShareConversation) uint64 {
	if len(convs) == 0 {
		return 0
	}
	sorted := make([]types.ShareConversation, len(convs))
	copy(sorted, convs)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].ConvID < sorted[j].ConvID
	})
	h := fnv.New64a()
	for _, conv := range sorted {
		h.Write([]byte(conv.ConvID))
		buf := make([]byte, 8)
		lastSend := max(conv.LastSendTime, 0)
		// lastSend is in [0, maxint64] here; conversion to uint64 is safe (G115)
		binary.BigEndian.PutUint64(buf, uint64(lastSend)) //nolint:gosec // G115: clamped above
		h.Write(buf)
	}
	return h.Sum64()
}

func (h *UIInboxLoader) prepareShareConversations(ctx context.Context, widgetList []chat1.UIInboxSmallTeamRow) {
	defer h.Trace(ctx, nil, "prepareShareConversations(%d)", len(widgetList))()
	if h.G().ShareIntentDonator == nil {
		h.Debug(ctx, "nil ShareIntentDonator, aborting")
		return
	}

	type teamAvatarReq struct {
		rowIdx   int
		teamName string
	}
	type userAvatarReq struct {
		rowIdx int
		users  []string
	}
	var teamReqs []teamAvatarReq
	var userReqs []userAvatarReq
	var allTeamNames []string
	var allUserNames []string
	var conversations []types.ShareConversation
	for _, row := range widgetList {
		// clip to 2 suggested convs
		if len(conversations) >= 2 {
			break
		}

		conversations = append(conversations, types.ShareConversation{ConvID: string(row.ConvID), Name: row.Name, LastSendTime: row.LastSendTime})
		idx := len(conversations) - 1
		if row.IsTeam {
			teamName := utils.ParseTeamNameFromDisplayName(row.Name)
			teamReqs = append(teamReqs, teamAvatarReq{rowIdx: idx, teamName: teamName})
			allTeamNames = append(allTeamNames, teamName)
		} else {
			users := utils.ParseParticipantNamesFromDisplayName(row.Name, 2)
			if len(users) > 0 {
				userReqs = append(userReqs, userAvatarReq{rowIdx: idx, users: users})
				allUserNames = append(allUserNames, users...)
			}
		}
	}

	hash := hashSortedConvs(conversations)

	h.lastShareDonationMu.Lock()
	lastHash := h.lastShareDonationHash
	h.lastShareDonationMu.Unlock()
	if hash == lastHash && lastHash != 0 {
		h.Debug(ctx, "prepareShareConversations: same conv set (hash %x), skipping donate", hash)
		return
	}

	// Best-effort avatar fetch; donate without avatar on failure
	mctx := h.G().MetaContext(ctx)
	format := keybase1.AvatarFormat("square_192")
	formats := []keybase1.AvatarFormat{format}

	if res, err := h.G().GetAvatarLoader().LoadTeams(mctx, allTeamNames, formats); err == nil && res.Picmap != nil {
		for _, req := range teamReqs {
			if pm := res.Picmap[req.teamName]; pm != nil && string(pm[format]) != "" {
				conversations[req.rowIdx].AvatarURL = string(pm[format])
			}
		}
	}

	if res, err := h.G().GetAvatarLoader().LoadUsers(mctx, allUserNames, formats); err == nil && res.Picmap != nil {
		for _, req := range userReqs {
			var url1, url2 string
			for j, u := range req.users {
				if pm := res.Picmap[u]; pm != nil && string(pm[format]) != "" {
					if j == 0 {
						url1 = string(pm[format])
					} else {
						url2 = string(pm[format])
					}
				}
			}
			if url1 != "" {
				conversations[req.rowIdx].AvatarURL = url1
				if url2 != "" {
					conversations[req.rowIdx].AvatarURL2 = url2
				}
			}
		}
	}

	h.G().ShareIntentDonator.DonateShareConversations(conversations)

	h.lastShareDonationMu.Lock()
	h.lastShareDonationHash = hash
	h.lastShareDonationMu.Unlock()
}

// OnLogout clears donated share intents on logout so the next user does not see the previous user's suggestions.
func (h *UIInboxLoader) OnLogout(mctx libkb.MetaContext) error {
	<-h.Stop(mctx.Ctx())
	if h.G().ShareIntentDonator != nil {
		h.G().ShareIntentDonator.DeleteAllDonations()
	}
	return nil
}

func (h *UIInboxLoader) getInboxFromQuery(ctx context.Context) (inbox types.Inbox, err error) {
	defer h.Trace(ctx, &err, "getInboxFromQuery")()
	uid, err := h.sessionUID(ctx)
	if err != nil {
		return inbox, err
	}
	query := h.Query()
	rquery, _, err := h.G().InboxSource.GetInboxQueryLocalToRemote(ctx, &query)
	if err != nil {
		return inbox, err
	}
	return h.G().InboxSource.ReadUnverified(ctx, uid, types.InboxSourceDataSourceAll, rquery)
}

func (h *UIInboxLoader) flushLayout(ctx context.Context, reselectMode chat1.InboxLayoutReselectMode) (err error) {
	ctx = globals.ChatCtx(ctx, h.G(), keybase1.TLFIdentifyBehavior_GUI, nil, nil)
	defer h.Trace(ctx, &err, "flushLayout")()
	uid, err := h.sessionUID(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			h.Debug(ctx, "flushLayout: failed to transmit, retrying: %s", err)
			if _, sessErr := h.sessionUID(ctx); sessErr == nil {
				q := h.Query()
				h.G().FetchRetrier.Failure(ctx, uid, NewFullInboxRetry(h.G(), &q))
			}
		}
	}()
	ui, err := h.getChatUI(ctx)
	if err != nil {
		h.Debug(ctx, "flushLayout: no chat UI available, skipping send")
		return nil
	}
	inbox, err := h.getInboxFromQuery(ctx)
	if err != nil {
		return err
	}
	layout := h.buildLayout(ctx, inbox, reselectMode)
	dat, err := json.Marshal(layout)
	if err != nil {
		return err
	}
	if err := ui.ChatInboxLayout(ctx, string(dat)); err != nil {
		return err
	}
	h.setLastLayout(&layout)
	return nil
}

func (h *UIInboxLoader) queueBigTeamUnbox(convIDs []chat1.ConversationID) {
	select {
	case h.bigTeamUnboxCh <- convIDs:
	default:
		h.Debug(context.Background(), "queueBigTeamUnbox: failed to queue big team unbox, queue full")
	}
}

func (h *UIInboxLoader) bigTeamUnboxLoop(ctx context.Context, shutdownCh chan struct{}, transmitCh chan any) error {
	ctx = globals.ChatCtx(ctx, h.G(), keybase1.TLFIdentifyBehavior_GUI, nil, nil)
	for {
		select {
		case convIDs := <-h.bigTeamUnboxCh:
			doneCh := make(chan struct{})
			ctx, cancel := context.WithCancel(ctx)
			go func(ctx context.Context) {
				defer close(doneCh)
				h.Debug(ctx, "bigTeamUnboxLoop: pulled %d convs to unbox", len(convIDs))
				h.unboxPass(ctx, transmitCh, 0, convIDs)
				// update layout again after we have done all this work to get everything in the right order
				h.UpdateLayout(ctx, chat1.InboxLayoutReselectMode_DEFAULT, "big team unbox")
			}(ctx)
			select {
			case <-doneCh:
			case <-shutdownCh:
				h.Debug(ctx, "bigTeamUnboxLoop: shutdown during unboxing, going down")
				cancel()
				return nil
			}
			cancel()
		case <-shutdownCh:
			h.Debug(ctx, "bigTeamUnboxLoop: shutting down")
			return nil
		}
	}
}

func (h *UIInboxLoader) layoutLoop(ctx context.Context, shutdownCh chan struct{}) error {
	var shouldFlush bool
	var lastReselectMode chat1.InboxLayoutReselectMode
	reset := func() {
		shouldFlush = false
		lastReselectMode = chat1.InboxLayoutReselectMode_DEFAULT
	}
	reset()
	for {
		select {
		case reselectMode := <-h.layoutCh:
			if reselectMode == chat1.InboxLayoutReselectMode_FORCE {
				lastReselectMode = reselectMode
			}
			if h.clock.Since(h.lastLayoutFlush) > h.batchDelay || h.testingLayoutForceMode {
				_ = h.flushLayout(ctx, lastReselectMode)
				reset()
			} else {
				shouldFlush = true
			}
		case <-h.clock.After(h.batchDelay):
			if shouldFlush {
				_ = h.flushLayout(ctx, lastReselectMode)
				reset()
			}
		case <-shutdownCh:
			h.Debug(context.Background(), "layoutLoop: shutting down")
			return nil
		}
	}
}

// A new message can't move a pinned row, so compare against the first
// unpinned row to decide whether the order could change.
func (h *UIInboxLoader) isTopUnpinnedSmallTeamInLastLayout(convID chat1.ConversationID) bool {
	h.lastLayoutMu.Lock()
	defer h.lastLayoutMu.Unlock()
	if h.lastLayout == nil {
		return false
	}
	for _, row := range h.lastLayout.SmallTeams {
		if !row.IsPinned {
			return row.ConvID == convID.ConvIDStr()
		}
	}
	return false
}

func (h *UIInboxLoader) setLastLayout(l *chat1.UIInboxLayout) {
	h.lastLayoutMu.Lock()
	defer h.lastLayoutMu.Unlock()
	h.lastLayout = l
}

func (h *UIInboxLoader) UpdateLayout(ctx context.Context, reselectMode chat1.InboxLayoutReselectMode,
	reason string,
) {
	defer h.Trace(ctx, nil, "UpdateLayout: %s", reason)()
	h.queueLayout(ctx, reselectMode)
}

// UpdateShownLayout queues a rebuild only when a layout has been sent to the UI this session, and
// reports whether one will follow. Without a UI showing the inbox there is nothing to correct.
func (h *UIInboxLoader) UpdateShownLayout(ctx context.Context, reselectMode chat1.InboxLayoutReselectMode,
	reason string,
) bool {
	defer h.Trace(ctx, nil, "UpdateShownLayout: %s", reason)()
	h.lastLayoutMu.Lock()
	shown := h.lastLayout != nil
	h.lastLayoutMu.Unlock()
	if !shown {
		h.Debug(ctx, "UpdateShownLayout: skipping, no layout sent this session")
		return false
	}
	return h.queueLayout(ctx, reselectMode)
}

func (h *UIInboxLoader) queueLayout(ctx context.Context, reselectMode chat1.InboxLayoutReselectMode) bool {
	if _, err := h.sessionUID(ctx); err != nil {
		h.Debug(ctx, "queueLayout: rejecting, loader not started for current session")
		return false
	}
	select {
	case h.layoutCh <- reselectMode:
	default:
		// the updates already queued build from the state current when they run
		h.Debug(ctx, "failed to queue layout update, queue full")
	}
	return true
}

func (h *UIInboxLoader) UpdateLayoutFromNewMessage(ctx context.Context, conv types.RemoteConversation) {
	defer h.Trace(ctx, nil, "UpdateLayoutFromNewMessage: %s", conv.ConvIDStr)()
	if h.isTopUnpinnedSmallTeamInLastLayout(conv.GetConvID()) {
		h.Debug(ctx, "UpdateLayoutFromNewMessage: skipping layout, conv top unpinned small team in last layout")
	} else if conv.GetTeamType() == chat1.TeamType_COMPLEX {
		h.Debug(ctx, "UpdateLayoutFromNewMessage: skipping layout, complex team conv")
	} else {
		h.UpdateLayout(ctx, chat1.InboxLayoutReselectMode_DEFAULT, "new message")
	}
}

func (h *UIInboxLoader) UpdateLayoutFromSubteamRename(ctx context.Context, convs []types.RemoteConversation) {
	defer h.Trace(ctx, nil, "UpdateLayoutFromSubteamRename")()
	var bigTeamConvs []chat1.ConversationID
	for _, conv := range convs {
		if conv.GetTeamType() == chat1.TeamType_COMPLEX {
			bigTeamConvs = append(bigTeamConvs, conv.GetConvID())
		}
	}
	if len(bigTeamConvs) > 0 {
		h.queueBigTeamUnbox(bigTeamConvs)
	}
}

func (h *UIInboxLoader) UpdateLayoutFromSmallIncrease(ctx context.Context) {
	defer h.Trace(ctx, nil, "UpdateLayoutFromSmallIncrease")()
	h.smallTeamBound += h.defaultSmallTeamBound
	h.UpdateLayout(ctx, chat1.InboxLayoutReselectMode_DEFAULT, "small increase")
}

func (h *UIInboxLoader) UpdateLayoutFromSmallReset(ctx context.Context) {
	defer h.Trace(ctx, nil, "UpdateLayoutFromSmallReset")()
	h.smallTeamBound = h.defaultSmallTeamBound
	h.UpdateLayout(ctx, chat1.InboxLayoutReselectMode_DEFAULT, "small reset")
}

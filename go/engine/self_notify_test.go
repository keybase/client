// Copyright 2026 Keybase, Inc. All rights reserved. Use of
// this source code is governed by the included BSD license.

package engine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/keybase/client/go/gregor"
	"github.com/keybase/client/go/libkb"
	gregor1 "github.com/keybase/client/go/protocol/gregor1"
	keybase1 "github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

type selfNotifyListener struct {
	libkb.NoopNotifyListener
	sync.Mutex
	userChanged     []keybase1.UID
	trackingChanged []keybase1.UID
}

var _ libkb.NotifyListener = (*selfNotifyListener)(nil)

func (l *selfNotifyListener) UserChanged(uid keybase1.UID) {
	l.Lock()
	defer l.Unlock()
	l.userChanged = append(l.userChanged, uid)
}

func (l *selfNotifyListener) TrackingChanged(uid keybase1.UID, _ libkb.NormalizedUsername) {
	l.Lock()
	defer l.Unlock()
	l.trackingChanged = append(l.trackingChanged, uid)
}

// requireTrackingChanged checks that uid was announced, any number of times,
// and nobody else was.
func (l *selfNotifyListener) requireTrackingChanged(t *testing.T, uid keybase1.UID) {
	t.Helper()
	uids := l.trackingChangedUIDs()
	require.NotEmpty(t, uids)
	for _, u := range uids {
		require.Equal(t, uid, u)
	}
}

func (l *selfNotifyListener) reset() {
	l.Lock()
	defer l.Unlock()
	l.userChanged = nil
	l.trackingChanged = nil
}

func (l *selfNotifyListener) userChangedUIDs() []keybase1.UID {
	l.Lock()
	defer l.Unlock()
	return append([]keybase1.UID(nil), l.userChanged...)
}

func (l *selfNotifyListener) trackingChangedUIDs() []keybase1.UID {
	l.Lock()
	defer l.Unlock()
	return append([]keybase1.UID(nil), l.trackingChanged...)
}

func setupSelfNotifyTest(t *testing.T, name string) (libkb.TestContext, *FakeUser, *selfNotifyListener) {
	tc := SetupEngineTest(t, name)
	tc.G.SetService()
	fu := CreateAndSignupFakeUser(tc, "snot")
	listener := &selfNotifyListener{}
	tc.G.NotifyRouter.AddListener(listener)
	return tc, fu, listener
}

func TestProfileEditSendsUserChanged(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "pe_notify")
	defer tc.Cleanup()

	eng := NewProfileEdit(tc.G, keybase1.ProfileEditArg{Bio: "bio", FullName: "Test User", Location: "Earth"})
	require.NoError(t, RunEngine2(NewMetaContextForTest(tc), eng))
	require.Contains(t, listener.userChangedUIDs(), fu.UID())
}

func TestProveSendsUserChanged(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "prove_notify")
	defer tc.Cleanup()

	_, _, err := proveRooter(tc.G, fu, libkb.KeybaseSignatureV2)
	require.NoError(t, err)
	require.Contains(t, listener.userChangedUIDs(), fu.UID())
}

// The proof link is posted before the remote check fails, so the profile
// changed even though the engine returns an error.
func TestProveFailingCheckSendsUserChanged(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "prove_fail_notify")
	defer tc.Cleanup()

	_, err := proveRooterFail(tc.G, fu, libkb.KeybaseSignatureV2)
	require.Error(t, err)
	require.Contains(t, listener.userChangedUIDs(), fu.UID())
}

func TestRevokeSigsSendsUserChanged(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "revoke_sigs_notify")
	defer tc.Cleanup()

	_, sigID, err := proveRooter(tc.G, fu, libkb.KeybaseSignatureV2)
	require.NoError(t, err)
	listener.reset()

	uis := libkb.UIs{LogUI: tc.G.UI.GetLogUI(), SecretUI: fu.NewSecretUI()}
	eng := NewRevokeSigsEngine(tc.G, []string{sigID.String()})
	require.NoError(t, RunEngine2(NewMetaContextForTest(tc).WithUIs(uis), eng))
	require.Contains(t, listener.userChangedUIDs(), fu.UID())
}

func TestCryptocurrencySendsUserChanged(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "crypto_notify")
	defer tc.Cleanup()

	sv := keybase1.SigVersion(libkb.KeybaseSignatureV2)
	uis := libkb.UIs{LogUI: tc.G.UI.GetLogUI(), SecretUI: fu.NewSecretUI()}
	eng := NewCryptocurrencyEngine(tc.G, keybase1.RegisterAddressArg{Address: firstAddress, WantedFamily: "bitcoin", SigVersion: &sv})
	require.NoError(t, RunEngine2(NewMetaContextForTest(tc).WithUIs(uis), eng))
	require.Contains(t, listener.userChangedUIDs(), fu.UID())
}

// A follow or unfollow tells clients about the user followed, not about the
// follower. The self load that finds the new link may repeat the notice.
func TestFollowSendsTrackingChangedForThem(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "follow_notify")
	defer tc.Cleanup()

	alice, err := libkb.LoadUser(libkb.NewLoadUserByNameArg(tc.G, "t_alice"))
	require.NoError(t, err)

	trackAlice(tc, fu, libkb.KeybaseSignatureV2)
	_, err = libkb.LoadMe(libkb.NewLoadUserArg(tc.G).WithForcePoll(true))
	require.NoError(t, err)
	listener.requireTrackingChanged(t, alice.GetUID())

	listener.reset()
	untrackAlice(tc, fu, libkb.KeybaseSignatureV2)
	_, err = libkb.LoadMe(libkb.NewLoadUserArg(tc.G).WithForcePoll(true))
	require.NoError(t, err)
	listener.requireTrackingChanged(t, alice.GetUID())
}

// An ignore is announced so open views of the user reload.
func TestIgnoreSendsTrackingChanged(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "ignore_notify")
	defer tc.Cleanup()

	alice, err := libkb.LoadUser(libkb.NewLoadUserByNameArg(tc.G, "t_alice"))
	require.NoError(t, err)

	sv := keybase1.SigVersion(libkb.KeybaseSignatureV2)
	_, _, err = runTrackWithOptions(tc, fu, "t_alice", keybase1.TrackOptions{BypassConfirm: true, ExpiringLocal: true, SigVersion: &sv}, fu.NewSecretUI(), false)
	require.NoError(t, err)
	listener.requireTrackingChanged(t, alice.GetUID())
}

// followsThemRemotely, which sets the ignore notice's follow state, tracks the
// server's follow link as it is added and removed.
func TestTrackTokenFollowsThemRemotely(t *testing.T) {
	tc, fu, _ := setupSelfNotifyTest(t, "follows_remotely")
	defer tc.Cleanup()

	alice, err := libkb.LoadUser(libkb.NewLoadUserByNameArg(tc.G, "t_alice"))
	require.NoError(t, err)
	follows := func() bool {
		me, err := libkb.LoadMe(libkb.NewLoadUserArg(tc.G).WithForcePoll(true))
		require.NoError(t, err)
		e := &TrackToken{arg: &TrackTokenArg{Me: me}, them: alice}
		return e.followsThemRemotely()
	}

	require.False(t, follows())
	trackAlice(tc, fu, libkb.KeybaseSignatureV2)
	require.True(t, follows())
	untrackAlice(tc, fu, libkb.KeybaseSignatureV2)
	require.False(t, follows())
}

type failingDismissGregorState struct {
	libkb.FakeGregorState
}

func (f *failingDismissGregorState) DismissItem(context.Context, gregor1.IncomingInterface, gregor.MsgID) error {
	return errors.New("gregor not connected")
}

// A follow the server took is announced even when a later step fails.
func TestFollowAnnouncedWhenGregorDismissFails(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "follow_dismiss_fails")
	defer tc.Cleanup()
	tc.G.GregorState = &failingDismissGregorState{}

	alice, err := libkb.LoadUser(libkb.NewLoadUserByNameArg(tc.G, "t_alice"))
	require.NoError(t, err)

	idUI := &FakeIdentifyUI{}
	uis := libkb.UIs{LogUI: tc.G.UI.GetLogUI(), IdentifyUI: idUI, SecretUI: fu.NewSecretUI()}
	m := NewMetaContextForTest(tc).WithUIs(uis)
	ieng := NewResolveThenIdentify2(tc.G, &keybase1.Identify2Arg{
		UserAssertion:    "t_alice",
		NeedProofSet:     true,
		IdentifyBehavior: keybase1.TLFIdentifyBehavior_CLI,
	})
	ieng.SetResponsibleGregorItem(&gregor1.ItemAndMetadata{Md_: &gregor1.Metadata{MsgID_: gregor1.MsgID("follow_item")}})
	require.NoError(t, RunEngine2(m, ieng))

	sv := keybase1.SigVersion(libkb.KeybaseSignatureV2)
	teng := NewTrackToken(tc.G, &TrackTokenArg{Token: idUI.Token, Options: keybase1.TrackOptions{BypassConfirm: true, SigVersion: &sv}})
	require.Error(t, RunEngine2(m, teng))
	listener.requireTrackingChanged(t, alice.GetUID())
	assertTracking(tc, "t_alice")
}

// merkleDownAfterFollowAPI fails Merkle path lookups once the server has taken
// a follow or unfollow.
type merkleDownAfterFollowAPI struct {
	libkb.API
	posted atomic.Bool
}

func (a *merkleDownAfterFollowAPI) Post(m libkb.MetaContext, arg libkb.APIArg) (*libkb.APIRes, error) {
	res, err := a.API.Post(m, arg)
	if err == nil && arg.Endpoint == "follow" {
		a.posted.Store(true)
	}
	return res, err
}

func (a *merkleDownAfterFollowAPI) Get(m libkb.MetaContext, arg libkb.APIArg) (*libkb.APIRes, error) {
	if a.posted.Load() && arg.Endpoint == "merkle/path" {
		return nil, errors.New("merkle path unavailable")
	}
	return a.API.Get(m, arg)
}

// A follow or unfollow the server took is announced even when the Merkle check
// after it fails.
func TestFollowAnnouncedWhenMerkleCheckFails(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "follow_merkle_fails")
	defer tc.Cleanup()

	alice, err := libkb.LoadUser(libkb.NewLoadUserByNameArg(tc.G, "t_alice"))
	require.NoError(t, err)

	realAPI := tc.G.API
	tc.G.API = &merkleDownAfterFollowAPI{API: realAPI}
	sv := keybase1.SigVersion(libkb.KeybaseSignatureV2)
	_, _, err = runTrackWithOptions(tc, fu, "t_alice", keybase1.TrackOptions{BypassConfirm: true, SigVersion: &sv}, fu.NewSecretUI(), false)
	require.Error(t, err)
	listener.requireTrackingChanged(t, alice.GetUID())

	tc.G.API = realAPI
	_, err = libkb.LoadMe(libkb.NewLoadUserArg(tc.G).WithForcePoll(true))
	require.NoError(t, err)
	listener.reset()

	tc.G.API = &merkleDownAfterFollowAPI{API: realAPI}
	require.Error(t, runUntrack(tc, fu, "t_alice", libkb.KeybaseSignatureV2))
	listener.requireTrackingChanged(t, alice.GetUID())
}

// lostResponseAPI lets the server take a post to endpoint and then fails the
// call, as when the response is lost on the way back.
type lostResponseAPI struct {
	libkb.API
	endpoint string
}

func (a *lostResponseAPI) Post(m libkb.MetaContext, arg libkb.APIArg) (*libkb.APIRes, error) {
	res, err := a.API.Post(m, arg)
	if err == nil && arg.Endpoint == a.endpoint {
		return nil, errors.New("response lost")
	}
	return res, err
}

func loseResponsesFrom(tc libkb.TestContext, endpoint string) {
	tc.G.API = &lostResponseAPI{API: tc.G.API, endpoint: endpoint}
}

// The server may hold the link, so both users' caches go, but the engine does
// not announce a follow it does not know happened. The next self load that
// finds the link does.
func TestFollowWithLostResponseIsAnnouncedByTheNextSelfLoad(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "follow_lost_notify")
	defer tc.Cleanup()

	alice, err := libkb.LoadUser(libkb.NewLoadUserByNameArg(tc.G, "t_alice"))
	require.NoError(t, err)

	loseResponsesFrom(tc, "follow")
	sv := keybase1.SigVersion(libkb.KeybaseSignatureV2)
	_, _, err = runTrackWithOptions(tc, fu, "t_alice", keybase1.TrackOptions{BypassConfirm: true, SigVersion: &sv}, fu.NewSecretUI(), false)
	require.Error(t, err)
	require.Empty(t, listener.trackingChangedUIDs())
	require.Contains(t, listener.userChangedUIDs(), fu.UID())
	require.Contains(t, listener.userChangedUIDs(), alice.GetUID())

	_, err = libkb.LoadMe(libkb.NewLoadUserArg(tc.G).WithForcePoll(true))
	require.NoError(t, err)
	listener.requireTrackingChanged(t, alice.GetUID())
}

func TestUnfollowWithLostResponseIsAnnouncedByTheNextSelfLoad(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "unfollow_lost_notify")
	defer tc.Cleanup()

	alice, err := libkb.LoadUser(libkb.NewLoadUserByNameArg(tc.G, "t_alice"))
	require.NoError(t, err)
	trackAlice(tc, fu, libkb.KeybaseSignatureV2)
	// announces the follow link now, if no load has yet
	_, err = libkb.LoadMe(libkb.NewLoadUserArg(tc.G).WithForcePoll(true))
	require.NoError(t, err)
	listener.reset()

	loseResponsesFrom(tc, "follow")
	require.Error(t, runUntrack(tc, fu, "t_alice", libkb.KeybaseSignatureV2))
	require.Empty(t, listener.trackingChangedUIDs())
	require.Contains(t, listener.userChangedUIDs(), fu.UID())
	require.Contains(t, listener.userChangedUIDs(), alice.GetUID())

	_, err = libkb.LoadMe(libkb.NewLoadUserArg(tc.G).WithForcePoll(true))
	require.NoError(t, err)
	listener.requireTrackingChanged(t, alice.GetUID())
}

func TestProveWithLostResponseSendsUserChanged(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "prove_lost_notify")
	defer tc.Cleanup()

	loseResponsesFrom(tc, "sig/post")
	_, _, err := proveRooter(tc.G, fu, libkb.KeybaseSignatureV2)
	require.Error(t, err)
	require.Contains(t, listener.userChangedUIDs(), fu.UID())
}

func TestCryptocurrencyWithLostResponseSendsUserChanged(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "crypto_lost_notify")
	defer tc.Cleanup()

	loseResponsesFrom(tc, "sig/post")
	sv := keybase1.SigVersion(libkb.KeybaseSignatureV2)
	uis := libkb.UIs{LogUI: tc.G.UI.GetLogUI(), SecretUI: fu.NewSecretUI()}
	eng := NewCryptocurrencyEngine(tc.G, keybase1.RegisterAddressArg{Address: firstAddress, WantedFamily: "bitcoin", SigVersion: &sv})
	require.Error(t, RunEngine2(NewMetaContextForTest(tc).WithUIs(uis), eng))
	require.Contains(t, listener.userChangedUIDs(), fu.UID())
}

func TestRevokeSigsWithLostResponseSendsUserChanged(t *testing.T) {
	tc, fu, listener := setupSelfNotifyTest(t, "revoke_lost_notify")
	defer tc.Cleanup()

	_, sigID, err := proveRooter(tc.G, fu, libkb.KeybaseSignatureV2)
	require.NoError(t, err)
	listener.reset()

	loseResponsesFrom(tc, "sig/revoke")
	uis := libkb.UIs{LogUI: tc.G.UI.GetLogUI(), SecretUI: fu.NewSecretUI()}
	eng := NewRevokeSigsEngine(tc.G, []string{sigID.String()})
	require.Error(t, RunEngine2(NewMetaContextForTest(tc).WithUIs(uis), eng))
	require.Contains(t, listener.userChangedUIDs(), fu.UID())
}

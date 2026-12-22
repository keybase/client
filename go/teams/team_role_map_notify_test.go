package teams

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

// roleMapAPI stands in for the API server's team/for_user endpoint.
type roleMapAPI struct {
	libkb.API
	res keybase1.TeamRoleMapAndVersion
	err error
}

func (a *roleMapAPI) GetDecode(_ libkb.MetaContext, _ libkb.APIArg, w libkb.APIResponseWrapper) error {
	if a.err != nil {
		return a.err
	}
	body, err := json.Marshal(map[string]any{
		"status":            map[string]any{"code": libkb.SCOk},
		"teams":             a.res.Teams,
		"user_team_version": a.res.Version,
	})
	if err != nil {
		return err
	}
	return json.Unmarshal(body, w)
}

// rolesListener records teamChanged (roles).
type rolesListener struct {
	libkb.NoopNotifyListener
	entered chan keybase1.TeamID
}

func (l *rolesListener) TeamChanged(teamID keybase1.TeamID, kinds keybase1.TeamChangedKinds) {
	if !kinds.Roles {
		return
	}
	l.entered <- teamID
}

// requireOnly takes the one notice sent so far, for this team.
func (l *rolesListener) requireOnly(t *testing.T, teamID keybase1.TeamID) {
	require.Len(t, l.entered, 1)
	require.Equal(t, teamID, <-l.entered)
}

func setupRoleMapNotifyTest(t *testing.T) (libkb.TestContext, *rolesListener) {
	tc := libkb.SetupTest(t, "TeamRoleMapNotify", 1)
	tc.G.SetService()
	deviceID, err := libkb.NewDeviceID()
	require.NoError(t, err)
	sigKey, err := libkb.GenerateNaclSigningKeyPair()
	require.NoError(t, err)
	encKey, err := libkb.GenerateNaclDHKeyPair()
	require.NoError(t, err)
	require.NoError(t, tc.G.ActiveDevice.Set(libkb.NewMetaContextForTest(tc),
		keybase1.UserVersion{Uid: libkb.UsernameToUID("testuser"), EldestSeqno: 1}, deviceID, sigKey, encKey,
		"testuser-mac", 0, libkb.KeychainModeNone))
	listener := &rolesListener{entered: make(chan keybase1.TeamID, 10)}
	tc.G.NotifyRouter.AddListener(listener)
	return tc, listener
}

var (
	roleMapTeamA = keybase1.TeamID("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa24")
	roleMapTeamB = keybase1.TeamID("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb24")
)

func roleMapV(version keybase1.UserTeamVersion, a keybase1.TeamRole) keybase1.TeamRoleMapAndVersion {
	return keybase1.TeamRoleMapAndVersion{
		Version: version,
		Teams: map[keybase1.TeamID]keybase1.TeamRolePair{
			roleMapTeamA: {Role: a},
			roleMapTeamB: {Role: keybase1.TeamRole_READER},
		},
	}
}

// After a restart the in-memory map is empty; a role change between the map on
// disk and the server's is still announced.
func TestTeamRoleMapNotifiesChangesSinceTheStoredMap(t *testing.T) {
	tc, listener := setupRoleMapNotifyTest(t)
	defer tc.Cleanup()
	mctx := libkb.NewMetaContextForTest(tc)

	tc.G.API = &roleMapAPI{res: roleMapV(1, keybase1.TeamRole_WRITER)}
	_, err := NewTeamRoleMapManager().Get(mctx, false)
	require.NoError(t, err)

	restarted := NewTeamRoleMapManager()
	tc.G.API = &roleMapAPI{res: roleMapV(2, keybase1.TeamRole_ADMIN)}
	require.NoError(t, restarted.Update(mctx, 2))
	listener.requireOnly(t, roleMapTeamA)
}

// The update for a new version can fail to load the map; the Get that then loads
// it announces the changes.
func TestTeamRoleMapGetNotifiesChangesAfterAFailedUpdate(t *testing.T) {
	tc, listener := setupRoleMapNotifyTest(t)
	defer tc.Cleanup()
	mctx := libkb.NewMetaContextForTest(tc)

	manager := NewTeamRoleMapManager()
	tc.G.API = &roleMapAPI{res: roleMapV(1, keybase1.TeamRole_WRITER)}
	_, err := manager.Get(mctx, false)
	require.NoError(t, err)

	tc.G.API = &roleMapAPI{err: errors.New("offline")}
	require.Error(t, manager.Update(mctx, 2))
	require.Empty(t, listener.entered)

	tc.G.API = &roleMapAPI{res: roleMapV(2, keybase1.TeamRole_ADMIN)}
	_, err = manager.Get(mctx, false)
	require.NoError(t, err)
	listener.requireOnly(t, roleMapTeamA)

	_, err = manager.Get(mctx, false)
	require.NoError(t, err)
	require.Empty(t, listener.entered)
}

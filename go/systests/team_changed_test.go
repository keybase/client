package systests

import (
	"slices"
	"testing"
	"time"

	"github.com/keybase/client/go/libkb"
	keybase1 "github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

// teamChangedRecorder keeps the teamChanged notices a user's service sends until
// a wait takes them.
type teamChangedRecorder struct {
	libkb.NoopNotifyListener
	ch   chan keybase1.TeamChangedArg
	seen []keybase1.TeamChangedArg
}

func recordTeamChanged(u *userPlusDevice) *teamChangedRecorder {
	r := &teamChangedRecorder{ch: make(chan keybase1.TeamChangedArg, 100)}
	u.tc.G.NotifyRouter.AddListener(r)
	return r
}

func (r *teamChangedRecorder) TeamChanged(teamID keybase1.TeamID, kinds keybase1.TeamChangedKinds) {
	select {
	case r.ch <- keybase1.TeamChangedArg{TeamID: teamID, Kinds: kinds}:
	default:
	}
}

type hasKind func(keybase1.TeamChangedKinds) bool

func membershipKind(k keybase1.TeamChangedKinds) bool     { return k.Membership }
func rolesKind(k keybase1.TeamChangedKinds) bool          { return k.Roles }
func renamedKind(k keybase1.TeamChangedKinds) bool        { return k.Renamed }
func settingsKind(k keybase1.TeamChangedKinds) bool       { return k.Settings }
func memberCountKind(k keybase1.TeamChangedKinds) bool    { return k.MemberCount }
func exitedKind(k keybase1.TeamChangedKinds) bool         { return k.Exited }
func deletedKind(k keybase1.TeamChangedKinds) bool        { return k.Deleted }
func roleMapKind(k keybase1.TeamChangedKinds) bool        { return k.RoleMap }
func memberShowcaseKind(k keybase1.TeamChangedKinds) bool { return k.MemberShowcase }

// waitForTeam takes a notice of this kind for this team; teamID is empty for the
// kinds that are not about one team.
func (r *teamChangedRecorder) waitForTeam(t *testing.T, what string, teamID keybase1.TeamID, kind hasKind) {
	r.wait(t, what, func(arg keybase1.TeamChangedArg) bool { return arg.TeamID == teamID && kind(arg.Kinds) })
}

// waitFor takes a notice of this kind for any team.
func (r *teamChangedRecorder) waitFor(t *testing.T, what string, kind hasKind) {
	r.wait(t, what, func(arg keybase1.TeamChangedArg) bool { return kind(arg.Kinds) })
}

// wait takes the first notice that matches and leaves the others for later
// waits, so notices can come in any order.
func (r *teamChangedRecorder) wait(t *testing.T, what string, match func(keybase1.TeamChangedArg) bool) {
	timeout := time.After(20 * time.Second)
	for {
		if i := slices.IndexFunc(r.seen, match); i >= 0 {
			r.seen = slices.Delete(r.seen, i, i+1)
			return
		}
		select {
		case arg := <-r.ch:
			r.seen = append(r.seen, arg)
		case <-timeout:
			require.FailNow(t, "no teamChanged for "+what)
		}
	}
}

func TestTeamChangedKinds(t *testing.T) {
	tt := newTeamTester(t)
	defer tt.cleanup()

	ann := tt.addUser("ann")
	bob := tt.addUser("bob")
	teamID, teamName := ann.createTeam2()

	bobRec := recordTeamChanged(bob)
	// a loaded role map, so the next one has something to compare against
	_, err := bob.tc.G.GetTeamRoleMapManager().Get(bob.MetaContext(), false)
	require.NoError(t, err)

	ann.addTeamMember(teamName.String(), bob.username, keybase1.TeamRole_ADMIN)
	bobRec.waitForTeam(t, "membership after add", teamID, membershipKind)
	bobRec.waitForTeam(t, "role map after add", "", roleMapKind)
	bobRec.waitForTeam(t, "roles after add", teamID, rolesKind)

	ann.removeTeamMember(teamName.String(), bob.username)
	bobRec.waitForTeam(t, "exit after removal", teamID, exitedKind)
}

package fpreader

import (
	"testing"
	"time"

	"github.com/keybase/client/go/kbfs/tlf"
	"github.com/stretchr/testify/require"
)

func TestRevisionFetchesHead(t *testing.T) {
	saved := mdServers
	mdServers = []string{"127.0.0.1:1"}
	t.Cleanup(func() { mdServers = saved })
	fs := teamFolder(t, tlf.FakeID(1, tlf.SingleTeam))
	fs.rootAt, fs.rootRev = time.Now(), 7
	loading, err := newFolderState(Folder{Path: "/keybase/team/u"}, nil)
	require.NoError(t, err)
	_, err = Revision("/keybase/team/t")
	require.ErrorContains(t, err, "not configured")

	r.mu.Lock()
	r.bundle, r.folders = &Bundle{}, []*folderState{fs, loading}
	r.mu.Unlock()
	t.Cleanup(Reset)

	for _, p := range []string{"/keybase/team/t", "/keybase/team/t/a/b"} {
		// The cached head isn't used: the fetch reaches the (absent) server.
		fs.rootAt = time.Now()
		_, err := Revision(p)
		require.ErrorContains(t, err, "connection refused")
	}
	_, err = Revision("/keybase/team/u")
	require.ErrorContains(t, err, "still loading")
	for _, p := range []string{"/keybase/team", "/keybase/team/tt", "/keybase/team/x"} {
		_, err = Revision(p)
		require.ErrorContains(t, err, "does not exist")
	}
}

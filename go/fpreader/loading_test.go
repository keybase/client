package fpreader

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLoadingFolderIsListedButNotOpened(t *testing.T) {
	fs, err := newFolderState(Folder{Path: "/keybase/private/a"}, nil)
	require.NoError(t, err)
	r.mu.Lock()
	r.bundle, r.folders = &Bundle{}, []*folderState{fs}
	r.mu.Unlock()
	t.Cleanup(Reset)

	items, err := list("/keybase/private")
	require.NoError(t, err)
	require.Equal(t, []item{{Name: "a", IsDir: true}}, items)

	_, err = list("/keybase/private/a")
	require.ErrorContains(t, err, "still loading")
	_, err = list("/keybase/private/a/b")
	require.ErrorContains(t, err, "still loading")
}

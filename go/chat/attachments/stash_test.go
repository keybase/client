package attachments

import (
	"fmt"
	"sync"
	"testing"

	"github.com/keybase/client/go/protocol/chat1"
	"github.com/stretchr/testify/require"
)

// Every S3Store has its own FileStash, and they all share one stash file in
// the runtime dir, so stashes on the same dir must not lose each other's
// writes.
func TestFileStashSharedFile(t *testing.T) {
	dir := t.TempDir()
	stashes := []*FileStash{NewFileStash(dir), NewFileStash(dir)}
	key := NewStashKey(chat1.OutboxID{1}, false)
	require.NoError(t, stashes[0].Start(key, AttachmentInfo{ObjectKey: "obj"}))

	const parts = 40
	var wg sync.WaitGroup
	for i := range parts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := stashes[i%2].RecordPart(key, i, fmt.Sprintf("hash%d", i)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	info, found, err := stashes[1].Lookup(key)
	require.NoError(t, err)
	require.True(t, found)
	require.Len(t, info.Parts, parts)
}

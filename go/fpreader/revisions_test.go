package fpreader

import (
	"path/filepath"
	"testing"

	"github.com/keybase/client/go/kbfs/kbfsmd"
	"github.com/keybase/client/go/kbfs/tlf"
)

func TestRevisionsRoundTrip(t *testing.T) {
	id, err := tlf.ParseID("b6a7cdec13d4e9d7f6c0d0d3aba3e826")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "revisions.json")
	if err := saveRevisions(path, map[tlf.ID]kbfsmd.Revision{id: 3124}); err != nil {
		t.Fatal(err)
	}
	if got := loadRevisions(path)[id]; got != 3124 {
		t.Fatalf("got revision %d, want 3124", got)
	}
	if got := loadRevisions(filepath.Join(t.TempDir(), "missing.json")); len(got) != 0 {
		t.Fatalf("missing file gave %v", got)
	}
}

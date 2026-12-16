package keybase

import (
	"os"
	"path/filepath"
	"testing"
)

// SPIKE: go test ./bind -run TestFPSpike with FP_SHARED_HOME set to the
// simulator's group.keybase container while the app is in the foreground.
func TestFPSpike(t *testing.T) {
	home := os.Getenv("FP_SHARED_HOME")
	if home == "" {
		t.Skip("FP_SHARED_HOME not set")
	}
	for _, p := range []string{"/keybase", "/keybase/private", os.Getenv("FP_DIR")} {
		res, err := FPList(home, p)
		t.Logf("list %s: err=%v %.400s", p, err, res)
	}
	if f := os.Getenv("FP_FILE"); f != "" {
		dest := filepath.Join(home, "Library/Caches/fileprovider/spike-"+filepath.Base(f))
		err := FPDownload(home, f, dest)
		st, serr := os.Stat(dest)
		t.Logf("download %s: err=%v stat=%v %v", f, err, st != nil && serr == nil, func() int64 {
			if st != nil {
				return st.Size()
			}
			return -1
		}())
	}
}

// Package fpreader is a SPIKE: a small, read-only KBFS client for the iOS
// File Provider extension, which the system kills above 20 MB. It reads
// team-keyed folders with keys the app has already verified (see Bundle),
// and must not import libkbfs or start any part of the service.
package fpreader

import (
	"crypto/sha256"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"github.com/keybase/client/go/kbfs/kbfscodec"
)

func init() {
	// Collect well before the extension's 20 MB limit.
	debug.SetMemoryLimit(8 << 20)
}

var codecHandle = kbfscodec.NewMsgpack()

var (
	logMu   sync.Mutex
	logFile *os.File
)

// SetLogFile appends this package's log lines to path.
func SetLogFile(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	logMu.Lock()
	defer logMu.Unlock()
	if logFile != nil {
		_ = logFile.Close()
	}
	logFile = f
	return nil
}

func logf(format string, args ...any) {
	logMu.Lock()
	defer logMu.Unlock()
	if logFile == nil {
		return
	}
	fmt.Fprintf(logFile, "%s %s\n", time.Now().UTC().Format("15:04:05.000"), fmt.Sprintf(format, args...))
}

// quietLog drops the RPC library's logging.
type quietLog struct{}

func (quietLog) Error(string, ...any)   {}
func (quietLog) Warning(string, ...any) {}
func (quietLog) Info(string, ...any)    {}
func (quietLog) Debug(string, ...any)   {}
func (quietLog) Profile(string, ...any) {}

// MemStats reports the Go heap and runtime footprint.
func MemStats() string {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return fmt.Sprintf("heapAlloc=%dKB heapSys=%dKB sys=%dKB goroutines=%d",
		m.HeapAlloc/1024, m.HeapSys/1024, m.Sys/1024, runtime.NumGoroutine())
}

// SelfTest lists the user's own private folder and downloads the first small
// file in it to dir, logging the time and memory of each step.
func SelfTest(dir string) error {
	r.mu.Lock()
	var path string
	if r.bundle != nil {
		path = "/keybase/private/" + r.bundle.Username
	}
	r.mu.Unlock()
	if path == "" {
		return fmt.Errorf("fpreader: no folders configured")
	}
	start := time.Now()
	items, err := list(path)
	logf("SELFTEST list %s: %d items err=%v in %v; %s", path, len(items), err,
		time.Since(start).Round(time.Millisecond), MemStats())
	if err != nil {
		return plainErr(err)
	}
	read := 0
	for _, it := range items {
		// One small file and one bigger one, which spans several blocks.
		small := it.Size > 0 && it.Size < 64<<10
		big := it.Size >= 64<<10 && it.Size <= 4<<20
		wantSmall := small && read&1 == 0
		wantBig := big && read&2 == 0
		if it.IsDir || (!wantSmall && !wantBig) {
			continue
		}
		if small {
			read |= 1
		} else {
			read |= 2
		}
		start = time.Now()
		dest := dir + "/selftest-" + it.Name
		err = Download(path+"/"+it.Name, dest)
		sum := ""
		if b, rerr := os.ReadFile(dest); rerr == nil {
			sum = fmt.Sprintf("%x", sha256.Sum256(b))
		}
		logf("SELFTEST read %q (%d bytes): err=%v sha256=%s in %v; %s", it.Name, it.Size, err, sum,
			time.Since(start).Round(time.Millisecond), MemStats())
		if err != nil || read == 3 {
			return err
		}
	}
	logf("SELFTEST done in %s", path)
	return nil
}

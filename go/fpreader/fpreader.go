// Package fpreader is a small, read-only KBFS client for the iOS
// File Provider extension, which the system kills above 20 MB. It reads
// team-keyed folders with keys the app has already verified (see Bundle),
// and must not import libkbfs or start any part of the service.
package fpreader

import (
	"fmt"
	"os"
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

// truncateLog empties the log, on logout.
func truncateLog() {
	logMu.Lock()
	defer logMu.Unlock()
	if logFile != nil {
		_ = logFile.Truncate(0)
	}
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

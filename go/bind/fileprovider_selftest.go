// SPIKE: memory measurement for the File Provider extension. The simulator
// never kills the extension, so the sampler can stand in for the device's
// memory limit, and the self test exercises start, list and read without the
// Files app.

package keybase

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

var fpPeakHeapKB atomic.Uint64

// fpMemSampler samples the Go heap every 50ms, logs every 250ms and keeps the
// peak. If Library/Caches/fp-memlimit-kb in sharedHome holds a number, the process exits once
// the live heap passes it, as the device's memory limit would.
func fpMemSampler(sharedHome string) {
	var limitKB uint64
	if b, err := os.ReadFile(filepath.Join(sharedHome, "Library", "Caches", "fp-memlimit-kb")); err == nil {
		limitKB, _ = strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	}
	log("fileprovider: mem sampler start, emulated heap limit=%dKB", limitKB)
	var m runtime.MemStats
	for i := 0; ; i++ {
		runtime.ReadMemStats(&m)
		kb := m.HeapAlloc / 1024
		for {
			p := fpPeakHeapKB.Load()
			if kb <= p || fpPeakHeapKB.CompareAndSwap(p, kb) {
				break
			}
		}
		if limitKB > 0 && kb > limitKB {
			log("fileprovider: EMULATED KILL heapAlloc=%dKB > %dKB", kb, limitKB)
			os.Exit(3)
		}
		if i%5 == 0 {
			log("fileprovider: mem heapAlloc=%dKB peak=%dKB sys=%dKB goroutines=%d",
				kb, fpPeakHeapKB.Load(), m.Sys/1024, runtime.NumGoroutine())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func fpPhase(dir, name string, start time.Time) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	log("fileprovider: PHASE %s at %v: heapAlloc=%dKB peakSoFar=%dKB", name,
		time.Since(start).Round(time.Millisecond), m.HeapAlloc/1024, fpPeakHeapKB.Load())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.Create(filepath.Join(dir, "heap-"+name+".pprof"))
	if err != nil {
		return
	}
	defer f.Close()
	_ = pprof.Lookup("heap").WriteTo(f, 0)
}

// FPSelfTest starts the extension's Go side, lists the user's private folder
// and reads one small file, writing a heap profile after each step into
// homeDir/profiles. It runs only when Library/Caches/fp-selftest exists in sharedHome.
func FPSelfTest(homeDir, sharedHome, logFile string) error {
	return plainErr(fpSelfTest(homeDir, sharedHome, logFile))
}

func fpSelfTest(homeDir, sharedHome, logFile string) error {
	if _, err := os.Stat(filepath.Join(sharedHome, "Library", "Caches", "fp-selftest")); err != nil {
		return nil
	}
	// The system can run two extension processes at once; only one tests.
	lock, err := os.OpenFile(filepath.Join(homeDir, "selftest.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		log("fileprovider: SELFTEST skipped, another process holds the lock")
		return nil
	}
	start := time.Now()
	dir := filepath.Join(homeDir, "profiles")
	if err := FPStart(homeDir, sharedHome, logFile); err != nil {
		log("fileprovider: SELFTEST start failed: %v", err)
		return err
	}
	fpPhase(dir, "after-start", start)
	user := kbCtx.Env.GetUsername().String()
	folder := "/keybase/private/" + user
	res, err := fpList(sharedHome, folder)
	if err != nil {
		log("fileprovider: SELFTEST list failed: %v", err)
		return err
	}
	var items []fpItem
	_ = json.Unmarshal([]byte(res), &items)
	fpPhase(dir, "after-list", start)
	for _, it := range items {
		if it.IsDir || it.Size <= 0 || it.Size > 1<<20 {
			continue
		}
		dest := filepath.Join(homeDir, "selftest-download")
		_ = os.Remove(dest)
		err = fpDownload(sharedHome, folder+"/"+it.Name, dest)
		log("fileprovider: SELFTEST read %q (%d bytes): err=%v", it.Name, it.Size, err)
		break
	}
	fpPhase(dir, "after-read", start)
	log("fileprovider: SELFTEST done: %d entries, peak heapAlloc=%dKB, total %v",
		len(items), fpPeakHeapKB.Load(), time.Since(start).Round(time.Millisecond))
	return nil
}

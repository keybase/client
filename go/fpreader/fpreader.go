// Package fpreader is a SPIKE: a small, read-only KBFS client for the iOS
// File Provider extension, which the system kills above 20 MB. It must not
// import libkb or libkbfs.
package fpreader

import (
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"

	"github.com/keybase/client/go/kbfs/kbfscodec"
)

func init() {
	// Collect well before the extension's 20 MB limit.
	debug.SetMemoryLimit(8 << 20)
}

var codec = kbfscodec.NewMsgpack()

// MemStats reports the Go heap and runtime footprint.
func MemStats() string {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return fmt.Sprintf("heapAlloc=%dKB heapSys=%dKB sys=%dKB goroutines=%d",
		m.HeapAlloc/1024, m.HeapSys/1024, m.Sys/1024, runtime.NumGoroutine())
}

// CodecRoundTrip encodes and decodes a value, to measure the codec's cost.
func CodecRoundTrip() (string, error) {
	b, err := codec.Encode(map[string]int{"a": 1})
	if err != nil {
		return "", err
	}
	var out map[string]int
	if err := codec.Decode(b, &out); err != nil {
		return "", err
	}
	return fmt.Sprint(out), nil
}

var errNotImplemented = errors.New("fpreader: not implemented")

// List returns the children of a /keybase/... directory as a JSON array of
// {name,isDir,size,mtimeMs}.
func List(sharedHome, path string) (string, error) { return "", errNotImplemented }

// Stat returns one /keybase/... entry as JSON.
func Stat(sharedHome, path string) (string, error) { return "", errNotImplemented }

// Download writes a /keybase/... file to localPath.
func Download(sharedHome, path, localPath string) error { return errNotImplemented }

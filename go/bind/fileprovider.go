// SPIKE: iOS File Provider extension support. The app process serves its
// service RPCs on an authenticated localhost listener; the extension process
// loads this same framework and uses the FP* functions as a thin client.

package keybase

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/keybase/go-framed-msgpack-rpc/rpc"
)

const fpEndpointFile = "fileprovider-endpoint.json"

type fpEndpoint struct {
	Port  int    `json:"port"`
	Token string `json:"token"`
}

// tokenListener drops any connection whose first line is not the token.
type tokenListener struct {
	net.Listener
	token string
}

func (l tokenListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		// Read byte by byte so nothing after the newline is buffered away
		// from the RPC transport.
		var line []byte
		buf := make([]byte, 1)
		for len(line) < 128 {
			if _, err := c.Read(buf); err != nil || buf[0] == '\n' {
				break
			}
			line = append(line, buf[0])
		}
		_ = c.SetReadDeadline(time.Time{})
		if subtle.ConstantTimeCompare(line, []byte(l.token)) == 1 {
			return c, nil
		}
		log("fileprovider: rejected connection from %s", c.RemoteAddr())
		_ = c.Close()
	}
}

func startFileProviderListener(sharedHome string) {
	if sharedHome == "" {
		return
	}
	tok := make([]byte, 32)
	if _, err := rand.Read(tok); err != nil {
		log("fileprovider: token: %v", err)
		return
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log("fileprovider: listen: %v", err)
		return
	}
	ep := fpEndpoint{Port: ln.Addr().(*net.TCPAddr).Port, Token: hex.EncodeToString(tok)}
	b, _ := json.Marshal(ep)
	p := filepath.Join(sharedHome, fpEndpointFile)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		log("fileprovider: write endpoint: %v", err)
		_ = ln.Close()
		return
	}
	log("fileprovider: listening on port %d", ep.Port)
	go func() { _ = kbSvc.ListenLoop(tokenListener{Listener: ln, token: ep.Token}) }()
}

func fpDial(sharedHome string) (keybase1.SimpleFSClient, func(), error) {
	if fpStandalone {
		c, err := fpLoopbackConn()
		if err != nil {
			return keybase1.SimpleFSClient{}, nil, err
		}
		xp := rpc.NewTransport(c, nil, nil, libkb.WrapError, rpc.DefaultMaxFrameLength)
		cli := keybase1.SimpleFSClient{Cli: rpc.NewClient(xp, libkb.ErrorUnwrapper{}, nil)}
		return cli, func() { _ = c.Close() }, nil
	}
	b, err := os.ReadFile(filepath.Join(sharedHome, fpEndpointFile))
	if err != nil {
		return keybase1.SimpleFSClient{}, nil, err
	}
	var ep fpEndpoint
	if err := json.Unmarshal(b, &ep); err != nil {
		return keybase1.SimpleFSClient{}, nil, err
	}
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", ep.Port), 2*time.Second)
	if err != nil {
		return keybase1.SimpleFSClient{}, nil, fmt.Errorf("keybase app not reachable: %w", err)
	}
	if _, err := c.Write([]byte(ep.Token + "\n")); err != nil {
		_ = c.Close()
		return keybase1.SimpleFSClient{}, nil, err
	}
	xp := rpc.NewTransport(c, nil, nil, libkb.WrapError, rpc.DefaultMaxFrameLength)
	cli := keybase1.SimpleFSClient{Cli: rpc.NewClient(xp, libkb.ErrorUnwrapper{}, nil)}
	return cli, func() { _ = c.Close() }, nil
}

// kbfsPath turns "/keybase/private/x" into the service's "/private/x".
func kbfsPath(p string) keybase1.Path {
	p = strings.TrimPrefix(p, "/keybase")
	if p == "" {
		p = "/"
	}
	return keybase1.NewPathWithKbfsPath(p)
}

type fpItem struct {
	Name     string `json:"name"`
	IsDir    bool   `json:"isDir"`
	Size     int    `json:"size"`
	MtimeMs  int64  `json:"mtimeMs"`
	Writable bool   `json:"writable"`
}

func toItem(d keybase1.Dirent) fpItem {
	return fpItem{
		Name:     d.Name,
		IsDir:    d.DirentType == keybase1.DirentType_DIR,
		Size:     d.Size,
		MtimeMs:  int64(d.Time),
		Writable: d.Writable,
	}
}

func fpCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 60*time.Second)
}

// fpList returns the children of a /keybase/... directory as a JSON array.
func fpList(sharedHome, path string) (string, error) {
	cli, done, err := fpDial(sharedHome)
	if err != nil {
		return "", err
	}
	defer done()
	ctx, cancel := fpCtx()
	defer cancel()
	opID, err := cli.SimpleFSMakeOpid(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = cli.SimpleFSClose(ctx, opID) }()
	if err := cli.SimpleFSList(ctx, keybase1.SimpleFSListArg{
		OpID: opID, Path: kbfsPath(path), Filter: keybase1.ListFilter_FILTER_ALL_HIDDEN,
	}); err != nil {
		return "", err
	}
	if err := cli.SimpleFSWait(ctx, opID); err != nil {
		return "", err
	}
	res, err := cli.SimpleFSReadList(ctx, opID)
	if err != nil {
		return "", err
	}
	items := make([]fpItem, 0, len(res.Entries))
	for _, e := range res.Entries {
		items = append(items, toItem(e))
	}
	b, err := json.Marshal(items)
	return string(b), err
}

// fpStat returns one /keybase/... entry as JSON.
func fpStat(sharedHome, path string) (string, error) {
	cli, done, err := fpDial(sharedHome)
	if err != nil {
		return "", err
	}
	defer done()
	ctx, cancel := fpCtx()
	defer cancel()
	d, err := cli.SimpleFSStat(ctx, keybase1.SimpleFSStatArg{Path: kbfsPath(path)})
	if err != nil {
		return "", err
	}
	it := toItem(d)
	if it.Name == "" {
		it.Name = filepath.Base(path)
	}
	b, err := json.Marshal(it)
	return string(b), err
}

// fpDownload copies a /keybase/... file to localPath, which must be somewhere
// the app process can write (the shared App Group container).
func fpDownload(sharedHome, path, localPath string) error {
	cli, done, err := fpDial(sharedHome)
	if err != nil {
		return err
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	opID, err := cli.SimpleFSMakeOpid(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = cli.SimpleFSClose(ctx, opID) }()
	if err := cli.SimpleFSCopy(ctx, keybase1.SimpleFSCopyArg{
		OpID: opID, Src: kbfsPath(path), Dest: keybase1.NewPathWithLocal(localPath),
		OverwriteExistingFiles: true,
	}); err != nil {
		return err
	}
	return cli.SimpleFSWait(ctx, opID)
}

// FPMemStats reports this process's Go heap and runtime footprint, for
// measuring the extension.
func FPMemStats() string {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return fmt.Sprintf("heapAlloc=%dKB heapSys=%dKB sys=%dKB goroutines=%d",
		m.HeapAlloc/1024, m.HeapSys/1024, m.Sys/1024, runtime.NumGoroutine())
}

// plainErr flattens an error for gomobile, which panics on an error value it
// cannot use as a map key (such as libkb.AppStatusError).
func plainErr(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(err.Error())
}

// FPList returns the children of a /keybase/... directory as a JSON array.
func FPList(sharedHome, path string) (string, error) {
	s, err := fpList(sharedHome, path)
	return s, plainErr(err)
}

// FPStat returns one /keybase/... entry as JSON.
func FPStat(sharedHome, path string) (string, error) {
	s, err := fpStat(sharedHome, path)
	return s, plainErr(err)
}

// FPDownload copies a /keybase/... file to localPath.
func FPDownload(sharedHome, path, localPath string) error {
	return plainErr(fpDownload(sharedHome, path, localPath))
}

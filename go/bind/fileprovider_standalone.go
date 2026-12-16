// SPIKE: run a cut-down service + KBFS inside the File Provider extension so
// it works while the app is suspended. It shares the app's config and keychain
// (the device key) but keeps its own databases and caches in homeDir.

package keybase

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/keybase/client/go/kbfs/env"
	"github.com/keybase/client/go/kbfs/libkbfs"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/keybase/client/go/service"
	"github.com/keybase/client/go/teams"
	"github.com/keybase/client/go/uidmap"
)

var (
	fpStandaloneOnce sync.Once
	fpStandaloneErr  error
	fpStandalone     bool
)

// FPStart brings up the extension's own service and KBFS. Safe to call more
// than once; later calls return the first result.
func FPStart(homeDir, sharedHome, logFile string) error {
	fpStandaloneOnce.Do(func() { fpStandaloneErr = fpStart(homeDir, sharedHome, logFile) })
	return plainErr(fpStandaloneErr)
}

func fpStart(homeDir, sharedHome, logFile string) (err error) {
	begin := time.Now()
	defer func() { log("fileprovider: FPStart done in %v err=%v", time.Since(begin), err) }()
	go fpMemSampler(sharedHome)

	kbCtx = libkb.NewGlobalContext()
	kbCtx.Init()
	kbCtx.SetUIDMapper(uidmap.NewUIDMap(1000))
	kbCtx.SetServiceSummaryMapper(uidmap.NewServiceSummaryMap(100))
	config := libkb.AppConfig{
		HomeDir:             homeDir,
		MobileSharedHomeDir: sharedHome,
		LogFile:             logFile,
		RunMode:             libkb.ProductionRunMode,
		Debug:               true,
		VDebugSetting:       "mobile",
		// The extension's memory limit is far below the app's: small
		// caches and database buffers, and no background jobs.
		LinkCacheSize:             100,
		UPAKCacheSize:             20,
		PayloadCacheSize:          20,
		ProofCacheSize:            20,
		LevelDBWriteBufferMB:      1,
		LevelDBNumFiles:           10,
		DisableTeamAuditor:        true,
		DisableTeamBoxAuditor:     true,
		DisableMerkleAuditor:      true,
		DisableEKBackgroundKeygen: true,
	}
	if err = kbCtx.Configure(config, libkb.Usage{Config: true, API: true, KbKeyring: true}); err != nil {
		return err
	}
	kbSvc = service.NewService(kbCtx, false)
	if err = kbSvc.StartLoopbackServer(libkb.LoginAttemptNone); err != nil {
		return err
	}
	kbCtx.SetService()
	kbCtx.SetUIRouter(service.NewUIRouter(kbCtx))
	// Only what KBFS needs. The full SetupCriticalSubServices also starts the
	// ephemeral key background jobs, which touch the shared device EK store.
	teams.ServiceInit(kbCtx)
	// Chat RPC handlers dereference the chat context; set it up but never
	// start the chat background modules.
	kbSvc.SetupChatModules(nil)
	kbChatCtx = kbSvc.ChatG()
	setInited()

	m := libkb.NewMetaContextBackground(kbCtx)
	phase := time.Now()
	// Online, so the user is loaded from the server into this process's empty
	// cache; the device keys unlock from the shared secret store.
	if _, err = libkb.BootstrapActiveDeviceFromConfig(m, true); err != nil {
		return fmt.Errorf("login: %w", err)
	}
	log("fileprovider: logged in as %s in %v", kbCtx.Env.GetUsername(), time.Since(phase))
	fpPhase(filepath.Join(homeDir, "profiles"), "after-login", begin)

	phase = time.Now()
	kbfsCtx := env.NewContextFromGlobalContext(kbCtx)
	kbfsParams := libkbfs.DefaultInitParams(kbfsCtx)
	kbfsParams.Mode = libkbfs.InitMemoryLimitedString
	if _, err = libkbfs.Init(context.Background(), kbfsCtx, kbfsParams, serviceCn{}, nil, kbCtx.Log); err != nil {
		return fmt.Errorf("kbfs: %w", err)
	}
	fpStandalone = true
	// KBFS registers SimpleFS with the service asynchronously; wait for it.
	for i := 0; i < 100; i++ {
		cli, done, derr := fpDial("")
		if derr == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, serr := cli.SimpleFSStat(ctx, keybase1.SimpleFSStatArg{Path: keybase1.NewPathWithKbfsPath("/private/" + kbCtx.Env.GetUsername().String())})
			cancel()
			done()
			if serr == nil {
				log("fileprovider: kbfs ready in %v", time.Since(phase))
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("kbfs not ready after %v", time.Since(phase))
}

func fpLoopbackConn() (net.Conn, error) {
	return kbCtx.LoopbackListener.Dial()
}

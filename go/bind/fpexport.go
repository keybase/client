//go:build ios

// The iOS File Provider extension can't run the service (the system kills it
// above 20 MB), so the app, which has verified the teams and users behind each
// folder, hands it the folder keys and writer keys it needs in a keychain item
// that only exists while a user is logged in. The extension signs with the
// device key from libkb's own storage; the item holds no device key.

package keybase

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/keybase/client/go/fpreader"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/keybase/client/go/teams"
	"github.com/keybase/go-framed-msgpack-rpc/rpc"
	"github.com/keybase/go-keychain"
)

// The extension reads this item.
const (
	fpKeychainService = "keybase-fpreader"
	fpKeychainAccount = "bundle"
)

// fpConfigPath is the GUI config setting for showing Keybase in the Files
// app. On unless the user turned it off.
const fpConfigPath = "ui.iosFilesApp"

func fpEnabled() bool {
	on, isSet := kbCtx.Env.GetGUIConfig().GetBoolAtPath(fpConfigPath)
	return on || !isSet
}

// FPSetEnabled saves whether Keybase shows in the Files app, and applies it:
// off deletes the extension's keys and removes the location, on exports them.
func FPSetEnabled(on bool) error {
	if err := kbCtx.Env.GetGUIConfig().SetBoolAtPath(fpConfigPath, on); err != nil {
		return errors.New(err.Error())
	}
	if !on {
		if err := fpClear(); err != nil {
			return errors.New(err.Error())
		}
		return nil
	}
	go fpRefresh()
	return nil
}

// FileProviderHost is implemented by the iOS app, which owns the Files
// location.
type FileProviderHost interface {
	// FolderKeysChanged is called after the keychain item was saved or
	// deleted. The host adds the Files location if the item exists, and
	// otherwise removes it along with the copies of files it holds.
	FolderKeysChanged()
}

var fp struct {
	mu   sync.Mutex
	host FileProviderHost
	// gen changes on every logout, so an export that started before one
	// never saves.
	gen uint64
	// savedAt is when this gen's keys were last saved.
	savedAt time.Time
	// refreshing is set while an export runs.
	refreshing bool
}

// fpRefreshEvery limits how often launch and foreground export again.
const fpRefreshEvery = 10 * time.Minute

var errFPSuperseded = errors.New("fileprovider: logged out or turned off during export")

// SetFileProviderHost registers the app's host and the login and logout
// hooks that keep the extension's keychain item in step with the active
// user. Call it once, after Init.
func SetFileProviderHost(h FileProviderHost) {
	fp.mu.Lock()
	fp.host = h
	fp.mu.Unlock()
	kbCtx.AddLoginHook(fpHook{})
	kbCtx.AddLogoutHook(fpHook{}, "fileprovider")
}

type fpHook struct{}

func (fpHook) OnLogin(libkb.MetaContext) error {
	go fpRefresh()
	return nil
}

// OnLogout runs on every logout, including account switches (which keep the
// old account's unlock secret), device revocation and account reset.
func (fpHook) OnLogout(libkb.MetaContext) error {
	return fpClear()
}

// fpClear deletes the extension's keys, stops any export in flight from
// saving, and has the app remove the Files location.
func fpClear() error {
	fp.mu.Lock()
	fp.gen++
	fp.savedAt = time.Time{}
	err := fpDeleteItem()
	host := fp.host
	fp.mu.Unlock()
	if host != nil {
		host.FolderKeysChanged()
	}
	return err
}

// FPRefreshFolderKeys exports the folder keys again in the background, for
// app launch and foreground.
func FPRefreshFolderKeys() {
	if !fpEnabled() {
		// Turned off, maybe while an older build was running.
		if err := fpClear(); err != nil {
			log("fileprovider: clear: %v", err)
		}
		return
	}
	fp.mu.Lock()
	recent := time.Since(fp.savedAt) < fpRefreshEvery
	fp.mu.Unlock()
	if !recent {
		go fpRefresh()
	}
}

func fpRefresh() {
	fp.mu.Lock()
	if fp.refreshing {
		fp.mu.Unlock()
		return
	}
	fp.refreshing = true
	fp.mu.Unlock()
	defer func() {
		fp.mu.Lock()
		fp.refreshing = false
		fp.mu.Unlock()
	}()
	var gen uint64
	var err error
	for range 12 {
		if !fpEnabled() {
			return
		}
		fp.mu.Lock()
		gen = fp.gen
		fp.mu.Unlock()
		err = fpExportAndSave(gen)
		if err == nil {
			return
		}
		if errors.Is(err, errFPSuperseded) {
			// Logged out or turned off meanwhile: start over for whoever is
			// active now, if still on.
			continue
		}
		// KBFS may still be starting.
		time.Sleep(5 * time.Second)
	}
	log("fileprovider: export failed: %v", err)
	if kbCtx.ActiveDevice.Valid() {
		return
	}
	// Nobody is logged in: an item left from before, such as one that
	// outlived an uninstall, must go.
	fp.mu.Lock()
	if fp.gen != gen {
		fp.mu.Unlock()
		return
	}
	if err := fpDeleteItem(); err != nil {
		log("fileprovider: delete: %v", err)
	}
	host := fp.host
	fp.mu.Unlock()
	if host != nil {
		host.FolderKeysChanged()
	}
}

func fpExportAndSave(gen uint64) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	b, uid, err := fpExport(ctx)
	if err != nil {
		return err
	}
	fp.mu.Lock()
	if fp.gen != gen || !kbCtx.ActiveDevice.UID().Equal(uid) || !fpEnabled() {
		fp.mu.Unlock()
		return errFPSuperseded
	}
	err = fpSaveItem(b)
	if err == nil {
		fp.savedAt = time.Now()
	}
	host := fp.host
	fp.mu.Unlock()
	if err != nil {
		return err
	}
	log("fileprovider: saved folder keys, %d bytes", len(b))
	if host != nil {
		host.FolderKeysChanged()
	}
	return nil
}

func fpItem(data []byte) keychain.Item {
	item := keychain.NewGenericPassword(fpKeychainService, fpKeychainAccount, "", data,
		kbCtx.GetStoredSecretAccessGroup())
	item.SetSynchronizable(keychain.SynchronizableNo)
	return item
}

func fpSaveItem(b []byte) error {
	if err := fpDeleteItem(); err != nil {
		return err
	}
	item := fpItem(b)
	item.SetAccessible(keychain.AccessibleAfterFirstUnlockThisDeviceOnly)
	return keychain.AddItem(item)
}

func fpDeleteItem() error {
	err := keychain.DeleteItem(fpItem(nil))
	if errors.Is(err, keychain.ErrorItemNotFound) {
		return nil
	}
	return err
}

func fpExport(ctx context.Context) ([]byte, keybase1.UID, error) {
	m := libkb.NewMetaContext(ctx, kbCtx)
	ad := kbCtx.ActiveDevice
	key, err := ad.SigningKey()
	if err != nil {
		return nil, "", err
	}
	uid := ad.UID()
	bundle := fpreader.Bundle{
		UID:       uid.String(),
		Username:  ad.Username(m).String(),
		DeviceKID: key.GetKID().String(),
		Users:     map[string][]string{},
	}
	for _, kind := range []string{"private", "team"} {
		names, err := fpListNames(ctx, "/"+kind)
		if err != nil {
			return nil, "", err
		}
		for _, name := range names {
			f, err := fpExportFolder(m, kind, name, bundle.Users)
			if err != nil {
				log("fileprovider: skipping /%s/%s: %v", kind, name, err)
				continue
			}
			bundle.Folders = append(bundle.Folders, f)
		}
	}
	b, err := json.Marshal(bundle)
	log("fileprovider: exported %d folders, %d users, %d bytes", len(bundle.Folders), len(bundle.Users), len(b))
	return b, uid, err
}

func fpExportFolder(m libkb.MetaContext, kind, name string, users map[string][]string) (f fpreader.Folder, err error) {
	ctx := m.Ctx()
	var team *teams.Team
	if kind == "private" {
		team, _, _, err = teams.LookupImplicitTeam(ctx, kbCtx, name, false, teams.ImplicitTeamOptions{})
	} else {
		team, err = teams.Load(ctx, kbCtx, keybase1.LoadTeamArg{Name: name})
	}
	if err != nil {
		return f, err
	}
	tlfID := team.LatestKBFSTLFID()
	if tlfID.IsNil() {
		return f, errors.New("team has no KBFS folder")
	}
	appKeys, err := team.AllApplicationKeysWithKBFS(ctx, keybase1.TeamApplication_KBFS)
	if err != nil {
		return f, err
	}
	f = fpreader.Folder{
		Path:   "/keybase/" + kind + "/" + name,
		TlfID:  tlfID.String(),
		TeamID: team.ID.String(),
		Keys:   map[int][]byte{},
	}
	for _, k := range appKeys {
		f.Keys[int(k.KeyGeneration)] = k.Key[:]
	}
	writers, err := team.UsersWithRoleOrAbove(keybase1.TeamRole_WRITER)
	if err != nil {
		return f, err
	}
	for _, uv := range writers {
		uid := uv.Uid.String()
		f.Writers = append(f.Writers, uid)
		if _, ok := users[uid]; ok {
			continue
		}
		upak, _, err := kbCtx.GetUPAKLoader().LoadV2(libkb.NewLoadUserArgWithMetaContext(m).WithUID(uv.Uid))
		if err != nil {
			return f, err
		}
		keys := []string{}
		for _, k := range upak.Current.DeviceKeys {
			if k.Base.IsSibkey && k.Base.Revocation == nil {
				keys = append(keys, k.Base.Kid.String())
			}
		}
		users[uid] = keys
	}
	return f, nil
}

// fpListNames lists a top-level KBFS directory (/private or /team) through
// this process's SimpleFS.
func fpListNames(ctx context.Context, dir string) ([]string, error) {
	c, err := kbCtx.LoopbackListener.Dial()
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	xp := rpc.NewTransport(c, nil, nil, libkb.WrapError, rpc.DefaultMaxFrameLength)
	cli := keybase1.SimpleFSClient{Cli: rpc.NewClient(xp, libkb.ErrorUnwrapper{}, nil)}
	opID, err := cli.SimpleFSMakeOpid(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.SimpleFSClose(ctx, opID) }()
	if err := cli.SimpleFSList(ctx, keybase1.SimpleFSListArg{
		OpID: opID, Path: keybase1.NewPathWithKbfsPath(dir),
	}); err != nil {
		return nil, err
	}
	if err := cli.SimpleFSWait(ctx, opID); err != nil {
		return nil, err
	}
	res, err := cli.SimpleFSReadList(ctx, opID)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(res.Entries))
	for _, e := range res.Entries {
		names = append(names, e.Name)
	}
	return names, nil
}

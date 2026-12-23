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
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/keybase/client/go/fpreader"
	"github.com/keybase/client/go/kbfs/idutil"
	"github.com/keybase/client/go/kbfs/kbfsmd"
	"github.com/keybase/client/go/kbfs/libkbfs"
	"github.com/keybase/client/go/kbfs/tlf"
	"github.com/keybase/client/go/kbfs/tlfhandle"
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
			log("fileprovider: clear: %v", err)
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
	// ExportRunning is called when an export starts and ends, so the host
	// can ask iOS for time to finish it if the app leaves the foreground.
	ExportRunning(running bool)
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
		go func() {
			if err := fpClear(); err != nil {
				log("fileprovider: clear: %v", err)
			}
		}()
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
	host := fp.host
	fp.mu.Unlock()
	if host != nil {
		host.ExportRunning(true)
	}
	defer func() {
		fp.mu.Lock()
		fp.refreshing = false
		fp.mu.Unlock()
		if host != nil {
			host.ExportRunning(false)
		}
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
	host = fp.host
	fp.mu.Unlock()
	if host != nil {
		host.FolderKeysChanged()
	}
}

// fpBatch is how many folders' keys load at once.
const fpBatch = 8

// fpExportAndSave exports the active user's folder keys. When the extension
// has no keys for this user yet, it first saves the folder list alone and
// then saves after each batch, so Files shows every folder right away and
// opens each one once its keys arrive. Otherwise it saves once at the end,
// and a folder whose keys fail to load keeps the ones saved before.
func fpExportAndSave(gen uint64) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	m := libkb.NewMetaContext(ctx, kbCtx)
	ad := kbCtx.ActiveDevice
	key, err := ad.SigningKey()
	if err != nil {
		return err
	}
	uid := ad.UID()
	username := ad.Username(m).String()
	// "kind/name", the user's own private folder first.
	var paths []string
	for _, kind := range []string{"private", "team"} {
		names, err := fpListNames(ctx, "/"+kind)
		if err != nil {
			return err
		}
		for _, name := range names {
			p := kind + "/" + name
			if p == "private/"+username {
				paths = slices.Insert(paths, 0, p)
			} else {
				paths = append(paths, p)
			}
		}
	}
	folders := make([]fpreader.Folder, len(paths))
	for i, p := range paths {
		folders[i].Path = "/keybase/" + p
	}
	failed := make([]bool, len(paths))
	users := map[string][]string{}
	save := func(final bool) error {
		b := fpreader.Bundle{UID: uid.String(), Username: username, DeviceKID: key.GetKID().String(), Users: users}
		for i, f := range folders {
			if !failed[i] {
				b.Folders = append(b.Folders, f)
			}
		}
		data, err := json.Marshal(b)
		if err != nil {
			return err
		}
		return fpSave(gen, uid, data, final)
	}
	prev := fpSavedBundle()
	progressive := prev == nil || prev.UID != uid.String()
	prevFolders := map[string]fpreader.Folder{}
	if !progressive {
		for _, f := range prev.Folders {
			prevFolders[f.Path] = f
		}
	}
	if progressive {
		if err := save(false); err != nil {
			return err
		}
	}
	// Members of folders that keep their previous keys, added after the
	// loop so they never replace keys fetched in this run.
	kept := map[string][]string{}
	var keptMu sync.Mutex
	for start := 0; start < len(paths); start += fpBatch {
		end := min(start+fpBatch, len(paths))
		found := make([]map[string][]string, end-start)
		var wg sync.WaitGroup
		for i := start; i < end; i++ {
			wg.Go(func() {
				kind, name, _ := strings.Cut(paths[i], "/")
				f, u, err := fpExportFolder(m, kind, name, users)
				pf, hasPrev := prevFolders[folders[i].Path]
				if err == nil {
					fpVerifiedHead(ctx, &f)
					// A head verified before for the same folder still holds.
					if f.VerifiedMDID == "" && hasPrev && pf.TlfID == f.TlfID {
						f.VerifiedRevision, f.VerifiedMDID = pf.VerifiedRevision, pf.VerifiedMDID
					}
					folders[i], found[i-start] = f, u
					return
				}
				log("fileprovider: skipping a %s folder: %v", kind, err)
				if !hasPrev {
					failed[i] = true
					return
				}
				folders[i] = pf
				keptMu.Lock()
				defer keptMu.Unlock()
				for _, w := range slices.Concat(pf.Writers, pf.Readers) {
					kept[w] = prev.Users[w]
				}
			})
		}
		wg.Wait()
		for _, u := range found {
			maps.Copy(users, u)
		}
		if progressive && end < len(paths) {
			if err := save(false); err != nil {
				return err
			}
		}
	}
	for w, keys := range kept {
		if _, ok := users[w]; !ok {
			users[w] = keys
		}
	}
	return save(true)
}

// fpSave saves the extension's keys if no logout or switch-off came since
// gen, and has the app update the Files location.
func fpSave(gen uint64, uid keybase1.UID, data []byte, final bool) error {
	host, err := func() (FileProviderHost, error) {
		fp.mu.Lock()
		defer fp.mu.Unlock()
		if fp.gen != gen || !kbCtx.ActiveDevice.UID().Equal(uid) || !fpEnabled() {
			return nil, errFPSuperseded
		}
		if err := fpSaveItem(data); err != nil {
			return nil, err
		}
		if final {
			fp.savedAt = time.Now()
		}
		return fp.host, nil
	}()
	if err != nil {
		return err
	}
	log("fileprovider: saved folder keys, %d bytes, final=%v", len(data), final)
	if host != nil {
		host.FolderKeysChanged()
	}
	return nil
}

// fpSavedBundle is what the extension has now, or nil.
func fpSavedBundle() *fpreader.Bundle {
	q := fpQuery()
	q.SetMatchLimit(keychain.MatchLimitOne)
	q.SetReturnData(true)
	res, err := keychain.QueryItem(q)
	if err != nil || len(res) == 0 {
		return nil
	}
	var b fpreader.Bundle
	if json.Unmarshal(res[0].Data, &b) != nil {
		return nil
	}
	return &b
}

func fpQuery() keychain.Item {
	q := keychain.NewItem()
	q.SetSecClass(keychain.SecClassGenericPassword)
	q.SetService(fpKeychainService)
	q.SetAccount(fpKeychainAccount)
	q.SetAccessGroup(kbCtx.GetStoredSecretAccessGroup())
	q.SetSynchronizable(keychain.SynchronizableNo)
	return q
}

// fpSaveItem updates the item in place, so the extension never sees it
// missing during a save.
func fpSaveItem(b []byte) error {
	set := func(item *keychain.Item) {
		item.SetData(b)
		// The extension reloads when the label changes; modification dates
		// can repeat within a second.
		item.SetLabel(strconv.FormatInt(time.Now().UnixNano(), 10))
		item.SetAccessible(keychain.AccessibleWhenUnlockedThisDeviceOnly)
	}
	update := keychain.NewItem()
	set(&update)
	err := keychain.UpdateItem(fpQuery(), update)
	if !errors.Is(err, keychain.ErrorItemNotFound) {
		return err
	}
	item := fpQuery()
	set(&item)
	return keychain.AddItem(item)
}

func fpDeleteItem() error {
	err := keychain.DeleteItem(fpQuery())
	if errors.Is(err, keychain.ErrorItemNotFound) {
		return nil
	}
	return err
}

// fpExportFolder returns one folder's keys and the device keys of its
// members who aren't in known.
func fpExportFolder(m libkb.MetaContext, kind, name string, known map[string][]string) (f fpreader.Folder, users map[string][]string, err error) {
	ctx := m.Ctx()
	f.Path = "/keybase/" + kind + "/" + name
	var team *teams.Team
	if kind == "private" {
		team, _, _, err = teams.LookupImplicitTeam(ctx, kbCtx, name, false, teams.ImplicitTeamOptions{})
		var dne teams.TeamDoesNotExistError
		if errors.As(err, &dne) {
			// The folder is keyed to its members' devices, not to a team.
			return fpExportDeviceKeyedFolder(m, f, name, known)
		}
	} else {
		team, err = teams.Load(ctx, kbCtx, keybase1.LoadTeamArg{Name: name})
	}
	if err != nil {
		return f, nil, err
	}
	tlfID := team.LatestKBFSTLFID()
	if tlfID.IsNil() {
		return f, nil, errors.New("team has no KBFS folder")
	}
	appKeys, err := team.AllApplicationKeysWithKBFS(ctx, keybase1.TeamApplication_KBFS)
	if err != nil {
		return f, nil, err
	}
	f.TlfID = tlfID.String()
	f.TeamID = team.ID.String()
	f.Keys = map[int][]byte{}
	for _, k := range appKeys {
		f.Keys[int(k.KeyGeneration)] = k.Key[:]
	}
	writers, err := team.UsersWithRoleOrAbove(keybase1.TeamRole_WRITER)
	if err != nil {
		return f, nil, err
	}
	users = map[string][]string{}
	for _, uv := range writers {
		uid := uv.Uid.String()
		f.Writers = append(f.Writers, uid)
		if _, ok := known[uid]; ok {
			continue
		}
		if _, ok := users[uid]; ok {
			continue
		}
		upak, _, err := kbCtx.GetUPAKLoader().LoadV2(libkb.NewLoadUserArgWithMetaContext(m).WithUID(uv.Uid))
		if err != nil {
			return f, nil, err
		}
		users[uid] = fpDeviceKeys(upak)
	}
	return f, users, nil
}

// fpExportDeviceKeyedFolder exports a private folder from before teams, whose
// keys this device's KBFS holds. Its members are the users its name lists.
// It only reads: a folder with no TLF ID or no metadata yet is an error, not
// one to create.
func fpExportDeviceKeyedFolder(m libkb.MetaContext, f fpreader.Folder, name string, known map[string][]string) (fpreader.Folder, map[string][]string, error) {
	cfg := kbfsConfig.Load()
	if cfg == nil {
		return f, nil, libkb.KBFSNotRunningError{}
	}
	ctx, err := tlfhandle.MakeExtendedIdentify(m.Ctx(), keybase1.TLFIdentifyBehavior_CHAT_SKIP)
	if err != nil {
		return f, nil, err
	}
	// Quick parsing skips the implicit team lookup, which would create one.
	h, err := tlfhandle.ParseHandlePreferredQuick(ctx, (*cfg).KBPKI(), *cfg, name, tlf.Private)
	var nc idutil.TlfNameNotCanonical
	if errors.As(err, &nc) {
		h, err = tlfhandle.ParseHandlePreferredQuick(ctx, (*cfg).KBPKI(), *cfg, nc.NameToTry, tlf.Private)
	}
	if err != nil {
		return f, nil, err
	}
	// The mdserver returns the ID of an existing folder and creates none.
	id, err := (*cfg).MDOps().GetIDForHandle(ctx, h)
	if err != nil {
		return f, nil, err
	}
	if id == tlf.NullID {
		return f, nil, errors.New("folder has no TLF ID")
	}
	md, err := (*cfg).MDOps().GetForTLF(ctx, id, nil)
	if err != nil {
		return f, nil, err
	}
	if md == (libkbfs.ImmutableRootMetadata{}) {
		return f, nil, errors.New("folder has no metadata")
	}
	keys, err := (*cfg).KeyManager().GetTLFCryptKeyOfAllGenerations(ctx, md)
	var self libkbfs.NeedSelfRekeyError
	var other libkbfs.NeedOtherRekeyError
	switch {
	case errors.As(err, &self):
		f.Error = "this device has no keys for this folder yet; open the folder on another of your devices"
		return f, nil, nil
	case errors.As(err, &other):
		f.Error = "this device has no keys for this folder yet; another member needs to open the folder"
		return f, nil, nil
	case err != nil:
		return f, nil, err
	}
	writerNames, readerNames, _, err := tlf.SplitName(string(h.GetCanonicalName()))
	if err != nil {
		return f, nil, err
	}
	f.TlfID = id.String()
	f.Keys = map[int][]byte{}
	for i, k := range keys {
		d := k.Data()
		f.Keys[int(kbfsmd.FirstValidKeyGen)+i] = d[:]
	}
	users := map[string][]string{}
	add := func(names []string) ([]string, error) {
		uids := make([]string, 0, len(names))
		for _, n := range names {
			// Loading by name checks the name and UID match; a name that
			// isn't a Keybase user fails.
			upak, _, err := kbCtx.GetUPAKLoader().LoadV2(libkb.NewLoadUserArgWithMetaContext(m).WithName(n))
			if err != nil {
				return nil, err
			}
			uid := upak.Current.Uid.String()
			uids = append(uids, uid)
			if _, ok := known[uid]; !ok {
				users[uid] = fpDeviceKeys(upak)
			}
		}
		return uids, nil
	}
	if f.Writers, err = add(writerNames); err != nil {
		return f, nil, err
	}
	if f.Readers, err = add(readerNames); err != nil {
		return f, nil, err
	}
	return f, users, nil
}

// fpVerifiedHead records the folder's head as this process's KBFS fetches and
// verifies it now. KBFS checks the head's signing keys as of when it was
// written, so the extension can read that head even when its signer's device
// has been revoked since. Costs one metadata fetch per folder; leaves f as it
// was when the head can't be verified.
func fpVerifiedHead(ctx context.Context, f *fpreader.Folder) {
	cfg := kbfsConfig.Load()
	if cfg == nil || f.TlfID == "" {
		return
	}
	id, err := tlf.ParseID(f.TlfID)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	head, err := (*cfg).MDOps().GetForTLF(ctx, id, nil)
	if err != nil {
		log("fileprovider: verifying a folder's head: %v", err)
		return
	}
	if !head.MdID().IsValid() {
		return
	}
	f.VerifiedRevision = int64(head.Revision())
	f.VerifiedMDID = head.MdID().String()
}

// fpDeviceKeys is a user's current, unrevoked device signing keys.
func fpDeviceKeys(upak *keybase1.UserPlusKeysV2AllIncarnations) []string {
	keys := []string{}
	for _, k := range upak.Current.DeviceKeys {
		if k.Base.IsSibkey && k.Base.Revocation == nil {
			keys = append(keys, k.Base.Kid.String())
		}
	}
	return keys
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

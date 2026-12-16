// SPIKE: the iOS File Provider extension can't run the service (the system
// kills it above 20 MB), so the app, which has verified the teams and users
// behind each folder, hands it the folder keys and writer keys it needs.

package keybase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/keybase/client/go/fpreader"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/keybase/client/go/teams"
	"github.com/keybase/go-framed-msgpack-rpc/rpc"
)

// FPExportReaderKeys returns a JSON fpreader.Bundle for the logged-in user's
// private and team folders. It needs KBFS to be running.
func FPExportReaderKeys() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	b, err := fpExport(ctx)
	if err != nil {
		// gomobile panics on some error types; hand it a plain one.
		return "", errors.New(err.Error())
	}
	return string(b), nil
}

func fpExport(ctx context.Context) ([]byte, error) {
	m := libkb.NewMetaContext(ctx, kbCtx)
	ad := kbCtx.ActiveDevice
	key, err := ad.SigningKey()
	if err != nil {
		return nil, err
	}
	nacl, ok := key.(libkb.NaclSigningKeyPair)
	if !ok || nacl.Private == nil {
		return nil, fmt.Errorf("unexpected signing key type %T", key)
	}
	bundle := fpreader.Bundle{
		UID:         ad.UID().String(),
		Username:    kbCtx.Env.GetUsername().String(),
		DeviceKID:   nacl.GetKID().String(),
		SigningSeed: nacl.Private[:32],
		Users:       map[string][]fpreader.WriterKey{},
	}
	for _, kind := range []string{"private", "team"} {
		names, err := fpListNames(ctx, "/"+kind)
		if err != nil {
			return nil, err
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
	return b, err
}

func fpExportFolder(m libkb.MetaContext, kind, name string, users map[string][]fpreader.WriterKey) (f fpreader.Folder, err error) {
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
		keys := []fpreader.WriterKey{}
		for _, k := range upak.Current.DeviceKeys {
			if !k.Base.IsSibkey {
				continue
			}
			wk := fpreader.WriterKey{KID: k.Base.Kid.String()}
			if k.Base.Revocation != nil {
				wk.RevokedAtMs = int64(k.Base.Revocation.Time)
			}
			keys = append(keys, wk)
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

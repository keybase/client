package fpreader

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/keybase/client/go/kbfs/data"
	"github.com/keybase/client/go/kbfs/kbfsblock"
	"github.com/keybase/client/go/kbfs/kbfscrypto"
	"github.com/keybase/client/go/kbfs/kbfsmd"
	"github.com/keybase/client/go/kbfs/tlf"
	"github.com/keybase/client/go/kbun"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/keybase/go-codec/codec"
	"github.com/keybase/go-framed-msgpack-rpc/rpc"
)

var (
	mdServers    = []string{"mdserver-0.kbfs.keybaseapi.com:443", "mdserver-1.kbfs.keybaseapi.com:443"}
	blockServers = []string{"bserver-0.kbfs.keybaseapi.com:443", "bserver-1.kbfs.keybaseapi.com:443"}
)

// headTTL is how long a folder's root is reused before the head metadata is
// fetched again.
const headTTL = 30 * time.Second

type folderState struct {
	path string
	// loading is set for a folder the app listed but has no keys for yet.
	loading bool
	// errMsg is why the app couldn't export the folder's keys.
	errMsg string
	tlfID  tlf.ID
	// teamID is empty for a folder keyed to its members' devices.
	teamID keybase1.TeamID
	keys   map[kbfsmd.KeyGen]kbfscrypto.TLFCryptKey

	root   data.DirEntry
	rootAt time.Time
	// rootRev is the revision of the head root came from.
	rootRev kbfsmd.Revision
	// writers and readers map each member to their device keys. Only a
	// folder with no team has readers.
	writers map[keybase1.UID][]string
	readers map[keybase1.UID][]string
	// verifiedRev and verifiedID name the head the app last verified.
	verifiedRev kbfsmd.Revision
	verifiedID  kbfsmd.ID
}

type reader struct {
	mu       sync.Mutex
	bundle   *Bundle
	signer   *deviceSigner
	verKey   kbfscrypto.VerifyingKey
	folders  []*folderState
	md       *conn
	block    *conn
	dirCache map[kbfsblock.ID]*data.DirBlock
	// revs is the highest revision verified for each folder, kept in
	// revsPath so a server can't roll a folder back across launches.
	revs     map[tlf.ID]kbfsmd.Revision
	revsPath string
}

var r = &reader{}

// Configure loads the bundle the app saved to the keychain. homeDir
// is the extension's own directory and sharedHome the app group's, where
// libkb keeps the device keyring; accessGroupOverride must match the app's
// (true on the simulator).
func Configure(bundleJSON, homeDir, sharedHome string, accessGroupOverride bool) error {
	var b Bundle
	if err := json.Unmarshal([]byte(bundleJSON), &b); err != nil {
		return plainErr(err)
	}
	kid, err := keybase1.KIDFromStringChecked(b.DeviceKID)
	if err != nil {
		return plainErr(err)
	}
	uid, err := keybase1.UIDFromString(b.UID)
	if err != nil {
		return plainErr(err)
	}
	r.mu.Lock()
	signer := r.signer
	r.mu.Unlock()
	// A refresh for the same device keeps its libkb context.
	if signer == nil || signer.username != libkb.NewNormalizedUsername(b.Username) || signer.uid != uid || signer.kid != kid {
		signer, err = newDeviceSigner(homeDir, sharedHome, accessGroupOverride, b.Username, uid, kid)
		if err != nil {
			return plainErr(err)
		}
	}
	folders := make([]*folderState, 0, len(b.Folders))
	for _, f := range b.Folders {
		fs, err := newFolderState(f, b.Users)
		if err != nil {
			logf("skipping a folder: %v", err)
			continue
		}
		folders = append(folders, fs)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeLocked()
	// Only identity is kept; the folders hold what they need.
	b.Folders, b.Users = nil, nil
	r.bundle = &b
	r.signer = signer
	r.verKey = kbfscrypto.MakeVerifyingKey(kid)
	r.folders = folders
	r.dirCache = map[kbfsblock.ID]*data.DirBlock{}
	r.revsPath = filepath.Join(homeDir, "revisions.json")
	r.revs = loadRevisions(r.revsPath)
	logf("configured with %d folders", len(folders))
	return nil
}

func loadRevisions(path string) map[tlf.ID]kbfsmd.Revision {
	revs := map[tlf.ID]kbfsmd.Revision{}
	b, err := os.ReadFile(path)
	if err != nil {
		return revs
	}
	if err := json.Unmarshal(b, &revs); err != nil {
		logf("revisions file unreadable, starting over: %v", err)
	}
	return revs
}

func saveRevisions(path string, revs map[tlf.ID]kbfsmd.Revision) error {
	b, err := json.Marshal(revs)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Reset forgets the bundle, the folder keys and every cached block, and closes
// the server connections. The extension calls it when the app has removed the
// keychain item, such as on logout.
func Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeLocked()
	r.bundle = nil
	r.signer = nil
	r.folders = nil
	r.dirCache = nil
	r.revs = nil
	if r.revsPath != "" {
		_ = os.Remove(r.revsPath)
	}
	truncateLog()
}

func newFolderState(f Folder, users map[string][]string) (*folderState, error) {
	if f.Error != "" {
		return &folderState{path: f.Path, errMsg: f.Error}, nil
	}
	if f.TlfID == "" {
		return &folderState{path: f.Path, loading: true}, nil
	}
	id, err := tlf.ParseID(f.TlfID)
	if err != nil {
		return nil, err
	}
	var tid keybase1.TeamID
	if f.TeamID != "" {
		if tid, err = keybase1.TeamIDFromString(f.TeamID); err != nil {
			return nil, err
		}
	} else if id.Type() != tlf.Private {
		return nil, errors.New("only private folders can have no team")
	}
	fs := &folderState{
		path:    f.Path,
		tlfID:   id,
		teamID:  tid,
		keys:    map[kbfsmd.KeyGen]kbfscrypto.TLFCryptKey{},
		writers: map[keybase1.UID][]string{},
		readers: map[keybase1.UID][]string{},
	}
	for gen, k := range f.Keys {
		if len(k) != 32 {
			return nil, fmt.Errorf("bad key for generation %d", gen)
		}
		var b [32]byte
		copy(b[:], k)
		fs.keys[kbfsmd.KeyGen(gen)] = kbfscrypto.MakeTLFCryptKey(b)
	}
	if f.VerifiedMDID != "" {
		if fs.verifiedID, err = kbfsmd.ParseID(f.VerifiedMDID); err != nil {
			return nil, err
		}
		fs.verifiedRev = kbfsmd.Revision(f.VerifiedRevision)
	}
	for _, uid := range f.Writers {
		fs.writers[keybase1.UID(uid)] = users[uid]
	}
	if tid.IsNil() {
		for _, uid := range f.Readers {
			fs.readers[keybase1.UID(uid)] = users[uid]
		}
	}
	return fs, nil
}

func (r *reader) closeLocked() {
	if r.md != nil {
		r.md.close()
		r.md = nil
	}
	if r.block != nil {
		r.block.close()
		r.block = nil
	}
}

// conn is one authenticated connection to the mdserver or a bserver.
type conn struct {
	c     net.Conn
	cli   *rpc.Client
	token *kbfscrypto.AuthToken
}

func (c *conn) close() {
	c.token.Shutdown()
	_ = c.c.Close()
}

type noRefresh struct{}

func (noRefresh) RefreshAuthToken(context.Context) {}

func dial(ctx context.Context, addrs []string, unwrapper rpc.ErrorUnwrapper) (net.Conn, *rpc.Client, error) {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM([]byte(libkb.KBFSProdCA))
	var lastErr error
	for _, addr := range addrs {
		host, _, _ := net.SplitHostPort(addr)
		d := tls.Dialer{Config: &tls.Config{RootCAs: pool, ServerName: host, MinVersion: tls.VersionTLS12}}
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			lastErr = err
			continue
		}
		xp := rpc.NewTransport(c, rpc.NewSimpleLogFactory(quietLog{}, nil), nil, nil, rpc.DefaultMaxFrameLength)
		return c, rpc.NewClient(xp, unwrapper, nil), nil
	}
	return nil, nil, lastErr
}

func (r *reader) mdConnLocked(ctx context.Context) (*conn, error) {
	if r.md != nil {
		return r.md, nil
	}
	c, cli, err := dial(ctx, mdServers, kbfsmd.ServerErrorUnwrapper{})
	if err != nil {
		return nil, err
	}
	mc := keybase1.MetadataClient{Cli: cli}
	tok := kbfscrypto.NewAuthToken(r.signer, kbfsmd.ServerTokenServer, kbfsmd.ServerTokenExpireIn,
		"fpreader_mdserver", libkb.VersionString(), noRefresh{})
	ch, err := mc.GetChallenge(ctx)
	if err == nil {
		var sig string
		sig, err = tok.Sign(ctx, r.username(), r.uid(), r.verKey, ch)
		if err == nil {
			_, err = mc.Authenticate(ctx, sig)
		}
	}
	r.md = &conn{c: c, cli: cli, token: tok}
	if err != nil {
		r.md.close()
		r.md = nil
		return nil, fmt.Errorf("mdserver auth: %w", err)
	}
	return r.md, nil
}

func (r *reader) blockConnLocked(ctx context.Context) (*conn, error) {
	if r.block != nil {
		return r.block, nil
	}
	c, cli, err := dial(ctx, blockServers, kbfsblock.ServerErrorUnwrapper{})
	if err != nil {
		return nil, err
	}
	bc := keybase1.BlockClient{Cli: cli}
	tok := kbfscrypto.NewAuthToken(r.signer, kbfsblock.ServerTokenServer, kbfsblock.ServerTokenExpireIn,
		"fpreader_bserver", libkb.VersionString(), noRefresh{})
	ch, err := bc.GetSessionChallenge(ctx)
	if err == nil {
		var sig string
		sig, err = tok.Sign(ctx, r.username(), r.uid(), r.verKey, ch)
		if err == nil {
			err = bc.AuthenticateSession(ctx, sig)
		}
	}
	r.block = &conn{c: c, cli: cli, token: tok}
	if err != nil {
		r.block.close()
		r.block = nil
		return nil, fmt.Errorf("bserver auth: %w", err)
	}
	return r.block, nil
}

func (r *reader) username() kbun.NormalizedUsername {
	return kbun.NewNormalizedUsername(r.bundle.Username)
}

func (r *reader) uid() keybase1.UID { return keybase1.UID(r.bundle.UID) }

// trustedWriter reports whether uid is a current writer of this folder and
// key one of their current device keys. With anyKey, any key of a current
// writer counts: the caller has checked the metadata is the head the app
// verified. Other metadata from a revoked device or a removed member is
// refused, even if it was written before the revocation or removal: telling
// those apart needs the merkle checks of the full client.
func (fs *folderState) trustedWriter(uid keybase1.UID, key kbfscrypto.VerifyingKey, anyKey bool) bool {
	keys, ok := fs.writers[uid]
	return ok && (anyKey || slices.Contains(keys, key.KID().String()))
}

// trusted is like trustedWriter, but readers of a folder with no team count
// too: they sign the metadata when they rekey it.
func (fs *folderState) trusted(uid keybase1.UID, key kbfscrypto.VerifyingKey, anyKey bool) bool {
	if fs.trustedWriter(uid, key, anyKey) {
		return true
	}
	keys, ok := fs.readers[uid]
	return ok && (anyKey || slices.Contains(keys, key.KID().String()))
}

// verifiedByApp reports whether md is the head the app's KBFS verified,
// which checked its signing keys as of when it was written.
func (fs *folderState) verifiedByApp(md kbfsmd.RootMetadata) (bool, error) {
	if !fs.verifiedID.IsValid() || md.RevisionNumber() != fs.verifiedRev {
		return false, nil
	}
	id, err := kbfsmd.MakeID(codecHandle, md)
	if err != nil {
		return false, err
	}
	return id == fs.verifiedID, nil
}

// checkMembers reports whether h, the handle a folder's metadata makes,
// names exactly the writers and readers the app exported.
func (fs *folderState) checkMembers(h tlf.Handle) error {
	if h.HasUnresolvedUsers() {
		return errors.New("folder has members who haven't joined Keybase")
	}
	same := func(ids []keybase1.UserOrTeamID, want map[keybase1.UID][]string) bool {
		if len(ids) != len(want) {
			return false
		}
		for _, id := range ids {
			if _, ok := want[keybase1.UID(id)]; !ok || !id.IsUser() {
				return false
			}
		}
		return true
	}
	if !same(h.Writers, fs.writers) || !same(h.Readers, fs.readers) {
		return errors.New("folder members changed; open Keybase")
	}
	return nil
}

// teamChecker answers kbfsmd's membership questions from the folder's
// trusted writer keys, or with anyKey from its writers alone.
type teamChecker struct {
	fs     *folderState
	anyKey bool
}

func (c teamChecker) IsTeamWriter(_ context.Context, tid keybase1.TeamID, uid keybase1.UID,
	key kbfscrypto.VerifyingKey, _ keybase1.OfflineAvailability,
) (bool, error) {
	return !tid.IsNil() && tid == c.fs.teamID && c.fs.trustedWriter(uid, key, c.anyKey), nil
}

func (c teamChecker) NoLongerTeamWriter(context.Context, keybase1.TeamID, tlf.Type, keybase1.UID,
	kbfscrypto.VerifyingKey, keybase1.OfflineAvailability,
) (keybase1.MerkleRootV2, error) {
	return keybase1.MerkleRootV2{}, errors.New("fpreader: historical writers are not supported")
}

func (c teamChecker) IsTeamReader(_ context.Context, tid keybase1.TeamID, _ keybase1.UID,
	_ keybase1.OfflineAvailability,
) (bool, error) {
	return !tid.IsNil() && tid == c.fs.teamID, nil
}

// privateMetadata is the part of libkbfs.PrivateMetadata a reader needs;
// the rest (including the ops, which use codec extensions) is skipped.
type privateMetadata struct {
	Dir data.DirEntry
	codec.UnknownFieldSetHandler
}

// rootLocked returns the folder's root directory entry from its latest
// verified head metadata.
func (r *reader) rootLocked(ctx context.Context, fs *folderState) (data.DirEntry, error) {
	if time.Since(fs.rootAt) < headTTL {
		return fs.root, nil
	}
	mc, err := r.mdConnLocked(ctx)
	if err != nil {
		return data.DirEntry{}, err
	}
	res, err := keybase1.MetadataClient{Cli: mc.cli}.GetMetadata(ctx, keybase1.GetMetadataArg{
		FolderID: fs.tlfID.String(),
		BranchID: kbfsmd.NullBranchID.String(),
	})
	if err != nil {
		r.md.close()
		r.md = nil
		return data.DirEntry{}, err
	}
	if len(res.MdBlocks) == 0 {
		return data.DirEntry{}, errors.New("folder has no metadata")
	}
	head := res.MdBlocks[0]
	rmds, err := kbfsmd.DecodeRootMetadataSigned(codecHandle, fs.tlfID,
		kbfsmd.MetadataVer(head.Version), kbfsmd.ImplicitTeamsVer, head.Block)
	if err != nil {
		return data.DirEntry{}, err
	}
	if rmds.MD.TlfID() != fs.tlfID {
		return data.DirEntry{}, errors.New("metadata is for another folder")
	}
	if rmds.MD.MergedStatus() != kbfsmd.Merged || rmds.MD.BID() != kbfsmd.NullBranchID {
		return data.DirEntry{}, errors.New("server sent an unmerged head")
	}
	var extra kbfsmd.ExtraMetadata
	if fs.teamID.IsNil() && rmds.MD.TypeForKeying() == tlf.PrivateKeying {
		if extra, err = r.keyBundlesLocked(ctx, mc, rmds.MD); err != nil {
			return data.DirEntry{}, err
		}
	}
	if err := fs.verifyHead(ctx, rmds, extra); err != nil {
		return data.DirEntry{}, err
	}
	rev := rmds.MD.RevisionNumber()
	if rev < r.revs[fs.tlfID] {
		return data.DirEntry{}, fmt.Errorf("server sent revision %d, older than %d already seen", rev, r.revs[fs.tlfID])
	}
	key, ok := fs.keys[rmds.MD.LatestKeyGeneration()]
	if !ok {
		return data.DirEntry{}, fmt.Errorf("no key for generation %d; open Keybase", rmds.MD.LatestKeyGeneration())
	}
	var epmd kbfscrypto.EncryptedPrivateMetadata
	if err := codecHandle.Decode(rmds.MD.GetSerializedPrivateMetadata(), &epmd); err != nil {
		return data.DirEntry{}, err
	}
	pmdBytes, err := kbfscrypto.DecryptPrivateMetadata(epmd, key)
	if err != nil {
		return data.DirEntry{}, err
	}
	var pmd privateMetadata
	if err := codecHandle.Decode(pmdBytes, &pmd); err != nil {
		return data.DirEntry{}, err
	}
	if rev > r.revs[fs.tlfID] {
		r.revs[fs.tlfID] = rev
		if err := saveRevisions(r.revsPath, r.revs); err != nil {
			logf("saving revisions: %v", err)
		}
	}
	fs.root, fs.rootAt, fs.rootRev = pmd.Dir, time.Now(), rev
	return fs.root, nil
}

// verifyHead checks that rmds is validly signed by trusted devices of the
// folder's members, or is the head the app verified and validly signed by
// any devices of its members. extra holds the key bundles of version 3
// metadata of a folder with no team.
func (fs *folderState) verifyHead(ctx context.Context, rmds *kbfsmd.RootMetadataSigned, extra kbfsmd.ExtraMetadata) error {
	keying := tlf.TeamKeying
	if fs.teamID.IsNil() {
		keying = tlf.PrivateKeying
	}
	if rmds.MD.TypeForKeying() != keying {
		return errors.New("folder keys changed; open Keybase")
	}
	// For the head the app verified, the trust root is the metadata ID the
	// app exported, a hash of the content, not the signing keys: any key of a
	// current member is accepted, and the signatures must still verify.
	anyKey, err := fs.verifiedByApp(rmds.MD)
	if err != nil {
		return err
	}
	if err := rmds.IsValidAndSigned(ctx, codecHandle, teamChecker{fs: fs, anyKey: anyKey}, extra, keybase1.OfflineAvailability_NONE); err != nil {
		if keying == tlf.TeamKeying && !anyKey {
			// The writer's key may be from a device revoked since; the app
			// can verify that.
			return fmt.Errorf("metadata verification: %w; open Keybase", err)
		}
		return fmt.Errorf("metadata verification: %w", err)
	}
	if keying == tlf.PrivateKeying {
		// IsValidAndSigned checked the last writer and user against the
		// members the metadata names; those must be the exported members,
		// and the writer's key one of theirs.
		h, err := rmds.MD.MakeBareTlfHandle(extra)
		if err != nil {
			return err
		}
		if err := fs.checkMembers(h); err != nil {
			return err
		}
		if !fs.trustedWriter(rmds.MD.LastModifyingWriter(), rmds.WriterSigInfo.VerifyingKey, anyKey) {
			return errors.New("last written from a device that is no longer trusted; open Keybase")
		}
	}
	// IsValidAndSigned checks a team writer's key; the outer signature must
	// be from a trusted device of the last modifying user too.
	if !fs.trusted(rmds.MD.GetLastModifyingUser(), rmds.SigInfo.VerifyingKey, anyKey) {
		return errors.New("last changed from a device that is no longer trusted; open Keybase")
	}
	return nil
}

// keyBundlesLocked fetches the key bundles that version 3 metadata of a
// folder with no team refers to; older metadata embeds them.
func (r *reader) keyBundlesLocked(ctx context.Context, mc *conn, md kbfsmd.RootMetadata) (kbfsmd.ExtraMetadata, error) {
	if md.Version() < kbfsmd.SegregatedKeyBundlesVer {
		return nil, nil
	}
	wkbID, rkbID := md.GetTLFWriterKeyBundleID(), md.GetTLFReaderKeyBundleID()
	res, err := keybase1.MetadataClient{Cli: mc.cli}.GetKeyBundles(ctx, keybase1.GetKeyBundlesArg{
		FolderID:       md.TlfID().String(),
		WriterBundleID: wkbID.String(),
		ReaderBundleID: rkbID.String(),
	})
	if err != nil {
		r.md.close()
		r.md = nil
		return nil, err
	}
	if res.WriterBundle.Version != int(kbfsmd.SegregatedKeyBundlesVer) ||
		res.ReaderBundle.Version != int(kbfsmd.SegregatedKeyBundlesVer) {
		return nil, fmt.Errorf("unsupported key bundle versions %d and %d",
			res.WriterBundle.Version, res.ReaderBundle.Version)
	}
	var wkb kbfsmd.TLFWriterKeyBundleV3
	if err := codecHandle.Decode(res.WriterBundle.Bundle, &wkb); err != nil {
		return nil, err
	}
	var rkb kbfsmd.TLFReaderKeyBundleV3
	if err := codecHandle.Decode(res.ReaderBundle.Bundle, &rkb); err != nil {
		return nil, err
	}
	// IsValidAndSigned checks both bundles against the IDs in md.
	return kbfsmd.NewExtraMetadataV3(wkb, rkb, false, false), nil
}

// getBlockLocked fetches, checks, decrypts and decodes one block.
func (r *reader) getBlockLocked(ctx context.Context, fs *folderState, ptr data.BlockPointer, block data.Block) error {
	bc, err := r.blockConnLocked(ctx)
	if err != nil {
		return err
	}
	res, err := keybase1.BlockClient{Cli: bc.cli}.GetBlock(ctx, kbfsblock.MakeGetBlockArg(fs.tlfID, ptr.ID, ptr.Context))
	buf, serverHalf, err := kbfsblock.ParseGetBlockRes(res, err)
	if err != nil {
		var se kbfsblock.ServerError
		if !errors.As(err, &se) {
			r.block.close()
			r.block = nil
		}
		return err
	}
	if err := kbfsblock.VerifyID(buf, ptr.ID); err != nil {
		return err
	}
	key, ok := fs.keys[ptr.KeyGen]
	if !ok {
		return fmt.Errorf("no key for generation %d; open Keybase", ptr.KeyGen)
	}
	var eb kbfscrypto.EncryptedBlock
	if err := codecHandle.Decode(buf, &eb); err != nil {
		return err
	}
	padded, err := kbfscrypto.DecryptBlock(eb, key, serverHalf)
	if err != nil {
		return err
	}
	plain, err := kbfscrypto.DepadBlock(padded)
	if err != nil {
		return err
	}
	return codecHandle.Decode(plain, block)
}

// dirEntriesLocked returns a directory's entries, following indirect blocks.
func (r *reader) dirEntriesLocked(ctx context.Context, fs *folderState, ptr data.BlockPointer) (map[string]data.DirEntry, error) {
	db, ok := r.dirCache[ptr.ID]
	if !ok {
		db = data.NewDirBlock().(*data.DirBlock)
		if err := r.getBlockLocked(ctx, fs, ptr, db); err != nil {
			return nil, err
		}
		if len(r.dirCache) > 64 {
			clear(r.dirCache)
		}
		r.dirCache[ptr.ID] = db
	}
	if !db.IsInd {
		return db.Children, nil
	}
	out := map[string]data.DirEntry{}
	for _, ip := range db.IPtrs {
		kids, err := r.dirEntriesLocked(ctx, fs, ip.BlockPointer)
		if err != nil {
			return nil, err
		}
		for name, e := range kids {
			out[name] = e
		}
	}
	return out, nil
}

// writeFileLocked writes a file's contents, following indirect blocks.
// Gaps between blocks are holes and read as zeros.
func (r *reader) writeFileLocked(ctx context.Context, fs *folderState, ptr data.BlockPointer, w io.WriterAt, off int64) error {
	fb := data.NewFileBlock().(*data.FileBlock)
	if err := r.getBlockLocked(ctx, fs, ptr, fb); err != nil {
		return err
	}
	if !fb.IsInd {
		_, err := w.WriteAt(fb.Contents, off)
		return err
	}
	for _, ip := range fb.IPtrs {
		if err := r.writeFileLocked(ctx, fs, ip.BlockPointer, w, int64(ip.Off)); err != nil {
			return err
		}
	}
	return nil
}

// folderLocked returns the configured folder holding a /keybase/... path.
func (r *reader) folderLocked(path string) (*folderState, error) {
	if r.bundle == nil {
		return nil, errors.New("fpreader: not configured; open Keybase")
	}
	for _, fs := range r.folders {
		if path != fs.path && !strings.HasPrefix(path, fs.path+"/") {
			continue
		}
		if fs.errMsg != "" {
			return nil, errors.New(fs.errMsg)
		}
		if fs.loading {
			return nil, errors.New("still loading; open Keybase")
		}
		return fs, nil
	}
	return nil, errors.New("does not exist")
}

// resolveLocked maps a /keybase/... path inside a configured folder to its
// folder and directory entry.
func (r *reader) resolveLocked(ctx context.Context, path string) (*folderState, data.DirEntry, error) {
	fs, err := r.folderLocked(path)
	if err != nil {
		return nil, data.DirEntry{}, err
	}
	entry, err := r.rootLocked(ctx, fs)
	if err != nil {
		return nil, data.DirEntry{}, err
	}
	rest := strings.Trim(strings.TrimPrefix(path, fs.path), "/")
	if rest == "" {
		return fs, entry, nil
	}
	for _, name := range strings.Split(rest, "/") {
		if entry.Type != data.Dir {
			return nil, data.DirEntry{}, errors.New("does not exist")
		}
		kids, err := r.dirEntriesLocked(ctx, fs, entry.BlockPointer)
		if err != nil {
			return nil, data.DirEntry{}, err
		}
		next, ok := kids[name]
		if !ok {
			return nil, data.DirEntry{}, errors.New("does not exist")
		}
		entry = next
	}
	return fs, entry, nil
}

type item struct {
	Name    string `json:"name"`
	IsDir   bool   `json:"isDir"`
	Size    uint64 `json:"size"`
	MtimeMs int64  `json:"mtimeMs"`
}

func toItem(name string, e data.DirEntry) item {
	return item{Name: name, IsDir: e.Type == data.Dir, Size: e.Size, MtimeMs: e.Mtime / int64(time.Millisecond)}
}

// ctxWithTimeout starts a request's deadline; callers take r.mu first, so
// waiting behind another request doesn't use it up.
func ctxWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

func plainErr(err error) error {
	if err == nil {
		return nil
	}
	// gomobile panics on some error types; hand it a plain one.
	return errors.New(err.Error())
}

// List returns the children of a /keybase/... directory as a JSON array of
// {name,isDir,size,mtimeMs}.
func List(path string) (string, error) {
	items, err := list(path)
	if err != nil {
		logf("list: %v", err)
		return "", plainErr(err)
	}
	b, err := json.Marshal(items)
	return string(b), plainErr(err)
}

func list(path string) ([]item, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, cancel := ctxWithTimeout(time.Minute)
	defer cancel()
	if path == "/keybase/private" || path == "/keybase/team" {
		items := []item{}
		for _, f := range r.folders {
			if strings.HasPrefix(f.path, path+"/") {
				items = append(items, item{Name: f.path[len(path)+1:], IsDir: true})
			}
		}
		return items, nil
	}
	fs, entry, err := r.resolveLocked(ctx, path)
	if err != nil {
		return nil, err
	}
	if entry.Type != data.Dir {
		return nil, errors.New("not a directory")
	}
	kids, err := r.dirEntriesLocked(ctx, fs, entry.BlockPointer)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(kids))
	for name, e := range kids {
		// Symlinks aren't served.
		if e.Type != data.Sym {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	items := make([]item, 0, len(names))
	for _, name := range names {
		items = append(items, toItem(name, kids[name]))
	}
	return items, nil
}

// Revision returns the revision of the verified head of the folder holding a
// /keybase/... path, the one List and Stat read. Like them, it fetches the
// head again only once the cached one is headTTL old.
func Revision(path string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, cancel := ctxWithTimeout(time.Minute)
	defer cancel()
	fs, err := r.folderLocked(path)
	if err != nil {
		return 0, plainErr(err)
	}
	if _, err := r.rootLocked(ctx, fs); err != nil {
		logf("revision: %v", err)
		return 0, plainErr(err)
	}
	return int64(fs.rootRev), nil
}

// Stat returns one /keybase/... entry as JSON.
func Stat(path string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, cancel := ctxWithTimeout(time.Minute)
	defer cancel()
	_, entry, err := r.resolveLocked(ctx, path)
	if err != nil {
		return "", plainErr(err)
	}
	b, err := json.Marshal(toItem(path[strings.LastIndex(path, "/")+1:], entry))
	return string(b), plainErr(err)
}

// Download writes a /keybase/... file to localPath.
func Download(path, localPath string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, cancel := ctxWithTimeout(10 * time.Minute)
	defer cancel()
	fs, entry, err := r.resolveLocked(ctx, path)
	if err != nil {
		return plainErr(err)
	}
	if entry.Type == data.Dir || entry.Type == data.Sym {
		return errors.New("not a file")
	}
	f, err := os.OpenFile(localPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return plainErr(err)
	}
	err = r.writeFileLocked(ctx, fs, entry.BlockPointer, f, 0)
	if err == nil {
		// Trailing holes aren't stored as blocks.
		err = f.Truncate(int64(entry.Size))
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		logf("download: %v", err)
	}
	return plainErr(err)
}

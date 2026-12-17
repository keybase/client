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
	tlfID   tlf.ID
	teamID  keybase1.TeamID
	keys    map[kbfsmd.KeyGen]kbfscrypto.TLFCryptKey

	root    data.DirEntry
	rootAt  time.Time
	writers map[keybase1.UID][]string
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
	if f.TlfID == "" {
		return &folderState{path: f.Path, loading: true}, nil
	}
	id, err := tlf.ParseID(f.TlfID)
	if err != nil {
		return nil, err
	}
	tid, err := keybase1.TeamIDFromString(f.TeamID)
	if err != nil {
		return nil, err
	}
	fs := &folderState{
		path:    f.Path,
		tlfID:   id,
		teamID:  tid,
		keys:    map[kbfsmd.KeyGen]kbfscrypto.TLFCryptKey{},
		writers: map[keybase1.UID][]string{},
	}
	for gen, k := range f.Keys {
		if len(k) != 32 {
			return nil, fmt.Errorf("bad key for generation %d", gen)
		}
		var b [32]byte
		copy(b[:], k)
		fs.keys[kbfsmd.KeyGen(gen)] = kbfscrypto.MakeTLFCryptKey(b)
	}
	for _, uid := range f.Writers {
		fs.writers[keybase1.UID(uid)] = users[uid]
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

// trusted reports whether key is one of the current device keys of uid, a
// current writer of this folder. Metadata from a revoked device or a removed
// writer is refused, even if it was written before the revocation or
// removal: telling those apart needs the merkle checks of the full client.
func (fs *folderState) trusted(uid keybase1.UID, key kbfscrypto.VerifyingKey) bool {
	return slices.Contains(fs.writers[uid], key.KID().String())
}

// teamChecker answers kbfsmd's membership questions from the folder's
// trusted writer keys.
type teamChecker struct {
	fs *folderState
}

func (c teamChecker) IsTeamWriter(_ context.Context, tid keybase1.TeamID, uid keybase1.UID,
	key kbfscrypto.VerifyingKey, _ keybase1.OfflineAvailability,
) (bool, error) {
	return tid == c.fs.teamID && c.fs.trusted(uid, key), nil
}

func (c teamChecker) NoLongerTeamWriter(context.Context, keybase1.TeamID, tlf.Type, keybase1.UID,
	kbfscrypto.VerifyingKey, keybase1.OfflineAvailability,
) (keybase1.MerkleRootV2, error) {
	return keybase1.MerkleRootV2{}, errors.New("fpreader: historical writers are not supported")
}

func (c teamChecker) IsTeamReader(_ context.Context, tid keybase1.TeamID, _ keybase1.UID,
	_ keybase1.OfflineAvailability,
) (bool, error) {
	return tid == c.fs.teamID, nil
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
	if rmds.MD.TypeForKeying() != tlf.TeamKeying {
		return data.DirEntry{}, errors.New("only team-keyed folders are supported")
	}
	checker := teamChecker{fs: fs}
	if err := rmds.IsValidAndSigned(ctx, codecHandle, checker, nil, keybase1.OfflineAvailability_NONE); err != nil {
		return data.DirEntry{}, fmt.Errorf("metadata verification: %w", err)
	}
	// IsValidAndSigned checks the writer's key; the outer signature must be
	// from a trusted device of the last modifying user too.
	if !fs.trusted(rmds.MD.GetLastModifyingUser(), rmds.SigInfo.VerifyingKey) {
		return data.DirEntry{}, errors.New("last changed from a device that is no longer trusted; open Keybase")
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
	fs.root, fs.rootAt = pmd.Dir, time.Now()
	return fs.root, nil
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

// resolveLocked maps a /keybase/... path inside a configured folder to its
// folder and directory entry.
func (r *reader) resolveLocked(ctx context.Context, path string) (*folderState, data.DirEntry, error) {
	if r.bundle == nil {
		return nil, data.DirEntry{}, errors.New("fpreader: not configured; open Keybase")
	}
	var fs *folderState
	for _, f := range r.folders {
		if path == f.path || strings.HasPrefix(path, f.path+"/") {
			fs = f
			break
		}
	}
	if fs == nil {
		return nil, data.DirEntry{}, errors.New("does not exist")
	}
	if fs.loading {
		return nil, data.DirEntry{}, errors.New("still loading; open Keybase")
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

// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

// Package fskit serves KBFS's existing Go FUSE callbacks to an FSKit extension.
// No FUSE device, mount helper or wire protocol is involved.
package fskit

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"bazil.org/fuse"
	"bazil.org/fuse/fs"
)

type filesystem interface {
	fs.FS
	fs.FSStatfser
	WithContext(context.Context) context.Context
	IsFolderList(fs.Node) bool
}

type server struct {
	// libfuse can return a cached node from Lookup. Defer its Forget
	// until competing lookups have published their references.
	lookupMu  sync.Mutex
	lookingUp int
	pending   []func()

	mu      sync.RWMutex // nodes, their references and names, next and dirty
	fs      filesystem
	nodes   map[uint64]*node
	dirty   map[uint64]fs.NodeFsyncer
	next    uint64
	aliases inodeAliases
	refresh func(string)
}

type node struct {
	fs.Node
	parent    uint64
	name      string
	synthetic bool
	inodeID   uint64 // original ID if an enumeration reserved a different one

	// Protected by server.mu. One reference per lookup or live child.
	// A listing reserves names without retaining children.
	refs  uint64
	names map[string]uint64
}

func (n *node) bind(name string, id uint64) {
	if n.names == nil {
		n.names = make(map[string]uint64)
	}
	n.names[name] = id
}

const rootID = 2 // FSItem.Identifier.rootDirectory

// KBFS inode 1 is the root. Reserve odd IDs for synthetic entries and
// names enumerated before KBFS has assigned them an inode.
func itemID(inode uint64) uint64 { return 2 * inode }

// Only the notification goroutine and the request stream share this map.
// A binding lasts until the last reference to the item is dropped.
type inodeAliases struct{ ids sync.Map }

func (a *inodeAliases) resolve(id uint64) uint64 {
	if bound, ok := a.ids.Load(id); ok {
		return bound.(uint64)
	}
	return id
}

func (s *server) node(id uint64) *node {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.nodes[id]
}

func (s *server) pathComponents(id uint64) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var names []string
	for id != rootID {
		n := s.nodes[id]
		if n == nil || s.nodes[n.parent] == nil || s.nodes[n.parent].names[n.name] != id || len(names) >= len(s.nodes) {
			return nil, syscall.ESTALE
		}
		names = append(names, n.name)
		id = n.parent
	}
	slices.Reverse(names)
	return names, nil
}

type request struct {
	Op            string
	ID            uint64
	Name, NewName string
	NewParent     uint64
	Target        string
	Offset        int64
	Length        int
	NamesOnly     bool
	Lookups       uint64
	Data          []byte `json:"-"`
	Mode          *uint32
	DeleteItem    bool
	DeleteChild   bool
	Size          *uint64
	Mtime         *int64
	Xattr, Policy string
}

type attr struct {
	ID                uint64 `json:"id"`
	Parent            uint64 `json:"parent"`
	Name              string `json:"name"`
	Kind              string `json:"kind"`
	Mode              uint32 `json:"mode"`
	Size              uint64 `json:"size"`
	Mtime             int64  `json:"mtime"`
	Ctime             int64  `json:"ctime"`
	Partial           bool   `json:"partial,omitempty"`
	HandlesQuarantine bool   `json:"handlesQuarantine"`
}

type response struct {
	Errno   syscall.Errno        `json:"errno"`
	Parent  uint64               `json:"parent,omitempty"`
	Attr    *attr                `json:"attr,omitempty"`
	Entries []attr               `json:"entries,omitempty"`
	Data    []byte               `json:"-"`
	Count   int                  `json:"count,omitempty"`
	Target  string               `json:"target,omitempty"`
	Stats   *fuse.StatfsResponse `json:"stats,omitempty"`
	Xattrs  []string             `json:"xattrs,omitempty"`
}

func errno(err error) syscall.Errno {
	var fe fuse.ErrorNumber
	var se syscall.Errno
	switch {
	case err == nil:
		return 0
	case errors.As(err, &fe):
		return syscall.Errno(fe.Errno())
	case errors.As(err, &se):
		return se
	case errors.Is(err, context.DeadlineExceeded):
		return syscall.ETIMEDOUT
	default:
		return syscall.EIO
	}
}

func checkAccess(ctx context.Context, n fs.Node, mask uint32) error {
	if access, ok := n.(fs.NodeAccesser); ok {
		return access.Access(ctx, &fuse.AccessRequest{
			Header: fuse.Header{Uid: uint32(os.Getuid())}, Mask: mask,
		})
	}
	// Synthetic files without an Access callback use their owner mode.
	var a fuse.Attr
	if err := n.Attr(ctx, &a); err != nil {
		return err
	}
	if uint32(a.Mode.Perm()>>6)&mask != mask {
		return syscall.EACCES
	}
	return nil
}

func (s *server) checkDeleteChild(ctx context.Context, dir *node) error {
	if dir == nil {
		return syscall.ESTALE
	}
	if _, ok := dir.Node.(fs.NodeRemover); !ok {
		return syscall.EPERM
	}
	// Removing a favorite or alias does not write to the shared folder.
	if s.fs.IsFolderList(dir.Node) {
		return nil
	}
	return checkAccess(ctx, dir.Node, 0o2)
}

func attributes(ctx context.Context, n *node, id uint64, name string) (*attr, error) {
	var a fuse.Attr
	if err := n.Attr(ctx, &a); err != nil {
		return nil, err
	}
	if id == 0 && a.Inode != 0 && a.Mode&os.ModeSymlink == 0 {
		id = itemID(a.Inode)
	}
	out := &attr{ID: id, Parent: n.parent, Name: name, Kind: "file", Mode: uint32(a.Mode.Perm() & 0o700), Size: a.Size}
	if h, ok := n.Node.(quarantineHandler); ok {
		out.HandlesQuarantine = h.HandlesQuarantine()
	}
	if a.Mode.IsDir() {
		out.Kind = "directory"
		// Before a TLF is loaded, Attr deliberately reports 0500.
		// Ask KBFS for the actual write access.
		if _, ok := n.Node.(fs.NodeAccesser); ok && out.Mode&0o200 == 0 && checkAccess(ctx, n.Node, 0o2) == nil {
			out.Mode |= 0o200
		}
	} else if a.Mode&os.ModeSymlink != 0 {
		out.Kind = "symlink"
		// Preserve the link's own mode. Access to its target is checked separately.
		out.Mode = uint32(a.Mode.Perm())
	}
	if !a.Mtime.IsZero() {
		out.Mtime = a.Mtime.UnixNano()
	}
	if !a.Ctime.IsZero() {
		out.Ctime = a.Ctime.UnixNano()
	}
	return out, nil
}

func (s *server) reserveIDLocked(dir *node, name string) uint64 {
	if id := dir.names[name]; id != 0 {
		return id
	}
	s.next++
	id := 2*s.next + 1
	dir.bind(name, id)
	return id
}

// No lock is held during network calls. In particular, a pending reclaim
// must not block an unrelated lookup behind a slow one.
func (s *server) beginLookup() func() {
	s.lookupMu.Lock()
	s.lookingUp++
	s.lookupMu.Unlock()
	return func() {
		s.lookupMu.Lock()
		defer s.lookupMu.Unlock()
		s.lookingUp--
		if s.lookingUp == 0 {
			for _, drop := range s.pending {
				drop()
			}
			s.pending = nil
		}
	}
}

func (s *server) child(ctx context.Context, parent uint64, name string, child fs.Node) (*attr, error) {
	defer s.beginLookup()()
	if child == nil {
		dir := s.node(parent)
		if dir == nil {
			return nil, syscall.ESTALE
		}
		lookup, ok := dir.Node.(fs.NodeRequestLookuper)
		if !ok {
			return nil, syscall.ENOTDIR
		}
		var err error
		child, err = lookup.Lookup(ctx, &fuse.LookupRequest{Name: name}, &fuse.LookupResponse{})
		if err != nil {
			return nil, err
		}
	}
	n := &node{Node: child, parent: parent, name: name}
	a, err := attributes(ctx, n, 0, name)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	dir := s.nodes[parent]
	if dir == nil {
		s.mu.Unlock()
		return nil, syscall.ESTALE
	}
	reserved := dir.names[name]
	n.synthetic = a.ID == 0
	if n.synthetic {
		// A symlink replacing a file must not inherit its live inode.
		if old := s.nodes[reserved]; old != nil && !old.synthetic {
			delete(dir.names, name)
		}
		a.ID = s.reserveIDLocked(dir, name)
	} else {
		raw := a.ID
		a.ID = s.aliases.resolve(raw)
		if s.nodes[a.ID] == nil && reserved != 0 && s.nodes[reserved] == nil && reserved != raw {
			// Honor the file ID already returned by a directory listing.
			s.aliases.ids.Store(raw, reserved)
			a.ID = reserved
		}
		if a.ID != raw {
			n.inodeID = raw
		}
	}
	if old := s.nodes[a.ID]; old != nil {
		// A second lookup must not replace an open .kbfs_error snapshot.
		_, wasHandle := old.Node.(fs.HandleReleaser)
		_, isHandle := child.(fs.HandleReleaser)
		if wasHandle && isHandle {
			s.mu.Unlock()
			a, err = attributes(ctx, old, a.ID, name)
			if err == nil {
				s.mu.Lock()
				old.refs++
				s.mu.Unlock()
			}
			return a, err
		}
	}
	oldParent := s.bindLocked(a.ID, n)
	n.refs++
	s.mu.Unlock()
	s.forget(oldParent, 1, false)
	return a, nil
}

// Both rename and lookup (after a remote rename) can move an existing
// inode. Return the old parent reference for the caller to drop after unlock.
func (s *server) bindLocked(id uint64, n *node) (drop uint64) {
	parent := s.nodes[n.parent]
	old := s.nodes[id]
	if old != nil {
		n.refs, n.names = old.refs, old.names
		if prev := s.nodes[old.parent]; prev.names[old.name] == id {
			delete(prev.names, old.name)
		}
		if old.parent != n.parent {
			drop = old.parent
		}
	}
	if old == nil || drop != 0 {
		parent.refs++
	}
	parent.bind(n.name, id)
	s.nodes[id] = n
	return drop
}

// A reclaim only covers the lookups Swift has received. A newer lookup
// may already be on its way to a different FSItem with the same ID.
func (s *server) forget(id, count uint64, keepName bool) {
	if id == 0 || count == 0 {
		return
	}
	s.lookupMu.Lock()
	defer s.lookupMu.Unlock()
	if s.lookingUp > 0 {
		s.pending = append(s.pending, func() { s.drop(id, count, keepName) })
		return
	}
	s.drop(id, count, keepName)
}

func (s *server) drop(id, count uint64, keepName bool) {
	for {
		s.mu.Lock()
		n := s.nodes[id]
		if n == nil || count > n.refs {
			s.mu.Unlock()
			return
		}
		n.refs -= count
		if n.refs > 0 || id == rootID {
			s.mu.Unlock()
			return
		}
		delete(s.nodes, id)
		if n.inodeID != 0 {
			s.aliases.ids.Delete(n.inodeID)
		}
		if parent := s.nodes[n.parent]; !keepName && parent.names[n.name] == id {
			delete(parent.names, n.name)
		}
		s.mu.Unlock()
		if f, ok := n.Node.(fs.NodeForgetter); ok {
			f.Forget()
		}
		// The parent may have been reclaimed first.
		id, count, keepName = n.parent, 1, false
	}
}

func read(ctx context.Context, node fs.Node, req request) ([]byte, error) {
	if req.Length < 0 || req.Length > 8<<20 || req.Offset < 0 {
		return nil, syscall.EINVAL
	}
	var h fs.Handle = node
	if opener, ok := node.(fs.NodeOpener); ok {
		var err error
		h, err = opener.Open(ctx, &fuse.OpenRequest{Flags: fuse.OpenReadOnly}, &fuse.OpenResponse{})
		if err != nil {
			return nil, err
		}
	}
	switch h := h.(type) {
	case fs.HandleReader:
		resp := fuse.ReadResponse{Data: make([]byte, 0, req.Length)}
		err := h.Read(ctx, &fuse.ReadRequest{Offset: req.Offset, Size: req.Length}, &resp)
		return resp.Data, err
	case fs.HandleReadAller:
		data, err := h.ReadAll(ctx)
		if err != nil || req.Offset >= int64(len(data)) {
			return nil, err
		}
		data = data[req.Offset:]
		return data[:min(len(data), req.Length)], nil
	}
	return nil, syscall.ENOTSUP
}

// Let KBFS batch data and metadata changes. Remember the affected nodes
// so a volume sync or disconnect can flush them before the next batch.
func (s *server) markDirty(id uint64, n fs.Node) {
	f, ok := n.(fs.NodeFsyncer)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dirty == nil {
		s.dirty = make(map[uint64]fs.NodeFsyncer)
	}
	// Keep the sync callback independently of the kernel's reference.
	s.dirty[id] = f
}

// Keep failed writes pending for the next volume sync.
func (s *server) syncFile(ctx context.Context, id uint64) error {
	s.mu.RLock()
	n := s.dirty[id]
	s.mu.RUnlock()
	if n == nil {
		return nil
	}
	if err := n.Fsync(ctx, &fuse.FsyncRequest{Header: fuse.Header{Pid: uint32(os.Getpid())}}); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.dirty, id)
	s.mu.Unlock()
	return nil
}

func (s *server) handle(ctx context.Context, r request, out *response) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ctx = s.fs.WithContext(ctx)
	if r.Op == "forget" {
		s.forget(r.ID, r.Lookups, false)
		return nil
	}
	item := s.node(r.ID)
	if item == nil {
		return syscall.ESTALE
	}
	n := item.Node
	for _, name := range []string{r.Name, r.NewName} {
		if name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
			return syscall.EINVAL
		}
	}
	switch r.Op {
	case "access":
		return s.access(ctx, item, r)
	case "sync":
		return s.syncVolume(ctx)
	case "release":
		return release(ctx, n)
	case "refresh":
		return s.refreshItem(r.ID)
	case "getxattr", "setxattr", "listxattr":
		return xattr(ctx, n, r, out)
	case "statfs":
		return s.statfs(ctx, out)
	case "getattr":
		out.Attr, err = attributes(ctx, item, r.ID, "")
		return err
	case "lookup":
		return s.lookup(ctx, r, out)
	case "readdir":
		return s.readDir(ctx, item, r, out)
	case "readlink":
		return readlink(ctx, n, out)
	case "read":
		out.Data, err = read(ctx, n, r)
		return err
	case "write":
		return s.write(ctx, n, r, out)
	case "setattr":
		return s.setattr(ctx, item, r, out)
	case "create", "mkdir", "symlink":
		return s.create(ctx, n, r, out)
	case "remove", "rmdir":
		return s.remove(ctx, n, r)
	case "rename":
		return s.rename(ctx, n, r)
	default:
		return syscall.ENOTSUP
	}
}

func (s *server) access(ctx context.Context, item *node, r request) error {
	if r.Mode == nil || *r.Mode&^0o7 != 0 {
		return syscall.EINVAL
	}
	if *r.Mode != 0 {
		if err := checkAccess(ctx, item.Node, *r.Mode); err != nil {
			return err
		}
	}
	if r.DeleteItem {
		if err := s.checkDeleteChild(ctx, s.node(item.parent)); err != nil {
			return err
		}
	}
	if r.DeleteChild {
		return s.checkDeleteChild(ctx, item)
	}
	return nil
}

func (s *server) syncVolume(ctx context.Context) error {
	var firstErr error
	s.mu.RLock()
	ids := slices.Collect(maps.Keys(s.dirty))
	s.mu.RUnlock()
	for _, id := range ids {
		if err := s.syncFile(ctx, id); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func release(ctx context.Context, n fs.Node) error {
	if h, ok := n.(fs.HandleReleaser); ok {
		return h.Release(ctx, &fuse.ReleaseRequest{})
	}
	return nil
}

func (s *server) refreshItem(id uint64) error {
	names, err := s.pathComponents(id)
	if err != nil {
		return err
	}
	s.refresh(filepath.Join(names...))
	return nil
}

func (s *server) statfs(ctx context.Context, out *response) error {
	out.Stats = &fuse.StatfsResponse{}
	return s.fs.Statfs(ctx, &fuse.StatfsRequest{Header: fuse.Header{Pid: uint32(os.Getpid())}}, out.Stats)
}

func (s *server) lookup(ctx context.Context, r request, out *response) (err error) {
	if r.Name == "" {
		return syscall.EINVAL
	}
	out.Attr, err = s.child(ctx, r.ID, r.Name, nil)
	return err
}

func (s *server) readDir(ctx context.Context, item *node, r request, out *response) error {
	out.Parent = item.parent
	dir, ok := item.Node.(fs.HandleReadDirAller)
	if !ok {
		return syscall.ENOTDIR
	}
	entries, err := dir.ReadDirAll(ctx)
	if err != nil {
		return err
	}
	// Dir.ReadDirAll iterates a map. Cookies need a reproducible order.
	slices.SortFunc(entries, func(a, b fuse.Dirent) int { return strings.Compare(a.Name, b.Name) })
	out.Entries = make([]attr, 0, len(entries))
	for _, e := range entries {
		if !r.NamesOnly {
			a, err := s.child(ctx, r.ID, e.Name, nil)
			if err == nil {
				s.forget(a.ID, 1, true)
				out.Entries = append(out.Entries, *a)
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errno(err) == syscall.ENOENT {
				continue
			}
		}
		// ReadDirAll already gave us the name and type. A failure
		// identifying one favorite must not hide the other entries.
		kind := "file"
		switch e.Type {
		case fuse.DT_Dir:
			kind = "directory"
		case fuse.DT_Link:
			kind = "symlink"
		}
		s.mu.Lock()
		id := s.reserveIDLocked(s.nodes[r.ID], e.Name)
		s.mu.Unlock()
		out.Entries = append(out.Entries, attr{ID: id, Parent: r.ID, Name: e.Name, Kind: kind, Partial: true})
	}
	return nil
}

func readlink(ctx context.Context, n fs.Node, out *response) (err error) {
	link, ok := n.(fs.NodeReadlinker)
	if !ok {
		return syscall.EINVAL
	}
	out.Target, err = link.Readlink(ctx, &fuse.ReadlinkRequest{})
	return err
}

func (s *server) write(ctx context.Context, n fs.Node, r request, out *response) error {
	writer, ok := n.(fs.HandleWriter)
	if !ok {
		return syscall.EACCES
	}
	if r.Offset < 0 {
		return syscall.EINVAL
	}
	var resp fuse.WriteResponse
	if err := writer.Write(ctx, &fuse.WriteRequest{Offset: r.Offset, Data: r.Data}, &resp); err != nil {
		return err
	}
	out.Count = resp.Size
	if resp.Size > 0 {
		s.markDirty(r.ID, n)
	}
	return nil
}

func (s *server) setattr(ctx context.Context, item *node, r request, out *response) (err error) {
	n := item.Node
	set, ok := n.(fs.NodeSetattrer)
	if !ok {
		// O_TRUNC precedes a write to a KBFS control file. These
		// zero-length nodes act only on Write and have no Setattr.
		_, writable := n.(fs.HandleWriter)
		if !writable || r.Size == nil || *r.Size != 0 || r.Mode != nil || r.Mtime != nil {
			return syscall.ENOTSUP
		}
		out.Attr, err = attributes(ctx, item, r.ID, "")
		if err == nil && (out.Attr.Kind != "file" || out.Attr.Size != 0) {
			return syscall.ENOTSUP
		}
		return err
	}
	var req fuse.SetattrRequest
	if r.Size != nil {
		req.Valid |= fuse.SetattrSize
		req.Size = *r.Size
	}
	if r.Mode != nil {
		req.Valid |= fuse.SetattrMode
		req.Mode = os.FileMode(*r.Mode)
	}
	if r.Mtime != nil {
		req.Valid |= fuse.SetattrMtime
		req.Mtime = time.Unix(0, *r.Mtime)
	}
	if err := set.Setattr(ctx, &req, &fuse.SetattrResponse{}); err != nil {
		return err
	}
	s.markDirty(r.ID, n)
	out.Attr, err = attributes(ctx, item, r.ID, "")
	return err
}

func (s *server) create(ctx context.Context, n fs.Node, r request, out *response) error {
	defer s.beginLookup()()
	if r.Mode == nil || r.Name == "" {
		return syscall.EINVAL
	}
	var child fs.Node
	var err error
	switch r.Op {
	case "symlink":
		dir, ok := n.(fs.NodeSymlinker)
		if !ok {
			return syscall.ENOTSUP
		}
		child, err = dir.Symlink(ctx, &fuse.SymlinkRequest{NewName: r.Name, Target: r.Target})
	case "mkdir":
		dir, ok := n.(fs.NodeMkdirer)
		if !ok {
			return syscall.EACCES
		}
		child, err = dir.Mkdir(ctx, &fuse.MkdirRequest{Name: r.Name, Mode: os.FileMode(*r.Mode)})
	case "create":
		// Opening a virtual control file can make macOS create an
		// AppleDouble file. That write alone would make .kbfs_unstage
		// refuse to run because the folder has unsynced changes.
		if name, ok := strings.CutPrefix(r.Name, "._"); ok && strings.HasPrefix(name, ".kbfs_") {
			s.mu.RLock()
			control := s.nodes[s.nodes[r.ID].names[name]]
			s.mu.RUnlock()
			if control != nil && control.synthetic {
				return syscall.ENOTSUP
			}
		}
		dir, ok := n.(fs.NodeCreater)
		if !ok {
			return syscall.EACCES
		}
		// FSKit doesn't pass open flags here. KBFS already rejects
		// existing names. Forcing O_EXCL would pull remote updates
		// instead of allowing a concurrent create to be merged.
		child, _, err = dir.Create(ctx, &fuse.CreateRequest{
			Name: r.Name, Mode: os.FileMode(*r.Mode), Flags: fuse.OpenCreate | fuse.OpenReadWrite,
		}, &fuse.CreateResponse{})
	}
	if err != nil {
		return err
	}
	// The name exists now, even if reading attributes fails.
	s.markDirty(r.ID, n)
	out.Attr, err = s.child(ctx, r.ID, r.Name, child)
	return err
}

func (s *server) remove(ctx context.Context, n fs.Node, r request) error {
	if r.Name == "" {
		return syscall.EINVAL
	}
	dir, ok := n.(fs.NodeRemover)
	if !ok {
		return syscall.EACCES
	}
	req := &fuse.RemoveRequest{Name: r.Name, Dir: r.Op == "rmdir"}
	if s.fs.IsFolderList(n) {
		// Unfavoriting leaves the folder and its children intact.
		return dir.Remove(ctx, req)
	}
	if err := dir.Remove(ctx, req); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.nodes[r.ID].names, r.Name)
	s.mu.Unlock()
	s.markDirty(r.ID, n)
	return nil
}

func (s *server) rename(ctx context.Context, n fs.Node, r request) error {
	if r.Name == "" || r.NewName == "" {
		return syscall.EINVAL
	}
	dir, ok := n.(fs.NodeRenamer)
	if !ok {
		return syscall.EACCES
	}
	dst := s.node(r.NewParent)
	if dst == nil {
		return syscall.ESTALE
	}
	s.mu.RLock()
	id := s.nodes[r.ID].names[r.Name]
	src := s.nodes[id]
	s.mu.RUnlock()
	if src == nil {
		return syscall.ENOENT
	}
	if err := dir.Rename(ctx, &fuse.RenameRequest{OldName: r.Name, NewName: r.NewName}, dst.Node); err != nil {
		return err
	}
	s.mu.Lock()
	var oldParent uint64
	if current := s.nodes[id]; current != nil {
		moved := *current
		moved.parent, moved.name = r.NewParent, r.NewName
		oldParent = s.bindLocked(id, &moved)
	}
	s.mu.Unlock()
	s.forget(oldParent, 1, false)
	// Both directories are in the same folder branch. Fsync covers both.
	s.markDirty(r.ID, n)
	return nil
}

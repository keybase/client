// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package libfuse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"bazil.org/fuse/fs"
	"github.com/keybase/client/go/kbfs/libcontext"
	"github.com/keybase/client/go/kbfs/libfs"
	"github.com/keybase/client/go/kbfs/libkbfs"
	"github.com/keybase/client/go/kbfs/tlf"
	"github.com/keybase/client/go/logger"
	kbmount "github.com/keybase/client/go/mounter"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// On Darwin, os.File.Sync calls runtime.fcntl without notifying the Go
// scheduler. A GC during that call can stop the very server that must reply
// to it, since these tests serve the mount in-process. Issue the same full
// sync through x/sys, which lets the scheduler run while fcntl blocks.
func syncMountedFile(f *os.File) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var syncErr error
	err = conn.Control(func(fd uintptr) {
		for {
			_, syncErr = unix.FcntlInt(fd, unix.F_FULLFSYNC, 0)
			if errors.Is(syncErr, unix.ENOTSUP) {
				syncErr = unix.Fsync(int(fd))
			}
			if !errors.Is(syncErr, unix.EINTR) {
				return
			}
		}
	})
	if err != nil {
		return err
	}
	return syncErr
}

// Opt in only when the signed KeybaseFS extension is registered and enabled.
func makeFS(ctx context.Context, t testing.TB, config *libkbfs.ConfigLocal) (*testMount, *FS, func()) {
	t.Helper()
	if os.Getenv("KBFS_TEST_FSKIT") != "1" {
		return makeFuseFS(ctx, t, config)
	}
	dir, err := os.MkdirTemp("", "kbfs-test-")
	require.NoError(t, err)
	// Never recursively clean up a mount point if unmounting failed.
	t.Cleanup(func() { _ = os.Remove(dir) })
	if config.XattrStore() == nil {
		config.SetStorageRoot(t.TempDir())
		require.NoError(t, config.MakeBlockMetadataStoreIfNotExists())
	}
	filesys := NewFS(config, nil, false, PlatformParams{UseFSKit: true})
	// Like makeFuseFS, cancel only notifications. The mount must keep
	// serving requests through the final sync during unmount.
	m, err := filesys.newFSKitMount(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	notifyCtx, cancel := context.WithCancel(t.Context())
	filesys.LaunchNotificationProcessor(notifyCtx)
	if err := m.Mount(); err != nil {
		cancel()
		m.Close()
		t.Fatal(err)
	}
	closeMount := func() {
		// A refresh queued just before shutdown may still hold the directory.
		require.Eventually(t, func() bool { return m.Unmount() == nil }, 5*time.Second, 20*time.Millisecond, "unmount %s", dir)
		m.Close()
	}
	return &testMount{Dir: dir, Close: closeMount, hasInvalidate: true, watchGrowth: watchGrowth}, filesys, cancel
}

// Wait for the kernel to report bytes beyond the old EOF. Polling the file
// with stat or read could refresh the vnode and hide a missed invalidation.
func watchGrowth(t *testing.T, f *os.File) func() {
	t.Helper()
	_, err := f.Seek(0, io.SeekEnd)
	require.NoError(t, err)
	kq, err := unix.Kqueue()
	require.NoError(t, err)
	t.Cleanup(func() { _ = unix.Close(kq) })
	events := []unix.Kevent_t{{
		Ident: uint64(f.Fd()), Filter: unix.EVFILT_READ, Flags: unix.EV_ADD | unix.EV_CLEAR,
	}}
	_, err = unix.Kevent(kq, events, nil, nil)
	require.NoError(t, err)
	return func() {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			timeout := unix.NsecToTimespec(max(0, time.Until(deadline).Nanoseconds()))
			n, err := unix.Kevent(kq, nil, events, &timeout)
			if err == unix.EINTR {
				continue
			}
			require.NoError(t, err)
			require.Equal(t, 1, n, "no read event after local write")
			require.Positive(t, events[0].Data)
			return
		}
	}
}

func TestFSKitMountDetection(t *testing.T) {
	if os.Getenv("KBFS_TEST_FSKIT") != "1" {
		t.Skip("requires a mounted FSKit volume")
	}
	ctx := libcontext.BackgroundContextWithCancellationDelayer()
	defer testCleanupDelayer(ctx, t)
	config := libkbfs.MakeTestConfigOrBust(t, "alice")
	defer libkbfs.CheckConfigAndShutdown(ctx, t, config)
	mnt, _, cancel := makeFS(ctx, t, config)
	defer mnt.Close()
	defer cancel()
	log := logger.NewTestLogger(t)
	mounted, err := kbmount.IsMounted(mnt.Dir, log)
	require.NoError(t, err)
	require.True(t, mounted)
	mounted, err = kbmount.IsMounted(filepath.Join(mnt.Dir, PrivateName), log)
	require.NoError(t, err)
	require.False(t, mounted)

	source, err := kbmount.FSKitMountSource(mnt.Dir)
	require.NoError(t, err)
	require.NotEmpty(t, source)
	// Neither a stale reference nor a second KBFS process may evict a
	// live volume, even if it was started with -mount-type=force.
	require.ErrorIs(t, kbmount.UnmountFSKit(mnt.Dir, source+"old", true), unix.ESTALE)
	require.ErrorIs(t, recoverFSKitMount(mnt.Dir), unix.EBUSY)
	require.NoError(t, kbmount.UnmountFSKit(mnt.Dir, source, false))
	source, err = kbmount.FSKitMountSource(mnt.Dir)
	require.NoError(t, err)
	require.Empty(t, source)
}

func TestFSKitQuarantine(t *testing.T) {
	if os.Getenv("KBFS_TEST_FSKIT") != "1" {
		t.Skip("requires a mounted FSKit volume")
	}
	ctx := libcontext.BackgroundContextWithCancellationDelayer()
	defer testCleanupDelayer(ctx, t)
	alice := libkbfs.MakeTestConfigOrBust(t, "alice", "bob")
	defer libkbfs.CheckConfigAndShutdown(ctx, t, alice)
	bob := libkbfs.ConfigAsUser(alice, "bob")
	defer libkbfs.CheckConfigAndShutdown(ctx, t, bob)
	m1, fs1, cancel1 := makeFS(ctx, t, alice)
	defer m1.Close()
	defer cancel1()
	m2, fs2, cancel2 := makeFS(ctx, t, bob)
	defer m2.Close()
	defer cancel2()

	// As the only writer, Alice gets macOS's normal xattr handling.
	private := filepath.Join(m1.Dir, PrivateName, "alice", "download")
	require.NoError(t, os.WriteFile(private, []byte("private"), 0o600))
	const marker = "0081;673bcc01;Test;"
	require.NoError(t, unix.Setxattr(private, quarantineXattrName, []byte(marker), 0))
	var buf [128]byte
	n, err := unix.Getxattr(private, quarantineXattrName, buf[:])
	require.NoError(t, err)
	require.Equal(t, marker, string(buf[:n]))

	const folder = "alice,bob"
	path := filepath.Join(PrivateName, folder, "download")
	first := filepath.Join(m1.Dir, path)
	second := filepath.Join(m2.Dir, path)
	checkDefault := func(name string) {
		t.Helper()
		var buf [128]byte
		n, err := unix.Getxattr(name, quarantineXattrName, buf[:])
		require.NoError(t, err)
		require.Contains(t, string(buf[:n]), quarantineAgentName)
	}

	// Removing quarantine on the writer's Mac doesn't clear it for Bob.
	require.NoError(t, os.WriteFile(first, []byte("first"), 0o600))
	syncFilename(t, first)
	checkDefault(first)
	require.NoError(t, unix.Removexattr(first, quarantineXattrName))
	_, err = unix.Getxattr(first, quarantineXattrName, nil)
	require.ErrorIs(t, err, unix.ENOATTR)
	syncAll(t, folder, tlf.Private, fs1)
	syncFolderToServer(t, folder, fs2)
	checkDefault(second)

	// Alice's local decision doesn't apply to Bob's replacement.
	tmp := second + ".new"
	require.NoError(t, os.WriteFile(tmp, []byte("second"), 0o600))
	require.NoError(t, os.Rename(tmp, second))
	syncAll(t, folder, tlf.Private, fs2)
	syncFolderToServer(t, folder, fs1)
	data, err := os.ReadFile(first)
	require.NoError(t, err)
	require.Equal(t, "second", string(data))
	checkDefault(first)
}

func TestFSKitBinaryIO(t *testing.T) {
	if os.Getenv("KBFS_TEST_FSKIT") != "1" {
		t.Skip("requires a mounted FSKit volume")
	}
	ctx := libcontext.BackgroundContextWithCancellationDelayer()
	defer testCleanupDelayer(ctx, t)
	config := libkbfs.MakeTestConfigOrBust(t, "alice")
	// This write exceeds the dirty block cache. Use the same background
	// flusher as a real mount so a later chunk can get write permission.
	config.SetDoBackgroundFlushes(true)
	defer libkbfs.CheckConfigAndShutdown(ctx, t, config)
	mnt, _, cancel := makeFS(ctx, t, config)
	defer mnt.Close()
	defer cancel()

	name := filepath.Join(mnt.Dir, PrivateName, "alice", "binary")
	// Cross pipe and filesystem block boundaries with a short final chunk.
	data := bytes.Repeat([]byte{0, 0xff, '\n', '\r', 0x80}, 256*1024+1)
	require.NoError(t, os.WriteFile(name, data, 0o600))
	syncFilename(t, name)
	got, err := os.ReadFile(name)
	require.NoError(t, err)
	require.True(t, bytes.Equal(data, got), "binary file contents changed")

	const key = "com.keybase.test.binary"
	for _, value := range [][]byte{data[:8193], {}} {
		require.NoError(t, unix.Setxattr(name, key, value, 0))
		buf := make([]byte, len(value)+1)
		n, err := unix.Getxattr(name, key, buf)
		require.NoError(t, err)
		require.Equal(t, value, buf[:n])
	}
	require.NoError(t, unix.Removexattr(name, key))
	_, err = unix.Getxattr(name, key, nil)
	require.ErrorIs(t, err, unix.ENOATTR)
}

func TestFSKitWriteSync(t *testing.T) {
	if os.Getenv("KBFS_TEST_FSKIT") != "1" {
		t.Skip("requires a mounted FSKit volume")
	}
	ctx := libcontext.BackgroundContextWithCancellationDelayer()
	defer testCleanupDelayer(ctx, t)
	config := libkbfs.MakeTestConfigOrBust(t, "alice")
	defer libkbfs.CheckConfigAndShutdown(ctx, t, config)
	mnt, _, cancel := makeFS(ctx, t, config)
	defer mnt.Close()
	defer cancel()

	// Test configs disable the background flusher, so only the mount
	// can make these writes clean.
	root := libkbfs.GetRootNodeOrBust(ctx, t, config, "alice", tlf.Private)
	dirty := func() bool {
		t.Helper()
		status, _, err := config.KBFSOps().FolderStatus(ctx, root.GetFolderBranch())
		require.NoError(t, err)
		return len(status.DirtyPaths) != 0
	}
	f, err := os.Create(filepath.Join(mnt.Dir, PrivateName, "alice", "batch"))
	require.NoError(t, err)
	defer f.Close()
	for range 3 {
		_, err = f.WriteString("chunk")
		require.NoError(t, err)
	}
	require.True(t, dirty(), "writes should be batched")
	require.NoError(t, syncMountedFile(f))
	require.False(t, dirty(), "fsync should flush before returning")

	// A sync on a clean file also flushes pending directory changes.
	dir := filepath.Join(filepath.Dir(f.Name()), "dest")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.True(t, dirty(), "mkdir should be batched")
	require.NoError(t, syncMountedFile(f))
	require.False(t, dirty())
	moved := filepath.Join(dir, "moved")
	require.NoError(t, os.Rename(f.Name(), moved))
	require.True(t, dirty(), "rename should be batched")
	require.NoError(t, syncMountedFile(f))
	require.False(t, dirty(), "fsync should flush both directories")

	_, err = f.WriteString("last")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.True(t, dirty(), "close should leave writes for the background flusher")
	syncFilename(t, moved)
	require.False(t, dirty(), "fsync after reopening should flush outstanding writes")
}

func TestFSKitTailAcrossMounts(t *testing.T) {
	if os.Getenv("KBFS_TEST_FSKIT") != "1" {
		t.Skip("requires a mounted FSKit volume")
	}
	ctx := libcontext.BackgroundContextWithCancellationDelayer()
	defer testCleanupDelayer(ctx, t)
	writer := libkbfs.MakeTestConfigOrBust(t, "alice")
	defer libkbfs.CheckConfigAndShutdown(ctx, t, writer)
	mnt1, _, cancel1 := makeFS(ctx, t, writer)
	defer mnt1.Close()
	defer cancel1()
	reader := libkbfs.ConfigAsUser(writer, "alice")
	defer libkbfs.CheckConfigAndShutdown(ctx, t, reader)
	mnt2, fs2, cancel2 := makeFS(ctx, t, reader)
	defer mnt2.Close()
	defer cancel2()

	name := filepath.Join(PrivateName, "alice", "log")
	path := filepath.Join(mnt1.Dir, name)
	require.NoError(t, os.WriteFile(path, []byte("ready\n"), 0o600))
	syncFilename(t, path)
	syncFolderToServer(t, "alice", fs2)

	// Only tail may touch the reader's file. Even stat can wake it up.
	tailCtx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	cmd := exec.CommandContext(tailCtx, "/usr/bin/tail", "-f", filepath.Join(mnt2.Dir, name))
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	defer func() {
		stop()
		_ = cmd.Wait()
	}()
	lines := bufio.NewReader(stdout)
	expectLine := func(want string) {
		t.Helper()
		line, err := lines.ReadString('\n')
		require.NoError(t, err, "waiting for tail to print %q", want)
		require.Equal(t, want, line)
	}
	expectLine("ready\n")
	for _, line := range []string{"first\n", "second\n"} {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		require.NoError(t, err)
		_, err = f.WriteString(line)
		syncAndClose(t, f)
		require.NoError(t, err)
		syncFolderToServer(t, "alice", fs2)
		expectLine(line)
	}
	stop()
	extra, err := io.ReadAll(lines)
	require.NoError(t, err)
	require.Empty(t, extra, "tail printed duplicate data")
}

func TestFSKitErrorFileSnapshot(t *testing.T) {
	if os.Getenv("KBFS_TEST_FSKIT") != "1" {
		t.Skip("requires a mounted FSKit volume")
	}
	ctx := libcontext.BackgroundContextWithCancellationDelayer()
	defer testCleanupDelayer(ctx, t)
	config := libkbfs.MakeTestConfigOrBust(t, "alice")
	config.SetReporter(libkbfs.NewReporterSimple(config.Clock(), 0))
	defer libkbfs.CheckConfigAndShutdown(ctx, t, config)
	mnt, _, cancel := makeFS(ctx, t, config)
	defer mnt.Close()
	defer cancel()

	name := filepath.Join(mnt.Dir, libfs.ErrorFileName)
	later := errors.New("reported after stat")
	func() {
		f, err := os.Open(name)
		require.NoError(t, err)
		defer f.Close()
		before, err := f.Stat()
		require.NoError(t, err)
		config.Reporter().ReportErr(ctx, "", tlf.Private, libkbfs.ReadMode, later)
		data, err := io.ReadAll(f)
		require.NoError(t, err)
		require.Equal(t, before.Size(), int64(len(data)))
		require.True(t, json.Valid(data))
		require.NotContains(t, string(data), later.Error())
	}()
	// Reopening must refresh both the bytes and the kernel's file size.
	testForErrorText(t, name, later, "root")
	// A plain stat has no matching close and must not pin an old snapshot.
	_, err := os.Stat(name)
	require.NoError(t, err)
	latest := errors.New("reported before open")
	config.Reporter().ReportErr(ctx, "", tlf.Private, libkbfs.ReadMode, latest)
	testForErrorText(t, name, latest, "root")
}

func TestFSKitFolderListPermissions(t *testing.T) {
	if os.Getenv("KBFS_TEST_FSKIT") != "1" {
		t.Skip("requires a mounted FSKit volume")
	}
	ctx := libcontext.BackgroundContextWithCancellationDelayer()
	defer testCleanupDelayer(ctx, t)
	config := libkbfs.MakeTestConfigOrBust(t, "alice", "bob")
	defer libkbfs.CheckConfigAndShutdown(ctx, t, config)
	mnt, _, cancel := makeFS(ctx, t, config)
	defer mnt.Close()
	defer cancel()

	for _, name := range []string{PrivateName, PublicName, TeamName} {
		dir := filepath.Join(mnt.Dir, name)
		require.ErrorIs(t, unix.Access(dir, unix.W_OK), os.ErrPermission)
		require.ErrorIs(t, os.WriteFile(filepath.Join(dir, ".file"), nil, 0o600), os.ErrPermission)
		require.ErrorIs(t, os.Mkdir(filepath.Join(dir, ".dir"), 0o700), os.ErrPermission)
	}

	// A reader can unfavorite the folder but cannot delete its contents.
	folder := filepath.Join(PrivateName, "alice#bob")
	writerFile := filepath.Join(mnt.Dir, folder, "file")
	require.NoError(t, os.WriteFile(writerFile, []byte("hello"), 0o600))
	syncFilename(t, writerFile)
	reader := libkbfs.ConfigAsUser(config, "bob")
	defer libkbfs.CheckConfigAndShutdown(ctx, t, reader)
	other, _, cancelOther := makeFS(ctx, t, reader)
	defer other.Close()
	defer cancelOther()
	dir := filepath.Join(other.Dir, folder)
	file := filepath.Join(dir, "file")
	require.ErrorIs(t, os.Remove(file), os.ErrPermission)
	// Even a read-only member can change quarantine on this Mac.
	const marker = "0081;673bcc01;Keybase;"
	require.NoError(t, unix.Setxattr(file, quarantineXattrName, []byte(marker), 0))
	require.NoError(t, unix.Rmdir(dir))
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "hello", string(data))
	buf := make([]byte, len(marker))
	n, err := unix.Getxattr(file, quarantineXattrName, buf)
	require.NoError(t, err)
	require.Equal(t, marker, string(buf[:n]))
}

type changeNode struct{ libkbfs.Node }

func (n *changeNode) GetID() libkbfs.NodeID  { return n }
func (*changeNode) ParentID() libkbfs.NodeID { return nil }

func TestFSKitChangeNotifications(t *testing.T) {
	ctx := t.Context()
	var invalidated []fs.Node
	filesystem := &FS{
		notifications: libfs.NewFSNotifications(logger.NewTestLogger(t)),
		invalidateFSKit: func(n fs.Node) {
			invalidated = append(invalidated, n)
		},
	}
	filesystem.LaunchNotificationProcessor(ctx)
	file, dir := &File{inode: 4}, &Dir{inode: 5}
	a, b := &changeNode{}, &changeNode{}
	folder := &Folder{fs: filesystem, nodes: map[libkbfs.NodeID]fs.Node{a: file, b: dir}}
	changes := []libkbfs.NodeChange{{Node: b}, {Node: a}, {Node: &changeNode{}}}

	// Writes through the mount itself and background syncs should not
	// invalidate the item being written.
	self := context.WithValue(ctx, libfs.CtxAppIDKey, filesystem)
	folder.LocalChange(self, a, libkbfs.WriteRange{})
	folder.BatchChanges(self, changes, nil)
	folder.BatchChanges(context.WithValue(ctx, libkbfs.CtxBackgroundSyncKey, true), changes, nil)
	filesystem.NotificationGroupWait()
	require.Empty(t, invalidated)

	// A local SimpleFS write and a remote batch both reach the volume.
	folder.LocalChange(ctx, a, libkbfs.WriteRange{Len: 3})
	folder.BatchChanges(ctx, changes, nil)
	filesystem.NotificationGroupWait()
	require.Equal(t, []fs.Node{file, dir, file}, invalidated)
}

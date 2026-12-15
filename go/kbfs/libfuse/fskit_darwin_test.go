// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

package libfuse

import (
	"bufio"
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
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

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
	filesys := NewFS(config, nil, false, PlatformParams{UseFSKit: true})
	serveCtx, cancel := context.WithCancel(t.Context())
	m, err := filesys.newFSKitMount(serveCtx, dir, t.TempDir())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	filesys.LaunchNotificationProcessor(serveCtx)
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
	require.NoError(t, os.WriteFile(filepath.Join(mnt.Dir, folder, "file"), []byte("hello"), 0o600))
	reader := libkbfs.ConfigAsUser(config, "bob")
	defer libkbfs.CheckConfigAndShutdown(ctx, t, reader)
	other, _, cancelOther := makeFS(ctx, t, reader)
	defer other.Close()
	defer cancelOther()
	dir := filepath.Join(other.Dir, folder)
	file := filepath.Join(dir, "file")
	require.ErrorIs(t, os.Remove(file), os.ErrPermission)
	const key = "io.keybase.test"
	require.NoError(t, unix.Setxattr(file, key, []byte("tag"), 0))
	require.NoError(t, unix.Rmdir(dir))
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "hello", string(data))
	buf := make([]byte, 16)
	n, err := unix.Getxattr(file, key, buf)
	require.NoError(t, err)
	require.Equal(t, "tag", string(buf[:n]))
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

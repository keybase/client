# KeybaseFS on macOS

KeybaseFS is an FSKit extension inside `Keybase.app`. It forwards file operations over two private named pipes to the existing KBFS Go callbacks. The FSKit mount uses Apple's `/sbin/mount -F -t kbfs`. It needs macOS 27 or later and uses no macFUSE library, mount helper, or kernel extension.

Each request and reply starts with `KBF2` and three little-endian 32-bit fields giving the request ID, metadata length and payload length. JSON metadata comes first, followed by raw file or extended attribute bytes. Rebuild the extension and KBFS together. The versioned request pipe (`requests-v2`) prevents older versions from reading the new format. This protocol is local to the Mac and does not change the shared KBFS format.

The extension matches replies by ID, so a slow read can finish after an unrelated lookup. Up to 16 requests can be in flight. File reads and mutations each have a limit of 12 so that neither can fill the entire window on its own. KBFS orders conflicting operations on the same item by arrival, coordinates renames with path lookups, and treats a volume sync as a barrier for mutations. Each pipe still carries one complete frame at a time.

As with kbfuse, closing a file leaves its writes eligible for batching by the KBFS background flusher. Use `fsync` to wait for pending writes and report errors. Unmount and bridge disconnect also attempt to flush outstanding writes. With journaling enabled, a successful sync commits to the local journal. Uploads can continue in the background.

KBFS sends changes from other clients and the local Keybase service over a third pipe. The extension uses `FSVolume.DataCacheHandler` and `setCacheState` with `.pushInvalidate` to clear cached data, attributes, and directory names for each affected item. Keeping notifications separate lets the kernel issue requests while a flush is in progress.

For an open file, the extension then asks KBFS to queue a single `stat` through the mount. This updates the kernel's file size and wakes readers waiting in `kqueue` when the file grows. The lookup runs on the notification queue because it can call back into the extension.

## Node lifetime

[Volume.swift](Volume.swift) reuses one `FSItem` per live file ID. A file can stay cached after the last close. When `tryReclaim` succeeds, Swift removes the item and sends Go one `forget` with the number of lookup and create replies it received for that item. The root stays live until unmount.

Why send a count? Suppose Go has answered three lookups for the same file, but Swift has received only two replies. Reclaiming the old item drops two references. The third keeps the node alive for the reply still in flight.

[The Go server](../../go/kbfs/libfuse/internal/fskit/server_darwin.go) also keeps a parent reference for each live child so it can reconstruct the path after FSKit reclaims the parent. Moving a child transfers that reference. A directory listing can reserve an ID for a name without keeping the child alive.

When the last reference goes away, Go removes the node and its inode alias, calls the underlying `Forget` callback if present, and releases the parent reference. Pending writes keep their own sync callbacks.

KBFS can return a cached node before the bridge has counted the new reference. To cover that gap, Go queues cleanup until all active lookups and creates finish. Continuous overlapping lookups can grow the queue until there is a pause.

## Paths on macOS

FSKit mounts at `/Volumes/Keybase (<macOS username>)` by default. It does **not** provide the system-wide `/keybase` or `/Volumes/Keybase` paths. The old redirector uses kbfuse and selects a volume for each calling user. A single machine-wide symlink cannot preserve that behavior.

For Finder, use **Go to Folder** with the per-user path. In shell scripts that use the default mount, quote the path and check the mount before writing.

```sh
kbfs="/Volumes/Keybase ($(id -un))"
head -c 1 "$kbfs/.kbfs_error" >/dev/null || exit 1
ls "$kbfs/private"
```

For scripts that use the Keybase CLI, `keybase fs ls /keybase/private` works without a local mount. The CLI interprets `/keybase` as a KBFS path. Other programs and absolute symlinks referencing `/keybase` still need the redirector.

## Extended attributes

FSKit uses the same `com.apple.quarantine` handler as kbfuse. In team folders and folders where another user can write, KBFS supplies a default quarantine value and stores changes locally by block ID. Clearing quarantine on one Mac leaves it in place on other Macs. Replacing the file with new content gives it a fresh quarantine decision.

macOS handles all other extended attributes, and also handles quarantine when you're the only writer in a non-team folder. It can create AppleDouble (`._`) files even for ordinary copies. KBFS syncs those files like any other file, so they're visible on Windows and Linux.

## Building

Build the `KeybaseFS` scheme in `KBFSKit.xcodeproj` with Xcode 27. The extension ID is `keybase.Electron.KeybaseFS`. The signing profile for that ID must authorize the FSKit Module capability. Use Apple Development for local testing and a Developer ID profile for direct distribution. See [Apple's provisioning guide](https://developer.apple.com/documentation/technotes/tn3125-inside-code-signing-provisioning-profiles#Entitlements-on-macOS).

From the repository root, build with an existing development profile. Add `-allowProvisioningUpdates` if Xcode needs to create one on the Keybase team.

```sh
build=$(mktemp -d /tmp/keybase-fskit-build.XXXXXXXX)
xcodebuild -project osx/KBFSKit/KBFSKit.xcodeproj -scheme KeybaseFS \
  -configuration Debug -destination 'platform=macOS' -derivedDataPath "$build" \
  CODE_SIGN_IDENTITY='Apple Development' ENABLE_DEBUG_DYLIB=NO build
export KBFSKIT_APPEX="$build/Build/Products/Debug/KeybaseFS.appex"
```

Pass the absolute path of the signed `KeybaseFS.appex` as `KBFSKIT_APPEX` to the [desktop packaging script](../../packaging/desktop/README.md) along with a newly built `kbfs`. The script preserves the extension's signature. On supported systems, the bundled `kbfs` selects FSKit automatically when the extension is present. Builds without the extension retain the existing mount behavior.

## Testing

Run the [reference-count tests](../../go/kbfs/libfuse/internal/fskit/forget_darwin_test.go) and the pipe protocol test on macOS without signing or mounting.

```sh
(cd go && go test -race -run '^Test(Forget|Bridge$)' ./kbfs/libfuse/internal/fskit)
```

Register the extension in the signed test copy of Keybase with `pluginkit -a "$app/Contents/Extensions/KeybaseFS.appex"`, where `app` is the absolute path to that Keybase.app. Enable KeybaseFS in **System Settings → General → Login Items & Extensions → File System Extensions**. The installer and launchd configuration are unchanged. An explicit `-mount-type=none` still skips mounting.

To exercise the mount manually with an isolated in-memory account, run these commands from the repository root.

```sh
work=$(mktemp -d /tmp/keybase-fskit.XXXXXXXX)
mkdir -p "$work/mnt" "$work/Library/Caches/KeybaseDevel"
(cd go && go build -o "$work/kbfs" ./kbfs/kbfsfuse)
HOME="$work" "$work/kbfs" -use-fskit -mount-type=required \
  -localuser=max -local-fav-storage=memory -mdserver=memory -bserver=memory \
  -storage-root="$work/data" -enable-journal=false "$work/mnt"
```

In another terminal, use the same `work` path. Write and read a file in `"$work/mnt/private/max"`, then run `/sbin/umount "$work/mnt"`. Data in this account disappears on exit.

### Mounting a signed-in account

With the Keybase service running and no other KBFS process, check `keybase whoami` first. These writes sync to the real account. From the signed test app, run the bundled KBFS with a separate cache and journaling disabled for the test.

```sh
cache=$(mktemp -d /tmp/keybase-fskit-cache.XXXXXXXX)
"$app/Contents/SharedSupport/bin/kbfs" -mount-type=required \
  -storage-root="$cache" -enable-journal=false
```

After leaving the default volume in all terminals, run `/sbin/umount "/Volumes/Keybase ($(id -un))"` in another terminal. macOS can remove the directory on eject. The next mount uses Keybase's existing helper to recreate it.

To check cache invalidation, read a test file through the mount, overwrite it with different bytes of the same length using `keybase fs write`, then read it again through the original file descriptor. Repeat from a second client to exercise server notifications.

To check remote appends, run `tail -f file` on an existing test file through the mount. From another client, run `echo "TEXT" >> file` twice. Each line should appear once. Avoid inspecting the file on the reading Mac during this test, since a manual `stat` can wake `tail` and mask a missed notification.

To test the Go transport and notification routing without signing or mounting, run `cd go && go test -race ./kbfs/libfuse/internal/fskit && go test -race -run TestFSKit ./kbfs/libfuse`.

With the matching signed extension enabled, run the mount tests against FSKit from the repository root. Each test uses temporary mount points and fake KBFS accounts. Leaving `KBFS_TEST_FSKIT` unset keeps the existing FUSE test path.

```sh
cd go
KBFS_TEST_FSKIT=1 go test -count=1 ./kbfs/libfuse
```

To focus on folder lists, add `-run 'Alias|FolderListPermissions|DeleteAndReaddFavorite|RemoveTLF|StatPrivate|StatPublic'`. Removing a favorite keeps its contents and local extended attributes. Removing an alias has no effect on the original folder.

## Current limits

Hard links are unsupported. Test in a disposable folder.

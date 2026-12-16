#!/usr/bin/env bash

set -e -u -o pipefail # Fail on error

dir=$( cd "$( dirname "${BASH_SOURCE[0]}" )" && pwd )
cd "$dir"
# shellcheck source=packaging/lib.sh
source "$dir/../lib.sh"

gopath=${GOPATH:-}
nobuild=${NOBUILD:-} # Don't build go binaries
istest=${TEST:-} # If set to true, only build (for testing)
client_commit=${CLIENT_COMMIT:-} # Commit on client to build from
bucket_name=${BUCKET_NAME:-"prerelease.keybase.io"}
platform=${PLATFORM:-} # darwin,darwin-arm64,linux,windows (Only darwin/darwin-arm64 is supported in this script)
nos3=${NOS3:-} # Don't sync to S3
nowait=${NOWAIT:-} # Don't wait for CI
smoke_test=${SMOKE_TEST:-} # If set to 1, enable smoke testing
skip_notarize=${NONOTARIZE:-} # Skip notarize

if [ "$gopath" = "" ]; then
  echo "No GOPATH"
  exit 1
fi

if [ "$platform" = "" ]; then
  echo "No PLATFORM. You can specify darwin, darwin-arm64, linux or windows."
  exit 1
fi
echo "Platform: $platform"

if [ "$nos3" = "1" ]; then
  bucket_name=""
fi

if [ ! "$bucket_name" = "" ]; then
  echo "Bucket name: $bucket_name"
fi

s3host="https://s3.amazonaws.com/$bucket_name"

build_dir_keybase="/tmp/build_keybase"
build_dir_kbfs="/tmp/build_kbfs"
build_dir_updater="/tmp/build_updater"
client_dir=${CLIENT_DIR:-"$gopath/src/github.com/keybase/client"}
# The lib.sh helpers (version, build id, release tool) work on this checkout.
KB_CLIENT_DIR="$client_dir"
kbfs_dir="$client_dir/go/kbfs"
updater_dir=${UPDATER_DIR:-"$gopath/src/github.com/keybase/client/go/updater"}
echo "client_dir: $client_dir"
echo "kbfs_dir: $kbfs_dir"
echo "updater_dir: $updater_dir"

echo "$(go version)"

client_branch=$(cd "$client_dir" && git rev-parse --abbrev-ref HEAD)
function reset {
  (cd "$client_dir" && git checkout "$client_branch")
}
trap reset EXIT

if [ -n "$client_commit" ]; then
  cd "$client_dir"
  echo "Checking out $client_commit on client (will reset to $client_branch)"
  # The rest of this script keeps running from the copy bash already opened, so
  # every path it calls below must exist in any commit it can build.
  git checkout "$client_commit"
  # If commit is hash, this fails and is unnecessary, if branch it's needed to
  # update if it has changed.
  git pull || true
fi

# Built after the checkout so the tool matches the commit being built.
# package_darwin.sh, s3_index.sh and report.sh reuse it.
kb_release_bin

if [ ! "$nowait" = "1" ]; then
  echo "Checking client CI"
  "$KB_RELEASE_BIN" wait-ci --repo="client" --commit="$(git -C "$client_dir" log -1 --pretty=format:%h)" "${KB_CI_CONTEXTS[@]}"

  "$client_dir/packaging/slack/send.sh" "CI tests passed! Starting build for $platform."
fi

if [ "$platform" = "darwin" ] || [ "$platform" = "darwin-arm64" ]; then
  kb_guard_go_cache

  # Build once for both smoke-test packages. Older checkouts predate KeybaseFS.
  fskit_project="$client_dir/osx/KBFSKit/KBFSKit.xcodeproj"
  if [ "${ARCH:-amd64}" = "arm64" ] && [ -d "$fskit_project" ] &&
      [ "$KB_CODESIGN_IDENTITY" != "-" ] && [ -z "${KBFSKIT_APPEX:-}" ]; then
    build_dir_fskit="$build_dir_kbfs/KBFSKit"
    xcodebuild -project "$fskit_project" -scheme KeybaseFS \
      -configuration Release -destination 'generic/platform=macOS' \
      -derivedDataPath "$build_dir_fskit" ARCHS=arm64 \
      CODE_SIGN_STYLE=Manual CODE_SIGN_IDENTITY="$KB_CODESIGN_IDENTITY" \
      PROVISIONING_PROFILE_SPECIFIER="macOS KSKit KeybaseFS" \
      CODE_SIGN_INJECT_BASE_ENTITLEMENTS=NO OTHER_CODE_SIGN_FLAGS=--timestamp build
    export KBFSKIT_APPEX="$build_dir_fskit/Build/Products/Release/KeybaseFS.appex"
  fi
fi

number_of_builds=1
build_a=""
build_b=""
if [ "$smoke_test" = "1" ]; then
  echo "Enabling smoke testing"
  number_of_builds=2
fi

# Okay, here's where we start generating version numbers and doing builds.
for ((i=1; i<=$number_of_builds; i++)); do

  # required for cross compilation to arm64 on darwin amd64 machine.
  export CGO_ENABLED=1
  build="$(kb_build_id)"
  # Consumed by build_keybase.sh and on darwin-arm64 builds below. We set the value
  # here so it is consistent across the build compilation and build announcement
  # since we can't echo the version of the binary when cross compiling.
  KEYBASE_BUILD=$build
  KBFS_BUILD=$build
  kb_version="$(kb_lib_version)"
  KEYBASE_VERSION="$kb_version-$KEYBASE_BUILD"
  KBFS_VERSION="$kb_version-$KBFS_BUILD"

  echo "KEYBASE_VERSION: $KEYBASE_VERSION"
  echo "KBFS_VERSION: $KBFS_VERSION"
  if [ ! "$nobuild" = "1" ]; then
    KEYBASE_BUILD="$KEYBASE_BUILD" BUILD_DIR="$build_dir_keybase" "$dir/build_keybase.sh"
    KBFS_BUILD="$KBFS_BUILD" BUILD_DIR="$build_dir_kbfs" CLIENT_DIR="$client_dir" "$dir/build_kbfs.sh"
    BUILD_DIR="$build_dir_updater" UPDATER_DIR="$updater_dir" "$dir/build_updater.sh"
  fi

  version="$KEYBASE_VERSION"
  kbfs_version="$KBFS_VERSION"
  updater_version="" # noop, just used for logging
  if [ ! "$platform" == "darwin-arm64" ]; then # we can't run the arm64 binary on the amd64 build machine!
    version=$($build_dir_keybase/keybase version -S)
    kbfs_version=$($build_dir_kbfs/kbfs -version)
    updater_version=$($build_dir_updater/updater -version)
  fi

  save_dir="/tmp/build_desktop"
  rm -rf "$save_dir"

  if [ "$platform" = "darwin" ] || [ "$platform" = "darwin-arm64" ]; then
    SAVE_DIR="$save_dir" KEYBASE_BINPATH="$build_dir_keybase/keybase" KBFS_BINPATH="$build_dir_kbfs/kbfs" GIT_REMOTE_KEYBASE_BINPATH="$build_dir_kbfs/git-remote-keybase" REDIRECTOR_BINPATH="$build_dir_kbfs/keybase-redirector" \
      UPDATER_BINPATH="$build_dir_updater/updater" BUCKET_NAME="$bucket_name" S3HOST="$s3host" SKIP_NOTARIZE="$skip_notarize" PLATFORM="$platform" \
      KEYBASE_VERSION="$KEYBASE_VERSION" "$dir/../desktop/package_darwin.sh"
  else
    # TODO: Support Linux build here?
    echo "Unknown platform: $platform"
    exit 1
  fi

  if [ "$i" = "1" ]; then
    build_a="$version"
  elif [ "$i" = "2" ]; then
    build_b="$version"
  else
    echo "Invalid build count: $i"
  fi

  BUCKET_NAME="$bucket_name" PLATFORM="$platform" "$dir/s3_index.sh"
done


if [ "$istest" = "1" ]; then
  "$client_dir/packaging/slack/send.sh" "Finished *test* build $platform (keybase: $version). See $s3host/$platform-test/index.html"
else
  # Promote the build we just made to the test channel -- if smoketest, then
  # promote the first build; if not, then promote the only build.
  S3HOST="$s3host" "$KB_RELEASE_BIN" promote-test-releases --bucket-name="$bucket_name" --platform="$platform" --release="$build_a"

  if [ "$number_of_builds" = "2" ]; then
    # Announce the new builds to the API server.
    echo "Announcing builds: $build_a and $build_b."
    BUCKET_NAME="$bucket_name" S3HOST="$s3host" "$KB_RELEASE_BIN" announce-build --build-a="$build_a" --build-b="$build_b" --platform="$platform"
  fi

  BUCKET_NAME="$bucket_name" "$dir/report.sh"

  "$client_dir/packaging/slack/send.sh" "Finished build $platform (keybase: $version, kbfs: $kbfs_version, updater: $updater_version). See $s3host";
fi

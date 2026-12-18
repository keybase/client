package fpreader

import (
	"context"
	"testing"

	"github.com/keybase/client/go/kbfs/kbfscrypto"
	"github.com/keybase/client/go/kbfs/kbfsmd"
	"github.com/keybase/client/go/kbfs/tlf"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

var (
	writerUID = keybase1.MakeTestUID(1)
	readerUID = keybase1.MakeTestUID(2)
	writerKey = kbfscrypto.MakeFakeSigningKeyOrBust("writer device")
	readerKey = kbfscrypto.MakeFakeSigningKeyOrBust("reader device")
)

func kidOf(k kbfscrypto.SigningKey) string { return k.GetVerifyingKey().KID().String() }

// classicFolder is a folder with no team, as the app exports it, with one
// writer and one reader.
func classicFolder(t *testing.T, id tlf.ID) *folderState {
	fs, err := newFolderState(Folder{
		Path:    "/keybase/private/w#r",
		TlfID:   id.String(),
		Keys:    map[int][]byte{1: make([]byte, 32)},
		Writers: []string{writerUID.String()},
		Readers: []string{readerUID.String()},
	}, map[string][]string{
		writerUID.String(): {kidOf(writerKey)},
		readerUID.String(): {kidOf(readerKey)},
	})
	require.NoError(t, err)
	return fs
}

// signedClassicHead makes version 3 metadata of a folder with no team, as
// the given writer and user last changed it, signed with the given keys.
func signedClassicHead(t *testing.T, id tlf.ID, writer, user keybase1.UID,
	writerSigner, userSigner kbfscrypto.SigningKey,
) (*kbfsmd.RootMetadataSigned, kbfsmd.ExtraMetadata) {
	return signedClassicHeadVer(t, kbfsmd.SegregatedKeyBundlesVer, id, writer, user, writerSigner, userSigner)
}

// signedClassicHeadVer is signedClassicHead for metadata version ver.
// Version 2 embeds its key bundles, so its extra is nil.
func signedClassicHeadVer(t *testing.T, ver kbfsmd.MetadataVer, id tlf.ID, writer, user keybase1.UID,
	writerSigner, userSigner kbfscrypto.SigningKey,
) (*kbfsmd.RootMetadataSigned, kbfsmd.ExtraMetadata) {
	h, err := tlf.MakeHandle(
		[]keybase1.UserOrTeamID{writerUID.AsUserOrTeam()},
		[]keybase1.UserOrTeamID{readerUID.AsUserOrTeam()}, nil, nil, nil)
	require.NoError(t, err)
	md, err := kbfsmd.MakeInitialRootMetadata(ver, id, h)
	require.NoError(t, err)
	extra := kbfsmd.FakeInitialRekey(md, h, kbfscrypto.TLFPublicKey{})
	md.SetLastModifyingWriter(writer)
	md.SetLastModifyingUser(user)
	md.SetSerializedPrivateMetadata([]byte{1})
	ctx := context.Background()
	require.NoError(t, md.SignWriterMetadataInternally(ctx, codecHandle,
		kbfscrypto.SigningKeySigner{Key: writerSigner}))
	rmds, err := kbfsmd.SignRootMetadata(ctx, codecHandle,
		kbfscrypto.SigningKeySigner{Key: userSigner},
		kbfscrypto.SigningKeySigner{Key: writerSigner}, md)
	require.NoError(t, err)
	return rmds, extra
}

func TestClassicHeadVerifies(t *testing.T) {
	id := tlf.FakeID(1, tlf.Private)
	ctx := context.Background()

	rmds, extra := signedClassicHead(t, id, writerUID, writerUID, writerKey, writerKey)
	require.NoError(t, classicFolder(t, id).verifyHead(ctx, rmds, extra))

	// A reader signs the metadata when they rekey it.
	rmds, extra = signedClassicHead(t, id, writerUID, readerUID, writerKey, readerKey)
	require.NoError(t, classicFolder(t, id).verifyHead(ctx, rmds, extra))
}

func TestClassicHeadV2(t *testing.T) {
	id := tlf.FakeID(1, tlf.Private)
	ctx := context.Background()
	head := func(writer, user keybase1.UID, ws, us kbfscrypto.SigningKey) *kbfsmd.RootMetadataSigned {
		rmds, extra := signedClassicHeadVer(t, kbfsmd.InitialExtraMetadataVer, id, writer, user, ws, us)
		require.Nil(t, extra)
		require.IsType(t, &kbfsmd.RootMetadataV2{}, rmds.MD)
		return rmds
	}

	require.NoError(t, classicFolder(t, id).verifyHead(ctx, head(writerUID, writerUID, writerKey, writerKey), nil))
	require.NoError(t, classicFolder(t, id).verifyHead(ctx, head(writerUID, readerUID, writerKey, readerKey), nil))

	other := kbfscrypto.MakeFakeSigningKeyOrBust("unknown device")
	require.ErrorContains(t, classicFolder(t, id).verifyHead(ctx, head(writerUID, writerUID, other, writerKey), nil),
		"last written from a device")

	fs := classicFolder(t, id)
	delete(fs.readers, readerUID)
	require.ErrorContains(t, fs.verifyHead(ctx, head(writerUID, writerUID, writerKey, writerKey), nil), "members changed")
}

func TestClassicHeadNeedsTrustedKeys(t *testing.T) {
	id := tlf.FakeID(1, tlf.Private)
	ctx := context.Background()
	other := kbfscrypto.MakeFakeSigningKeyOrBust("unknown device")

	rmds, extra := signedClassicHead(t, id, writerUID, writerUID, other, writerKey)
	require.ErrorContains(t, classicFolder(t, id).verifyHead(ctx, rmds, extra), "last written from a device")

	rmds, extra = signedClassicHead(t, id, writerUID, readerUID, writerKey, other)
	require.ErrorContains(t, classicFolder(t, id).verifyHead(ctx, rmds, extra), "last changed from a device")

	// A reader's own key doesn't make them a writer.
	rmds, extra = signedClassicHead(t, id, readerUID, readerUID, readerKey, readerKey)
	require.ErrorContains(t, classicFolder(t, id).verifyHead(ctx, rmds, extra), "Invalid modifying writer")
}

func TestClassicHeadNeedsExportedMembers(t *testing.T) {
	id := tlf.FakeID(1, tlf.Private)
	rmds, extra := signedClassicHead(t, id, writerUID, writerUID, writerKey, writerKey)

	fs := classicFolder(t, id)
	delete(fs.readers, readerUID)
	require.ErrorContains(t, fs.verifyHead(context.Background(), rmds, extra), "members changed")
}

func TestCheckMembers(t *testing.T) {
	fs := classicFolder(t, tlf.FakeID(1, tlf.Private))
	w := []keybase1.UserOrTeamID{writerUID.AsUserOrTeam()}
	r := []keybase1.UserOrTeamID{readerUID.AsUserOrTeam()}
	third := []keybase1.UserOrTeamID{keybase1.MakeTestUID(3).AsUserOrTeam()}

	require.NoError(t, fs.checkMembers(tlf.Handle{Writers: w, Readers: r}))
	// The reader promoted to writer.
	require.Error(t, fs.checkMembers(tlf.Handle{Writers: append(w, r...)}))
	require.Error(t, fs.checkMembers(tlf.Handle{Writers: w}))
	require.Error(t, fs.checkMembers(tlf.Handle{Writers: w, Readers: third}))
	require.Error(t, fs.checkMembers(tlf.Handle{Writers: w, Readers: append(r, third...)}))
	require.ErrorContains(t, fs.checkMembers(tlf.Handle{
		Writers: w, Readers: r,
		UnresolvedReaders: []keybase1.SocialAssertion{{User: "someone", Service: "twitter"}},
	}), "haven't joined")
}

func TestKeyingMustMatchExport(t *testing.T) {
	ctx := context.Background()
	id := tlf.FakeID(1, tlf.Private)
	rmds, extra := signedClassicHead(t, id, writerUID, writerUID, writerKey, writerKey)

	// Exported as a team folder, but keyed to devices.
	teamFolder, err := newFolderState(Folder{
		Path:   "/keybase/private/w#r",
		TlfID:  id.String(),
		TeamID: keybase1.MakeTestTeamID(1, false).String(),
	}, nil)
	require.NoError(t, err)
	require.ErrorContains(t, teamFolder.verifyHead(ctx, rmds, extra), "folder keys changed")

	// Exported with no team, but keyed to a team.
	tid := keybase1.MakeTestTeamID(1, false)
	h, err := tlf.MakeHandle([]keybase1.UserOrTeamID{tid.AsUserOrTeam()}, nil, nil, nil, nil)
	require.NoError(t, err)
	md, err := kbfsmd.MakeInitialRootMetadataV3(id, h)
	require.NoError(t, err)
	require.Equal(t, tlf.TeamKeying, md.TypeForKeying())
	err = classicFolder(t, id).verifyHead(ctx, &kbfsmd.RootMetadataSigned{MD: md}, nil)
	require.ErrorContains(t, err, "folder keys changed")
}

func TestFolderWithNoTeamMustBePrivate(t *testing.T) {
	_, err := newFolderState(Folder{Path: "/keybase/team/t", TlfID: tlf.FakeID(1, tlf.SingleTeam).String()}, nil)
	require.Error(t, err)
}

func TestTeamCheckerRefusesFolderWithNoTeam(t *testing.T) {
	fs := classicFolder(t, tlf.FakeID(1, tlf.Private))
	ok, err := teamChecker{fs: fs}.IsTeamWriter(context.Background(), "", writerUID,
		writerKey.GetVerifyingKey(), keybase1.OfflineAvailability_NONE)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestFolderErrorIsReturned(t *testing.T) {
	fs, err := newFolderState(Folder{Path: "/keybase/private/a", Error: "no keys yet; open Keybase on another device"}, nil)
	require.NoError(t, err)
	r.mu.Lock()
	r.bundle, r.folders = &Bundle{}, []*folderState{fs}
	r.mu.Unlock()
	t.Cleanup(Reset)

	items, err := list("/keybase/private")
	require.NoError(t, err)
	require.Equal(t, []item{{Name: "a", IsDir: true}}, items)
	_, err = list("/keybase/private/a")
	require.ErrorContains(t, err, "open Keybase on another device")
}

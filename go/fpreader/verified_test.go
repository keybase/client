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

var revokedKey = kbfscrypto.MakeFakeSigningKeyOrBust("revoked device")

// verifiedBy sets the head the app verified, as the app exports it.
func verifiedBy(t *testing.T, fs *folderState, md kbfsmd.RootMetadata) {
	id, err := kbfsmd.MakeID(codecHandle, md)
	require.NoError(t, err)
	fs.verifiedRev, fs.verifiedID = md.RevisionNumber(), id
}

var testTeamID = keybase1.MakeTestTeamID(1, false)

// teamFolder is a team folder, as the app exports it, with one writer.
func teamFolder(t *testing.T, id tlf.ID) *folderState {
	fs, err := newFolderState(Folder{
		Path:    "/keybase/team/t",
		TlfID:   id.String(),
		TeamID:  testTeamID.String(),
		Keys:    map[int][]byte{1: make([]byte, 32)},
		Writers: []string{writerUID.String()},
	}, map[string][]string{writerUID.String(): {kidOf(writerKey)}})
	require.NoError(t, err)
	return fs
}

// signedTeamHead makes team folder metadata at revision rev holding pmd,
// last changed by the writer from a device with the given key.
func signedTeamHead(t *testing.T, id tlf.ID, rev kbfsmd.Revision, pmd byte, signer kbfscrypto.SigningKey) *kbfsmd.RootMetadataSigned {
	h, err := tlf.MakeHandle([]keybase1.UserOrTeamID{testTeamID.AsUserOrTeam()}, nil, nil, nil, nil)
	require.NoError(t, err)
	md, err := kbfsmd.MakeInitialRootMetadataV3(id, h)
	require.NoError(t, err)
	md.SetRevision(rev)
	md.SetPrevRoot(kbfsmd.FakeID(9))
	md.SetLastModifyingWriter(writerUID)
	md.SetLastModifyingUser(writerUID)
	md.SetSerializedPrivateMetadata([]byte{pmd})
	ctx := context.Background()
	s := kbfscrypto.SigningKeySigner{Key: signer}
	require.NoError(t, md.SignWriterMetadataInternally(ctx, codecHandle, s))
	rmds, err := kbfsmd.SignRootMetadata(ctx, codecHandle, s, s, md)
	require.NoError(t, err)
	return rmds
}

func TestTeamHeadVerifiedByApp(t *testing.T) {
	id := tlf.FakeID(1, tlf.SingleTeam)
	ctx := context.Background()
	require.NoError(t, teamFolder(t, id).verifyHead(ctx, signedTeamHead(t, id, 2, 1, writerKey), nil))

	head := signedTeamHead(t, id, 2, 1, revokedKey)
	fs := teamFolder(t, id)
	err := fs.verifyHead(ctx, head, nil)
	require.ErrorContains(t, err, "Invalid modifying writer")
	require.ErrorContains(t, err, "open Keybase")
	verifiedBy(t, fs, head.MD)
	require.NoError(t, fs.verifyHead(ctx, head, nil))

	// The same key on any other head is still refused.
	require.ErrorContains(t, fs.verifyHead(ctx, signedTeamHead(t, id, 3, 1, revokedKey), nil), "Invalid modifying writer")
	require.ErrorContains(t, fs.verifyHead(ctx, signedTeamHead(t, id, 2, 2, revokedKey), nil), "Invalid modifying writer")

	// Only members' keys count, even on the verified head.
	fs = teamFolder(t, id)
	verifiedBy(t, fs, head.MD)
	delete(fs.writers, writerUID)
	require.ErrorContains(t, fs.verifyHead(ctx, head, nil), "Invalid modifying writer")
}

func TestClassicHeadVerifiedByApp(t *testing.T) {
	id := tlf.FakeID(1, tlf.Private)
	ctx := context.Background()

	// Written from a revoked device, then rekeyed from another.
	rmds, extra := signedClassicHead(t, id, writerUID, readerUID, revokedKey, revokedKey)
	fs := classicFolder(t, id)
	require.ErrorContains(t, fs.verifyHead(ctx, rmds, extra), "open Keybase")
	verifiedBy(t, fs, rmds.MD)
	require.NoError(t, fs.verifyHead(ctx, rmds, extra))

	// Same revision, different metadata.
	fs = classicFolder(t, id)
	fs.verifiedRev, fs.verifiedID = rmds.MD.RevisionNumber(), kbfsmd.FakeID(1)
	require.ErrorContains(t, fs.verifyHead(ctx, rmds, extra), "open Keybase")

	// Same metadata ID, different revision.
	fs = classicFolder(t, id)
	verifiedBy(t, fs, rmds.MD)
	fs.verifiedRev++
	require.ErrorContains(t, fs.verifyHead(ctx, rmds, extra), "open Keybase")

	// Membership still applies to the verified head.
	fs = classicFolder(t, id)
	verifiedBy(t, fs, rmds.MD)
	delete(fs.readers, readerUID)
	require.ErrorContains(t, fs.verifyHead(ctx, rmds, extra), "members changed")

	// The signatures must still verify.
	fs = classicFolder(t, id)
	verifiedBy(t, fs, rmds.MD)
	rmds.SigInfo.Signature[0] ^= 1
	require.ErrorContains(t, fs.verifyHead(ctx, rmds, extra), "metadata verification")
}

func TestVerifiedHeadFromBundle(t *testing.T) {
	id := tlf.FakeID(1, tlf.SingleTeam)
	head := signedTeamHead(t, id, 2, 1, revokedKey)
	mdID, err := kbfsmd.MakeID(codecHandle, head.MD)
	require.NoError(t, err)
	fs, err := newFolderState(Folder{
		Path:             "/keybase/team/t",
		TlfID:            id.String(),
		TeamID:           testTeamID.String(),
		Writers:          []string{writerUID.String()},
		VerifiedRevision: 2,
		VerifiedMDID:     mdID.String(),
	}, map[string][]string{writerUID.String(): {kidOf(writerKey)}})
	require.NoError(t, err)
	require.NoError(t, fs.verifyHead(context.Background(), head, nil))

	_, err = newFolderState(Folder{Path: "/keybase/team/t", TlfID: id.String(), VerifiedMDID: "zz"}, nil)
	require.Error(t, err)
}

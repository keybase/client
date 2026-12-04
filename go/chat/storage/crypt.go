package storage

import (
	"context"

	"github.com/keybase/client/go/encrypteddb"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/client/go/protocol/keybase1"
)

// ***
// If we change this, make sure to update libkb.EncryptionReasonChatLocalStorage as well!
// Also see the encrypteddb package's cryptoVersion.
// ***
const cryptoVersion = 1

func GetSecretBoxKey(ctx context.Context, g *libkb.GlobalContext) (fkey [32]byte, err error) {
	return encrypteddb.GetSecretBoxKey(ctx, g, libkb.EncryptionReasonChatLocalStorage, "encrypt chat message")
}

func GetSecretBoxKeyWithUID(ctx context.Context, g *libkb.GlobalContext, uid gregor1.UID) (fkey [32]byte, err error) {
	uid2, err := keybase1.UIDFromString(uid.String())
	if err != nil {
		return [32]byte{}, err
	}
	return encrypteddb.GetSecretBoxKeyWithUID(ctx, g, uid2, libkb.EncryptionReasonChatLocalStorage, "encrypt chat message")
}

// userKeyFn returns uid's chat local storage key.
type userKeyFn func(ctx context.Context, uid gregor1.UID) ([32]byte, error)

// newUserKeyFn fails unless uid is the active user on this device (with
// LoginRequiredError when nobody is logged in), so a call left over from a
// previous user never uses the next user's key.
func newUserKeyFn(g *libkb.GlobalContext) userKeyFn {
	return func(ctx context.Context, uid gregor1.UID) ([32]byte, error) {
		return GetSecretBoxKeyWithUID(ctx, g, uid)
	}
}

// NewUserEncryptedDB is the chat local DB, encrypted with uid's key. Get and Put
// fail once uid is no longer the active user; Delete needs no key.
func NewUserEncryptedDB(g *libkb.GlobalContext, uid gregor1.UID) *encrypteddb.EncryptedDB {
	return newUserEncryptedDB(g, uid, newUserKeyFn(g))
}

func newUserEncryptedDB(g *libkb.GlobalContext, uid gregor1.UID, keyFn userKeyFn) *encrypteddb.EncryptedDB {
	return encrypteddb.New(g, func(g *libkb.GlobalContext) *libkb.JSONLocalDb { return g.LocalChatDb },
		func(ctx context.Context) ([32]byte, error) { return keyFn(ctx, uid) })
}

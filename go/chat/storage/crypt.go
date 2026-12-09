package storage

import (
	"context"

	"github.com/keybase/client/go/chat/globals"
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

// LocalChatDBForUID returns a func that gives a LocalChatDb view encrypted with
// uid's device key. Reading a stored value and writing fail unless uid is the
// active user; Delete needs no key and works for any uid.
func LocalChatDBForUID(g *globals.Context) func(uid gregor1.UID) *encrypteddb.EncryptedDB {
	return func(uid gregor1.UID) *encrypteddb.EncryptedDB {
		return encrypteddb.New(g.ExternalG(), func(g *libkb.GlobalContext) *libkb.JSONLocalDb { return g.LocalChatDb },
			func(ctx context.Context) ([32]byte, error) { return GetSecretBoxKeyWithUID(ctx, g.ExternalG(), uid) })
	}
}

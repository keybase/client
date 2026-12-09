package kbtest

import (
	"github.com/stretchr/testify/require"

	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/client/go/protocol/keybase1"
)

// TestDevices switches the active device between users without a server
// signup. Each user keeps one set of device keys, so data a user wrote stays
// readable when the test switches back to them.
type TestDevices struct {
	keys map[string]testDeviceKeys
}

type testDeviceKeys struct {
	sig libkb.NaclSigningKeyPair
	enc libkb.NaclDHKeyPair
}

// SwitchTo makes username's device the active one and returns its uid.
func (d *TestDevices) SwitchTo(tc libkb.TestContext, username string) gregor1.UID {
	if d.keys == nil {
		d.keys = make(map[string]testDeviceKeys)
	}
	keys, ok := d.keys[username]
	if !ok {
		var err error
		keys.sig, err = libkb.GenerateNaclSigningKeyPair()
		require.NoError(tc.T, err)
		keys.enc, err = libkb.GenerateNaclDHKeyPair()
		require.NoError(tc.T, err)
		d.keys[username] = keys
	}
	require.NoError(tc.T, tc.G.ActiveDevice.Clear())
	uid := libkb.UsernameToUID(username)
	deviceID, err := libkb.NewDeviceID()
	require.NoError(tc.T, err)
	require.NoError(tc.T, tc.G.ActiveDevice.Set(libkb.NewMetaContextForTest(tc),
		keybase1.UserVersion{Uid: uid, EldestSeqno: 1}, deviceID, keys.sig, keys.enc, username+"-mac", 0,
		libkb.KeychainModeNone))
	return gregor1.UID(uid.ToBytes())
}

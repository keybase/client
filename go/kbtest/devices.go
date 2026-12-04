package kbtest

import (
	"github.com/stretchr/testify/require"

	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/keybase1"
)

// TestDevices switches the active device between users without a server
// signup. Each user keeps one device encryption key, so data a user wrote
// stays readable when the test switches back to them.
type TestDevices struct {
	keys map[string]libkb.NaclDHKeyPair
}

// SwitchTo makes username's device the active one and returns its uid.
func (d *TestDevices) SwitchTo(tc libkb.TestContext, username string) keybase1.UID {
	if d.keys == nil {
		d.keys = make(map[string]libkb.NaclDHKeyPair)
	}
	key, ok := d.keys[username]
	if !ok {
		var err error
		key, err = libkb.GenerateNaclDHKeyPair()
		require.NoError(tc.T, err)
		d.keys[username] = key
	}
	require.NoError(tc.T, tc.G.ActiveDevice.Clear())
	uid := libkb.UsernameToUID(username)
	deviceID, err := libkb.NewDeviceID()
	require.NoError(tc.T, err)
	require.NoError(tc.T, tc.G.ActiveDevice.Set(libkb.NewMetaContextForTest(tc),
		keybase1.UserVersion{Uid: uid, EldestSeqno: 1}, deviceID, nil, key, username+"-mac", 0,
		libkb.KeychainModeNone))
	return uid
}

package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/gregor1"
	"github.com/keybase/client/go/protocol/keybase1"
	"github.com/stretchr/testify/require"
)

// phoneListAPI answers every request with a one-number list, running onGet first.
type phoneListAPI struct {
	libkb.API
	onGet func()
}

func (a *phoneListAPI) GetDecode(_ libkb.MetaContext, _ libkb.APIArg, w libkb.APIResponseWrapper) error {
	a.onGet()
	return json.Unmarshal([]byte(`{"phone_numbers":[{"phone_number":"+15550100"}]}`), w)
}

type phoneListener struct {
	libkb.NoopNotifyListener
	lists [][]keybase1.UserPhoneNumber
}

func (l *phoneListener) PhoneNumbersChanged(list []keybase1.UserPhoneNumber, _ string, _ keybase1.PhoneNumber) {
	l.lists = append(l.lists, list)
}

// The list a phone item sends is dropped if the active account changed during its fetch.
func TestPhoneListIsDroppedOnAccountChange(t *testing.T) {
	tc := libkb.SetupTest(t, "phone_list", 1)
	defer tc.Cleanup()
	tc.G.SetService()
	m := libkb.NewMetaContextForTest(tc)
	listener := &phoneListener{}
	tc.G.NotifyRouter.AddListener(listener)

	setActive := func(uid keybase1.UID) {
		require.NoError(t, tc.G.ActiveDevice.SetOrClear(m, libkb.NewProvisionalActiveDevice(
			m, keybase1.UserVersion{Uid: uid}, keybase1.DeviceID("device"), nil, nil, "", libkb.KeychainModeNone)))
	}
	handle := func(onGet func()) {
		tc.G.API = &phoneListAPI{onGet: onGet}
		item := gregorItem("phone.added", `{"phone":"+15550100"}`)
		handled, err := newPhoneNumbersGregorHandler(tc.G).Create(context.TODO(), nil, "phone.added", gregor1.ItemAndMetadata{Item_: &item})
		require.NoError(t, err)
		require.True(t, handled)
	}

	setActive(keybase1.MakeTestUID(1))
	handle(func() {})
	require.Len(t, listener.lists, 1)
	require.Len(t, listener.lists[0], 1)

	handle(func() { setActive(keybase1.MakeTestUID(2)) })
	require.Len(t, listener.lists, 1)
}

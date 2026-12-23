package fpreader

import (
	"context"
	"errors"
	"fmt"

	"github.com/keybase/client/go/kbfs/kbfscrypto"
	"github.com/keybase/client/go/libkb"
	"github.com/keybase/client/go/protocol/keybase1"
)

// deviceSigner signs with this device's signing key. It never keeps or
// stores the key: for each signature it unlocks it the way the app does, from
// libkb's keyring file in the shared container with the secret libkb keeps in
// the shared keychain, and drops it after signing. The KBFS servers only need
// a signature when a connection logs in.
type deviceSigner struct {
	g        *libkb.GlobalContext
	username libkb.NormalizedUsername
	uid      keybase1.UID
	kid      keybase1.KID
}

// newDeviceSigner sets up libkb's configuration and secret store only: no
// service, databases or network.
func newDeviceSigner(homeDir, sharedHome string, accessGroupOverride bool,
	username string, uid keybase1.UID, kid keybase1.KID,
) (*deviceSigner, error) {
	g := libkb.NewGlobalContext().Init()
	err := g.Configure(libkb.AppConfig{
		HomeDir:                     homeDir,
		MobileSharedHomeDir:         sharedHome,
		RunMode:                     libkb.ProductionRunMode,
		SecurityAccessGroupOverride: accessGroupOverride,
	}, libkb.Usage{Config: true, KbKeyring: true})
	if err != nil {
		return nil, err
	}
	return &deviceSigner{g: g, username: libkb.NewNormalizedUsername(username), uid: uid, kid: kid}, nil
}

func (s *deviceSigner) withKey(f func(kbfscrypto.SigningKey) error) error {
	m := libkb.NewMetaContextBackground(s.g)
	kr, err := libkb.LoadSKBKeyring(m, s.username)
	if err != nil {
		return err
	}
	skb := kr.LookupByKid(s.kid)
	if skb == nil {
		return errors.New("fpreader: device key not in keyring")
	}
	// As libkb's loadAndUnlockKey does: the secret is bound to the UID.
	skb.SetUID(s.uid)
	key, err := skb.UnlockWithStoredSecret(m, libkb.NewSecretStore(m, s.username))
	if err != nil {
		return fmt.Errorf("fpreader: unlock device key: %w", err)
	}
	kp, ok := key.(libkb.NaclSigningKeyPair)
	if !ok || kp.GetKID() != s.kid {
		return errors.New("fpreader: unexpected device key")
	}
	return f(kbfscrypto.NewSigningKey(kp))
}

// Sign implements kbfscrypto.Signer.
func (s *deviceSigner) Sign(_ context.Context, msg []byte) (sig kbfscrypto.SignatureInfo, err error) {
	err = s.withKey(func(k kbfscrypto.SigningKey) error {
		sig = k.Sign(msg)
		return nil
	})
	return sig, err
}

// SignForKBFS implements kbfscrypto.Signer.
func (s *deviceSigner) SignForKBFS(_ context.Context, msg []byte) (sig kbfscrypto.SignatureInfo, err error) {
	err = s.withKey(func(k kbfscrypto.SigningKey) (err error) {
		sig, err = k.SignForKBFS(msg)
		return err
	})
	return sig, err
}

// SignToString implements kbfscrypto.Signer.
func (s *deviceSigner) SignToString(_ context.Context, msg []byte) (sig string, err error) {
	err = s.withKey(func(k kbfscrypto.SigningKey) (err error) {
		sig, err = k.SignToString(msg)
		return err
	})
	return sig, err
}

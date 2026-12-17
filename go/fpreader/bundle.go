package fpreader

// Bundle is what the app hands the extension: which device this is, and for
// each folder the keys the app has already verified. It holds no device key:
// the extension unlocks that from libkb's own storage when it signs. The
// extension trusts nothing about a folder beyond what is in here.
type Bundle struct {
	UID       string   `json:"uid"`
	Username  string   `json:"username"`
	DeviceKID string   `json:"deviceKID"`
	Folders   []Folder `json:"folders"`
	// Users maps each folder member's UID to their device signing keys,
	// once for all the folders they are in.
	Users map[string][]string `json:"users"`
}

// Folder is one KBFS folder, keyed either to a team or, for older private
// folders, to its members' devices.
type Folder struct {
	// Path is the folder's path in the Files app, e.g. /keybase/private/a,b.
	Path string `json:"path"`
	// Error, when set, is why the folder can't be opened on this device.
	Error string `json:"error,omitempty"`
	// The rest is empty while the app is still loading the folder's keys.
	TlfID string `json:"tlfID"`
	// TeamID is empty for a folder keyed to its members' devices.
	TeamID string `json:"teamID"`
	// Keys holds the folder's TLF crypt key for each key generation.
	Keys map[int][]byte `json:"keys"`
	// Writers are the UIDs allowed to write; their keys are in Bundle.Users.
	Writers []string `json:"writers"`
	// Readers are the read-only members of a folder with no team, whose
	// keys are in Bundle.Users too.
	Readers []string `json:"readers,omitempty"`
	// VerifiedRevision and VerifiedMDID name the head the app's KBFS last
	// verified. The app's KBFS checks signing keys as of when the head was
	// written, so this head stays readable after its signer's device is
	// revoked.
	VerifiedRevision int64  `json:"verifiedRevision,omitempty"`
	VerifiedMDID     string `json:"verifiedMDID,omitempty"`
}

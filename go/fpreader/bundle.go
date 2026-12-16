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
	// Users maps each writer's UID to their device signing keys, once for
	// all the folders they write to.
	Users map[string][]WriterKey `json:"users"`
}

// Folder is one team-keyed KBFS folder.
type Folder struct {
	// Path is the folder's path in the Files app, e.g. /keybase/private/a,b.
	Path   string `json:"path"`
	TlfID  string `json:"tlfID"`
	TeamID string `json:"teamID"`
	// Keys holds the folder's TLF crypt key for each key generation.
	Keys map[int][]byte `json:"keys"`
	// Writers are the UIDs allowed to write; their keys are in Bundle.Users.
	Writers []string `json:"writers"`
}

// WriterKey is a writer's device signing key. A revoked key is trusted only
// for metadata the server stamped before the revocation.
type WriterKey struct {
	KID         string `json:"kid"`
	RevokedAtMs int64  `json:"revokedAtMs,omitempty"`
}

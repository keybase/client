// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

//go:build darwin && !ios && !cgo

package libnativeinstaller

import (
	"github.com/keybase/client/go/protocol/keybase1"
)

// FSKitStatus is unavailable without the native FSKit framework.
func FSKitStatus(string) (keybase1.FSKitStatus, error) {
	return keybase1.FSKitStatus_UNAVAILABLE, nil
}

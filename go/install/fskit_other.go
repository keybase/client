// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

//go:build !darwin || ios || !cgo

package install

import (
	"context"

	"github.com/keybase/client/go/protocol/keybase1"
)

// FSKit is unavailable outside native macOS builds.
func FSKit(context.Context, Context, keybase1.FSKitAction, Log) (keybase1.FSKitStatus, error) {
	return keybase1.FSKitStatus_UNAVAILABLE, nil
}

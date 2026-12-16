// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

//go:build !darwin && !windows

package libfuse

import "os"

var makeFS = makeFuseFS

func syncMountedFile(f *os.File) error { return f.Sync() }

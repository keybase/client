// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

//go:build darwin && !ios && cgo

package libnativeinstaller

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -lobjc

#import <Foundation/Foundation.h>
#include <stdlib.h>

enum { KBUnavailable, KBUnregistered, KBDisabled, KBEnabled, KBFailed, KBTimeout };

#if __MAC_OS_X_VERSION_MAX_ALLOWED >= 270000
#import <FSKit/FSClient.h>

// Resolve FSKit only on supported systems. The same binaries also run on
// versions of macOS that do not ship the framework.
static FSClient *kbFSClient(void) API_AVAILABLE(macos(27.0)) {
	NSBundle *kit = [NSBundle bundleWithPath:@"/System/Library/Frameworks/FSKit.framework"];
	return [[kit classNamed:@"FSClient"] sharedInstance];
}
#endif

static int kbFSKitStatus(const char *path) {
#if __MAC_OS_X_VERSION_MAX_ALLOWED >= 270000
	@autoreleasepool {
		if (@available(macOS 27.0, *)) {
			FSClient *client = kbFSClient();
			if (!client) return KBUnavailable;
			NSURL *expected = [NSURL fileURLWithPath:[NSString stringWithUTF8String:path]].URLByResolvingSymlinksInPath;
			dispatch_semaphore_t done = dispatch_semaphore_create(0);
			__block int status = KBUnregistered;
			[client fetchInstalledExtensionsWithCompletionHandler:^(NSArray<FSModuleIdentity *> *modules, NSError *error) {
				if (error) {
					status = KBFailed;
				} else {
					for (FSModuleIdentity *module in modules) {
						if ([module.bundleIdentifier isEqualToString:@"keybase.Electron.KeybaseFS"] &&
						    [module.url.URLByResolvingSymlinksInPath.path isEqualToString:expected.path]) {
							status = module.isEnabled ? KBEnabled : KBDisabled;
							break;
						}
					}
				}
				dispatch_semaphore_signal(done);
			}];
			if (dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 3 * NSEC_PER_SEC))) {
				return KBTimeout;
			}
			return status;
		}
	}
#endif
	return KBUnavailable;
}

static int kbOpenFSKitSettings(void) {
#if __MAC_OS_X_VERSION_MAX_ALLOWED >= 270000
	@autoreleasepool {
		if (@available(macOS 27.0, *)) {
			return [kbFSClient() openFileSystemExtensionsSettings];
		}
	}
#endif
	return 0;
}
*/
import "C"

import (
	"context"
	"errors"
	"os/exec"
	"unsafe"

	"github.com/keybase/client/go/protocol/keybase1"
)

// FSKitStatus checks the exact extension in the running app. Another
// registered copy with the same bundle ID cannot enable this one.
func FSKitStatus(extension string) (keybase1.FSKitStatus, error) {
	if extension == "" {
		return keybase1.FSKitStatus_UNAVAILABLE, nil
	}
	path := C.CString(extension)
	defer C.free(unsafe.Pointer(path))
	switch C.kbFSKitStatus(path) {
	case C.KBUnavailable:
		return keybase1.FSKitStatus_UNAVAILABLE, nil
	case C.KBUnregistered:
		return keybase1.FSKitStatus_UNREGISTERED, nil
	case C.KBDisabled:
		return keybase1.FSKitStatus_DISABLED, nil
	case C.KBEnabled:
		return keybase1.FSKitStatus_ENABLED, nil
	case C.KBTimeout:
		return keybase1.FSKitStatus_UNAVAILABLE, context.DeadlineExceeded
	default:
		return keybase1.FSKitStatus_UNAVAILABLE, errors.New("could not check KeybaseFS status")
	}
}

// OpenFSKitSettings falls back to Login Items if FSKit cannot open its pane.
func OpenFSKitSettings(ctx context.Context) error {
	if C.kbOpenFSKitSettings() != 0 {
		return nil
	}
	return exec.CommandContext(ctx, "/usr/bin/open", "x-apple.systempreferences:com.apple.LoginItems-Settings.extension").Run()
}

// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

import Foundation
import FSKit

// FSClient lists our module when the caller is signed by the same team.
@main
struct KeybaseFSSettings {
    static func main() async throws {
        let client = FSClient.shared
        guard CommandLine.arguments.count == 2 else { exit(EX_USAGE) }
        let argument = CommandLine.arguments[1]
        if argument == "--settings" {
            guard client.openFileSystemExtensionsSettings() else { exit(EX_UNAVAILABLE) }
            return
        }

        let path = URL(fileURLWithPath: argument).resolvingSymlinksInPath().path
        let modules = try await client.installedExtensions
        let module = modules.first {
            $0.bundleIdentifier == "keybase.Electron.KeybaseFS" &&
                $0.url.resolvingSymlinksInPath().path == path
        }
        guard let module else {
            print("unregistered")
            return
        }
        print(module.isEnabled ? "enabled" : "disabled")
    }
}

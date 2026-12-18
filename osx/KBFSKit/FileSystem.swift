// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

import Foundation
import FSKit

@main
struct KeybaseFS: UnaryFileSystemExtension {
    let fileSystem = KBFileSystem()
}

final class KBFileSystem: FSUnaryFileSystem, FSUnaryFileSystemOperations {
    private let container = FSContainerIdentifier()
    private var resourceURL: URL?

    func probeResource(resource: FSResource) async throws -> FSProbeResult {
        guard resource is FSPathURLResource else { return .notRecognized }
        return .usable(name: "Keybase", containerID: container)
    }

    func loadResource(resource: FSResource, options: FSTaskOptions) async throws -> FSVolume {
        guard let path = resource as? FSPathURLResource else { throw FSError(.resourceUnrecognized) }
        guard !options.taskOptions.contains("-f") else { throw POSIXError(.ENOTSUP) }
        let url = path.url
        guard url.startAccessingSecurityScopedResource() else { throw POSIXError(.EACCES) }
        do {
            let bridge = try Bridge(directory: url)
            resourceURL = url
            containerStatus = .ready
            return Volume(id: container.volumeIdentifier, bridge: bridge)
        } catch {
            url.stopAccessingSecurityScopedResource()
            throw error
        }
    }

    func unloadResource(resource: FSResource, options: FSTaskOptions) async throws {
        resourceURL?.stopAccessingSecurityScopedResource()
        resourceURL = nil
    }
}

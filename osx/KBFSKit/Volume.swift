// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

import Foundation
import FSKit

private final class Item: FSItem {
    let number: UInt64
    let type: ItemType
    let handlesQuarantine: Bool
    private let isKBFSControlFile: Bool
    let isErrorFile: Bool
    var isOpen = false // Protected by Volume.lock.
    var lookups: UInt64 = 1 // Protected by Volume.lock.
    var listing: DirectoryListing? // Protected by Volume.lock.
    var listingGeneration: UInt64 = 0 // Protected by Volume.lock.

    init(_ entry: Entry) {
        number = entry.id
        type = entry.type
        // Older KBFS builds handled quarantine for every item.
        handlesQuarantine = entry.handlesQuarantine ?? true
        isErrorFile = entry.type == .file && entry.name == ".kbfs_error"
        isKBFSControlFile = entry.type == .file && entry.name.hasPrefix(".kbfs_")
        super.init()
    }

    // Virtual KBFS files can change between opens without an inode notification.
    func coherency(for mode: FSVolume.DataCacheMode) -> FSVolume.KernelCacheCoherencyType {
        isKBFSControlFile || mode == .none ? .noCache : .readCache
    }
}

// Keep one unfinished enumeration per directory. A new enumeration always
// reads KBFS, even when an earlier caller stopped partway through a listing.
private final class DirectoryListing {
    let entries: [Entry]
    let parent: UInt64
    let namesOnly: Bool
    let version: FSDirectoryVerifier

    init(reply: Reply, namesOnly: Bool) {
        entries = reply.entries ?? []
        parent = reply.parent ?? FSItem.Identifier.rootDirectory.rawValue
        self.namesOnly = namesOnly
        var hash = Hasher()
        hash.combine(namesOnly)
        for entry in entries {
            hash.combine(entry.id)
            hash.combine(entry.name)
        }
        version = FSDirectoryVerifier(UInt64(truncatingIfNeeded: hash.finalize()) | 1)
    }
}

private extension FSItem {
    func item() throws -> Item {
        guard let item = self as? Item else { throw POSIXError(.ESTALE) }
        return item
    }
}

private extension FSFileName {
    func text() throws -> String {
        guard let string else { throw POSIXError(.EILSEQ) }
        return string
    }
}

private extension Entry {
    var type: FSItem.ItemType {
        switch kind {
        case "directory": return .directory
        case "symlink": return .symlink
        default: return .file
        }
    }

    var attributes: FSItem.Attributes {
        func timestamp(_ ns: Int64) -> timespec {
            let (seconds, nanos) = Int(ns).quotientAndRemainder(dividingBy: 1_000_000_000)
            if nanos < 0 { return timespec(tv_sec: seconds - 1, tv_nsec: nanos + 1_000_000_000) }
            return timespec(tv_sec: seconds, tv_nsec: nanos)
        }
        let a = FSItem.Attributes()
        a.fileID = FSItem.Identifier(id)
        a.parentID = FSItem.Identifier(parent)
        a.type = type
        a.supportsLimitedXAttrs = true
        // A directory may be readable even when one child's metadata isn't.
        if partial == true { return a }
        a.mode = mode
        a.uid = getuid()
        a.gid = getgid()
        a.linkCount = type == .directory ? 2 : 1
        a.size = size
        a.allocSize = size
        a.flags = 0
        a.modifyTime = timestamp(mtime)
        a.changeTime = timestamp(ctime)
        a.accessTime = a.modifyTime
        a.birthTime = a.changeTime
        return a
    }
}

final class Volume: FSVolume, FSVolume.Operations, FSVolume.ReadWriteOperations {
    private let bridge: Bridge
    private let lock = NSLock()
    private var items = [UInt64: Item]()
    private let root = FSItem.Identifier.rootDirectory.rawValue

    init(id: FSVolume.Identifier, bridge: Bridge) {
        self.bridge = bridge
        super.init(volumeID: id, volumeName: FSFileName(string: "Keybase"))
        bridge.observeChanges { [weak self] id in self?.invalidate(id) }
    }

    // Lookups of a live inode must return the same FSItem.
    private func resolve(_ request: Request) async throws -> Item {
        let entry = try await bridge.call(request).entry()
        return lock.withLock {
            if let item = items[entry.id] {
                item.lookups += 1
                return item
            }
            let item = Item(entry)
            items[entry.id] = item
            return item
        }
    }

    func activate(options: FSTaskOptions) async throws -> FSItem {
        try await resolve(Request(op: "getattr", id: root))
    }

    func mount(options: FSTaskOptions) async throws {}
    func unmount() async {
        await bridge.callAndLogError(Request(op: "sync", id: root))
        bridge.close()
    }
    func deactivate(options: FSDeactivateOptions) async throws { bridge.close() }

    func synchronize(flags: FSSyncFlags) async throws {
        let request = Request(op: "sync", id: root)
        if flags == .noWait {
            bridge.sendAndLogError(request)
        } else {
            _ = try await bridge.call(request)
        }
    }

    func reclaimItem(_ item: FSItem) async throws {
        let file = try item.item()
        let count = lock.withLock {
            guard items[file.number] === file,
                  file.tryReclaim({ self.items[file.number] = nil }) else { return UInt64(0) }
            return file.lookups
        }
        // A new lookup can already be in flight for the same inode.
        if count != 0 && file.number != root {
            await bridge.callAndLogError(Request(op: "forget", id: file.number, lookups: count))
        }
    }

    var volumeStatistics: FSStatFSResult {
        let result = FSStatFSResult(fileSystemTypeName: "kbfs")
        let stats = bridge.statistics(root: root)
        result.blockSize = stats?.Bsize ?? 4096
        result.ioSize = 128 * 1024
        result.totalBlocks = stats?.Blocks ?? 0
        result.freeBlocks = stats?.Bfree ?? 0
        result.availableBlocks = stats?.Bavail ?? 0
        return result
    }

    var supportedVolumeCapabilities: FSVolume.SupportedCapabilities {
        let capabilities = FSVolume.SupportedCapabilities()
        capabilities.caseFormat = .sensitive
        capabilities.supports64BitObjectIDs = true
        capabilities.supportsSymbolicLinks = true
        capabilities.doesNotSupportImmutableFiles = true
        return capabilities
    }

    var maximumFileSizeInBits: Int { Int64.bitWidth }
    var maximumXattrSize: Int { 8 << 20 }
    var maximumLinkCount: Int { 1 }
    var maximumNameLength: Int { 255 }
    var restrictsOwnershipChanges: Bool { true }
    var truncatesLongNames: Bool { false }

    func lookupItem(named name: FSFileName, inDirectory directory: FSItem) async throws -> (FSItem, FSFileName) {
        let request = try Request(op: "lookup", id: directory.item().number, name: name.text())
        return (try await resolve(request), name)
    }

    func attributes(_ desired: FSItem.GetAttributesRequest, of item: FSItem) async throws -> FSItem.Attributes {
        try await bridge.call(Request(op: "getattr", id: item.item().number)).entry().attributes
    }

    func setAttributes(_ attrs: FSItem.SetAttributesRequest, on item: FSItem) async throws -> FSItem.Attributes {
        var request = try Request(op: "setattr", id: item.item().number)
        var consumed: FSItem.Attribute = []
        if attrs.isValid(.mode) {
            request.mode = attrs.mode
            consumed.insert(.mode)
        }
        if attrs.isValid(.size) {
            request.size = attrs.size
            consumed.insert(.size)
        }
        if attrs.isValid(.modifyTime) {
            let t = attrs.modifyTime
            let ns = Int128(t.tv_sec) * 1_000_000_000 + Int128(t.tv_nsec)
            guard let mtime = Int64(exactly: ns) else { throw POSIXError(.EOVERFLOW) }
            request.mtime = mtime
            consumed.insert(.modifyTime)
        }
        let result = try await bridge.call(request).entry()
        attrs.consumedAttributes = consumed
        return result.attributes
    }

    func enumerateDirectory(_ directory: FSItem, startingAt cookie: FSDirectoryCookie,
                            verifier: FSDirectoryVerifier, attributes: FSItem.GetAttributesRequest?,
                            packer: FSDirectoryEntryPacker) async throws -> FSDirectoryVerifier {
        let dir = try directory.item()
        let id = dir.number
        let namesOnly = attributes == nil
        let listing: DirectoryListing
        let (cached, generation) = lock.withLock { (dir.listing, dir.listingGeneration) }
        if cookie != .initial, let cached,
           cached.namesOnly == namesOnly, verifier == .initial || verifier == cached.version {
            listing = cached
        } else {
            let reply = try await bridge.call(Request(op: "readdir", id: id, namesOnly: namesOnly))
            listing = DirectoryListing(reply: reply, namesOnly: namesOnly)
            if cookie != .initial && verifier != .initial && verifier != listing.version {
                throw FSError(.invalidDirectoryCookie)
            }
            // An invalidation may have arrived while this page was in flight.
            lock.withLock {
                if dir.listingGeneration == generation { dir.listing = listing }
            }
        }
        let dots = namesOnly ? 2 : 0
        let end = listing.entries.count + dots
        guard cookie.rawValue <= end else { throw FSError(.invalidDirectoryCookie) }
        for index in Int(cookie.rawValue)..<end {
            let next = FSDirectoryCookie(UInt64(index + 1))
            if index < dots {
                let parent = id == root ? root : listing.parent
                guard packer.packEntry(name: FSFileName(string: index == 0 ? "." : ".."),
                                       itemType: .directory, itemID: FSItem.Identifier(index == 0 ? id : parent),
                                       nextCookie: next, attributes: nil) else { return listing.version }
            } else {
                let e = listing.entries[index - dots]
                guard packer.packEntry(name: FSFileName(string: e.name), itemType: e.type,
                                       itemID: FSItem.Identifier(e.id), nextCookie: next,
                                       attributes: namesOnly ? nil : e.attributes) else { return listing.version }
            }
        }
        lock.withLock {
            if dir.listing === listing { dir.listing = nil }
        }
        return listing.version
    }

    func createItem(named name: FSFileName, type: FSItem.ItemType, inDirectory directory: FSItem,
                    attributes attrs: FSItem.SetAttributesRequest) async throws -> (FSItem, FSFileName) {
        guard type == .file || type == .directory else { throw POSIXError(.ENOTSUP) }
        let mode = attrs.isValid(.mode) ? attrs.mode : (type == .directory ? 0o700 : 0o600)
        let request = try Request(op: type == .directory ? "mkdir" : "create",
                                  id: directory.item().number, name: name.text(), mode: mode)
        let item = try await resolve(request)
        if attrs.isValid(.mode) { attrs.consumedAttributes = .mode }
        return (item, name)
    }

    func removeItem(_ item: FSItem, named name: FSFileName, fromDirectory directory: FSItem) async throws {
        let op = try item.item().type == .directory ? "rmdir" : "remove"
        _ = try await bridge.call(Request(op: op, id: directory.item().number, name: name.text()))
    }

    func renameItem(_ item: FSItem, inDirectory source: FSItem, named name: FSFileName,
                    to newName: FSFileName, inDirectory destination: FSItem, overItem: FSItem?) async throws -> FSFileName {
        _ = try await bridge.call(Request(op: "rename", id: source.item().number, name: name.text(),
                                    newName: newName.text(), newParent: destination.item().number))
        return newName
    }

    func createLink(to item: FSItem, named name: FSFileName, inDirectory directory: FSItem) async throws -> FSFileName {
        throw POSIXError(.ENOTSUP)
    }

    func createSymbolicLink(named name: FSFileName, inDirectory directory: FSItem,
                            attributes: FSItem.SetAttributesRequest, linkContents contents: FSFileName)
        async throws -> (FSItem, FSFileName) {
        let request = try Request(op: "symlink", id: directory.item().number, name: name.text(),
                                  target: contents.text(), mode: 0o700)
        return (try await resolve(request), name)
    }

    func readSymbolicLink(_ item: FSItem) async throws -> FSFileName {
        guard let target = try await bridge.call(Request(op: "readlink", id: item.item().number)).target else {
            throw POSIXError(.EIO)
        }
        return FSFileName(string: target)
    }

    func read(from item: FSItem, at offset: off_t, length: Int, into buffer: FSMutableFileDataBuffer) async throws -> Int {
        let reply = try await bridge.call(Request(op: "read", id: item.item().number, offset: offset, length: length))
        let data = reply.data
        guard data.count <= length, data.count <= buffer.length else { throw POSIXError(.EIO) }
        return buffer.withUnsafeMutableBytes { data.copyBytes(to: $0) }
    }

    func write(contents: Data, to item: FSItem, at offset: off_t) async throws -> Int {
        let file = try item.item()
        let reply = try await bridge.call(Request(op: "write", id: file.number, offset: offset), payload: contents)
        return reply.count ?? 0
    }
}

extension Volume: FSVolume.XattrHandler {
    func supportedXattrNames(for item: FSItem) -> [FSFileName] {
        guard (item as? Item)?.handlesQuarantine == true else { return [] }
        return [FSFileName(string: "com.apple.quarantine")]
    }

    func xattr(named name: FSFileName, of item: FSItem, context: FSContext) async throws -> FSGetXattrResult {
        let request = try Request(op: "getxattr", id: item.item().number, xattr: name.text())
        let value = try await bridge.call(request).data
        guard let result = FSGetXattrResult(xattrValue: value) else { throw POSIXError(.EIO) }
        return result
    }

    func setXattr(named name: FSFileName, to value: Data?, on item: FSItem,
                  policy: FSVolume.SetXattrPolicy, context: FSContext) async throws -> FSSetXattrResult {
        let operation: String
        switch policy {
        case .alwaysSet: operation = "set"
        case .mustCreate: operation = "create"
        case .mustReplace: operation = "replace"
        case .delete: operation = "delete"
        @unknown default: throw POSIXError(.EINVAL)
        }
        guard (value?.count ?? 0) <= maximumXattrSize else { throw POSIXError(.E2BIG) }
        guard operation == "delete" || value != nil else { throw POSIXError(.EINVAL) }
        let request = try Request(op: "setxattr", id: item.item().number, xattr: name.text(), policy: operation)
        _ = try await bridge.call(request, payload: operation == "delete" ? Data() : (value ?? Data()))
        guard let result = FSSetXattrResult(freeSpace: nil) else { throw POSIXError(.EIO) }
        return result
    }

    func xattrs(of item: FSItem, context: FSContext) async throws -> FSListXattrsResult {
        let names = try await bridge.call(Request(op: "listxattr", id: item.item().number)).xattrs ?? []
        guard let result = FSListXattrsResult(xattrNames: names.map({ FSFileName(string: $0) })) else {
            throw POSIXError(.EIO)
        }
        return result
    }
}

extension Volume: FSVolume.AccessCheckHandler {
    func checkAccess(to item: FSItem, requestedAccess access: FSVolume.AccessMask,
                     context: FSContext) async throws -> FSCheckAccessResult {
        // KBFS serves a single local user. Finder can also issue requests as root.
        guard context.effectiveUserID == getuid() || context.effectiveUserID == 0 else {
            throw POSIXError(.EACCES)
        }
        guard !access.contains(.takeOwnership) else { throw POSIXError(.EPERM) }

        // Keep deletion separate from writing. A favorite can be removed from
        // a read-only folder list without granting permission to create files.
        var mask: UInt32 = 0
        if access.contains(.readData) { mask |= UInt32(R_OK) }
        if !access.isDisjoint(with: [.writeData, .appendData]) { mask |= UInt32(W_OK) }
        if access.contains(.execute) { mask |= UInt32(X_OK) }
        let deleteItem = access.contains(.delete)
        let deleteChild = access.contains(.deleteChild)
        if mask != 0 || deleteItem || deleteChild {
            _ = try await bridge.call(Request(op: "access", id: item.item().number, mode: mask,
                                        deleteItem: deleteItem, deleteChild: deleteChild))
        }
        guard let result = FSCheckAccessResult(accessAllowed: true) else { throw POSIXError(.EIO) }
        return result
    }
}

extension Volume: FSVolume.DataCacheHandler {
    // Forward writes directly to KBFS. Allow cached reads until KBFS
    // reports an external change to this file or directory.
    func open(_ item: FSItem, modes: FSVolume.OpenModes, cacheMode: FSVolume.DataCacheMode,
              context: FSContext) async throws -> FSOpenItemResult {
        let file = try item.item()
        // A stat before open may have cached an older error log size.
        if file.isErrorFile { invalidate(file.number) }
        lock.withLock { file.isOpen = true }
        return FSOpenItemResult(grantedCoherency: file.coherency(for: cacheMode))
    }

    func upgrade(_ item: FSItem, cacheMode: FSVolume.DataCacheMode,
                 context: FSContext) async throws -> FSUpgradeItemResult {
        try FSUpgradeItemResult(grantedCoherency: item.item().coherency(for: cacheMode))
    }

    // Let KBFS batch ordinary writes. Only .kbfs_error holds a snapshot
    // that must be released before the next open.
    func close(_ item: FSItem, context: FSContext) async {
        guard let file = item as? Item else { return }
        lock.withLock { file.isOpen = false }
        if file.isErrorFile {
            await bridge.callAndLogError(Request(op: "release", id: file.number))
            invalidate(file.number)
        }
    }

    private func invalidate(_ id: UInt64) {
        // The kernel can call back into the volume during setCacheState.
        // Never hold the item lock or the request pipe lock across it.
        guard let item = lock.withLock({
            items[id]?.listing = nil
            items[id]?.listingGeneration &+= 1
            return items[id]
        }) else { return }
        if let error = setCacheState(for: item, cacheMode: .none, coherencyType: .noCache,
                                     action: .pushInvalidate) {
            NSLog("KBFS invalidation failed for %llu: %@", id, error.localizedDescription)
        } else if item.type == .file && lock.withLock({ item.isOpen }) {
            // Invalidation alone leaves the vnode's size unchanged until the
            // next stat. Wake readers waiting for growth, including tail -f.
            bridge.sendAndLogError(Request(op: "refresh", id: id))
        }
    }
}

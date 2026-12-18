// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

import Foundation
import Synchronization

// Only metadata passes through Codable. File and xattr bytes follow it verbatim.
struct Request: Encodable {
    let op: String
    let id: UInt64
    var name: String?
    var newName: String?
    var newParent: UInt64?
    var target: String?
    var offset: Int64?
    var length: Int?
    var namesOnly: Bool?
    var lookups: UInt64?
    var mode: UInt32?
    var deleteItem: Bool?
    var deleteChild: Bool?
    var size: UInt64?
    var mtime: Int64?
    var xattr: String?
    var policy: String?

    // Match the namespace and sync barriers in the Go dispatcher.
    var changesNamespace: Bool {
        switch op {
        case "create", "mkdir", "symlink", "rename", "remove", "rmdir": true
        default: false
        }
    }

    var isMutation: Bool {
        switch op {
        case "write", "setattr", "setxattr", "release", "forget", "sync": true
        default: changesNamespace
        }
    }

    var readsPath: Bool { op == "getxattr" || op == "listxattr" || op == "refresh" }
}

struct Entry: Decodable {
    let id, parent: UInt64
    let name, kind: String
    let mode: UInt32
    let size: UInt64
    let mtime, ctime: Int64
    let partial: Bool?
    let handlesQuarantine: Bool?
}

struct Reply: Decodable {
    // fuse.StatfsResponse uses the Go field names.
    struct Stats: Decodable {
        let Bsize: Int
        let Blocks, Bfree, Bavail: UInt64
    }

    let errno: Int32
    let attr: Entry?
    let parent: UInt64?
    let entries: [Entry]?
    let count: Int?
    let target: String?
    let stats: Stats?
    let xattrs: [String]?
    var data = Data()

    private enum CodingKeys: String, CodingKey {
        case errno, attr, parent, entries, count, target, stats, xattrs
    }

    func entry() throws -> Entry {
        guard let attr else { throw POSIXError(.EIO) }
        return attr
    }
}

final class Bridge: Sendable {
    private let requests: FileHandle
    private let replies: FileHandle
    private let changes: FileHandle
    private typealias Completion = @Sendable (Result<Reply, Error>) -> Void

    private struct Call: Sendable {
        let request: Request
        let metadata: Data
        let payload: Data
        let finish: Completion
    }

    private struct State {
        var nextID: UInt32 = 0
        var pending = [UInt32: Call]()
        var waiting = [Call]()
        var reads = 0
        var mutations = 0
        var closed = false
        var statsPending = false
        var lastStats: Reply.Stats?

        var nextCall: Int? {
            // Leave room for sync under stalled reads and for independent
            // reads and metadata when mutations back up behind a sync.
            guard !waiting.isEmpty else { return nil }
            if mutations == 0 {
                return reads < 12 ? 0 : waiting.firstIndex { $0.request.op != "read" }
            }
            // A read waiting on a mutation in Go would still occupy a slot.
            // Defer it here so an unrelated item can use that slot instead.
            var blocked = Set<UInt64>()
            var pathsBlocked = false
            func block(_ request: Request) {
                if request.op != "sync" { blocked.insert(request.id) }
                if let parent = request.newParent { blocked.insert(parent) }
                // A rename can change the paths of an entire subtree.
                if request.changesNamespace { pathsBlocked = true }
            }
            for call in pending.values where call.request.isMutation { block(call.request) }
            for (index, call) in waiting.enumerated() {
                let request = call.request
                if request.isMutation {
                    if mutations < 12 { return index }
                    block(request)
                    continue
                }
                if blocked.contains(request.id) || (pathsBlocked && request.readsPath) { continue }
                if request.op != "read" || reads < 12 { return index }
            }
            return nil
        }
    }

    private let state = Mutex(State())
    private let writer = DispatchQueue(label: "keybase.fs.requests")
    private let reader = DispatchQueue(label: "keybase.fs.replies")

    init(directory: URL) throws {
        func pipe(_ name: String, _ mode: Int32) throws -> FileHandle {
            let fd = open(directory.appendingPathComponent(name).path,
                          mode | O_NONBLOCK | O_CLOEXEC | O_NOFOLLOW)
            guard fd >= 0 else { throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO) }
            let file = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
            var info = stat()
            guard fstat(fd, &info) == 0, info.st_mode & S_IFMT == S_IFIFO,
                  info.st_uid == getuid() else {
                throw POSIXError(.EINVAL)
            }
            return file
        }
        replies = try pipe("replies", O_RDONLY)
        changes = try pipe("changes", O_RDONLY)
        requests = try pipe("requests-v2", O_WRONLY)
        guard fcntl(replies.fileDescriptor, F_SETFL, 0) == 0,
              fcntl(changes.fileDescriptor, F_SETFL, 0) == 0,
              fcntl(requests.fileDescriptor, F_SETNOSIGPIPE, 1) == 0 else {
            throw POSIXError(.EIO)
        }
    }

    // Each message is one little-endian item ID. KBFS closes the writer
    // when the request stream ends, waking this reader on unmount.
    func observeChanges(_ invalidate: @escaping (UInt64) -> Void) {
        DispatchQueue(label: "keybase.fs.changes").async { [changes] in
            do {
                while let data = try changes.read(upToCount: 8) {
                    guard data.count == 8 else { throw POSIXError(.EIO) }
                    invalidate(data.withUnsafeBytes { $0.loadUnaligned(as: UInt64.self) }.littleEndian)
                }
            } catch {
                NSLog("KBFS change stream failed: %@", error.localizedDescription)
            }
        }
    }

    func close() {
        fail(POSIXError(.EPIPE))
    }

    // Paired with go/kbfs/libfuse/internal/fskit. Each frame starts with
    // KBF2, then little-endian UInt32 request ID, metadata and payload sizes.
    private static let magic = Data("KBF2".utf8)

    // A full request pipe must not prevent close() from reaching the head
    // of the writer queue. When KBFS sees EOF it closes both return pipes.
    private func waitForSpace(_ fd: Int32) throws {
        var descriptor = pollfd(fd: fd, events: Int16(POLLOUT), revents: 0)
        while !state.withLock({ $0.closed }) {
            let n = poll(&descriptor, 1, 250)
            if n > 0 { return }
            if n < 0 && errno != EINTR { break }
        }
        throw POSIXError(.EPIPE)
    }

    private func writeAll(_ data: Data) throws {
        let fd = requests.fileDescriptor
        try data.withUnsafeBytes { buffer in
            guard let base = buffer.baseAddress else { return }
            var offset = 0
            while offset < buffer.count {
                let n = Darwin.write(fd, base + offset, buffer.count - offset)
                if n < 0 && errno == EINTR { continue }
                if n < 0 && errno == EAGAIN {
                    try waitForSpace(fd)
                    continue
                }
                guard n > 0 else { throw POSIXError(.EPIPE) }
                offset += n
            }
        }
    }

    private func readExactly(_ count: Int) throws -> Data {
        var data = Data(count: count)
        try data.withUnsafeMutableBytes { buffer in
            guard let base = buffer.baseAddress else { return }
            var offset = 0
            while offset < count {
                let n = Darwin.read(replies.fileDescriptor, base + offset, count - offset)
                if n < 0 && errno == EINTR { continue }
                guard n > 0 else { throw POSIXError(.EPIPE) }
                offset += n
            }
        }
        return data
    }

    // Complete each caller exactly once, including queued calls. Close each
    // handle on its own queue, never while that queue is using the descriptor.
    private func fail(_ error: Error) {
        let calls = state.withLock { state -> [Call] in
            guard !state.closed else { return [] }
            state.closed = true
            let calls = state.waiting + state.pending.values
            state.waiting.removeAll()
            state.pending.removeAll()
            writer.async { [requests] in try? requests.close() }
            reader.async { [replies] in try? replies.close() }
            return calls
        }
        for call in calls { call.finish(.failure(error)) }
    }

    private func submit(_ request: Request, payload: Data = Data(), finish: @escaping Completion) {
        let metadata: Data
        do {
            metadata = try JSONEncoder().encode(request)
            guard metadata.count + payload.count <= 16 << 20 else { throw POSIXError(.E2BIG) }
        } catch {
            finish(.failure(error))
            return
        }
        let accepted = state.withLock { state in
            guard !state.closed else { return false }
            state.waiting.append(Call(request: request, metadata: metadata, payload: payload, finish: finish))
            schedule(&state)
            return true
        }
        if !accepted { finish(.failure(POSIXError(.EPIPE))) }
    }

    // Register before sending. Queue one receive per frame, but let the
    // reply ID select its caller. Neither queue waits for the other.
    private func schedule(_ state: inout State) {
        while state.pending.count < 16, let index = state.nextCall {
            let call = state.waiting.remove(at: index)
            if call.request.op == "read" { state.reads += 1 }
            if call.request.isMutation { state.mutations += 1 }
            repeat { state.nextID &+= 1 } while state.pending[state.nextID] != nil
            let id = state.nextID
            state.pending[id] = call
            writer.async { self.send(call, id: id) }
            reader.async { self.receive() }
        }
    }

    private func send(_ call: Call, id: UInt32) {
        guard !state.withLock({ $0.closed }) else { return }
        do {
            let metadata = call.metadata, payload = call.payload
            var prefix = Self.magic
            withUnsafeBytes(of: id.littleEndian) { prefix.append(contentsOf: $0) }
            withUnsafeBytes(of: UInt32(metadata.count).littleEndian) { prefix.append(contentsOf: $0) }
            withUnsafeBytes(of: UInt32(payload.count).littleEndian) { prefix.append(contentsOf: $0) }
            prefix.append(metadata)
            try writeAll(prefix)
            if !payload.isEmpty { try writeAll(payload) }
        } catch {
            fail(error)
        }
    }

    private func receive() {
        guard !state.withLock({ $0.closed }) else { return }
        do {
            let header = try readExactly(16)
            guard header.starts(with: Self.magic) else { throw POSIXError(.EPROTO) }
            let (id, size, length) = header.withUnsafeBytes {
                ($0.loadUnaligned(fromByteOffset: 4, as: UInt32.self).littleEndian,
                 Int($0.loadUnaligned(fromByteOffset: 8, as: UInt32.self).littleEndian),
                 Int($0.loadUnaligned(fromByteOffset: 12, as: UInt32.self).littleEndian))
            }
            guard size > 0, size + length <= 64 << 20 else { throw POSIXError(.EOVERFLOW) }
            guard let request = state.withLock({ $0.pending[id]?.request }) else { throw POSIXError(.EPROTO) }
            let limit = request.op == "getxattr" ? 8 << 20 : (request.length ?? 0)
            guard length <= limit else { throw POSIXError(.EPROTO) }
            var reply = try JSONDecoder().decode(Reply.self, from: readExactly(size))
            if length > 0 { reply.data = try readExactly(length) }
            let call = state.withLock { state -> Call? in
                guard let call = state.pending.removeValue(forKey: id) else { return nil }
                if call.request.op == "read" { state.reads -= 1 }
                if call.request.isMutation { state.mutations -= 1 }
                schedule(&state)
                return call
            }
            if reply.errno == 0 {
                call?.finish(.success(reply))
            } else {
                call?.finish(.failure(POSIXError(POSIXErrorCode(rawValue: reply.errno) ?? .EIO)))
            }
        } catch {
            fail(error)
        }
    }

    func call(_ request: Request, payload: Data = Data()) async throws -> Reply {
        try await withCheckedThrowingContinuation { continuation in
            submit(request, payload: payload) { continuation.resume(with: $0) }
        }
    }

    // Close and unmount wait for their callbacks but can't return an error.
    func callAndLogError(_ request: Request) async {
        do {
            _ = try await call(request)
        } catch {
            NSLog("KBFS %@ failed: %@", request.op, error.localizedDescription)
        }
    }

    // FSKit queries free space synchronously on a queue needed for unmount.
    // A timeout leaves the request in flight, so reuse the cached figures
    // until it finishes instead of filling the bridge with statfs requests.
    func statistics(root: UInt64) -> Reply.Stats? {
        let refresh = state.withLock { state in
            guard !state.statsPending else { return false }
            state.statsPending = true
            return true
        }
        if refresh {
            let done = DispatchSemaphore(value: 0)
            submit(Request(op: "statfs", id: root)) { reply in
                self.state.withLock { state in
                    if let stats = try? reply.get().stats { state.lastStats = stats }
                    state.statsPending = false
                }
                done.signal()
            }
            _ = done.wait(timeout: .now() + .seconds(1))
        }
        return state.withLock { $0.lastStats }
    }

    func sendAndLogError(_ request: Request) {
        submit(request) { result in
            if case .failure(let error) = result {
                NSLog("KBFS %@ failed: %@", request.op, error.localizedDescription)
            }
        }
    }
}

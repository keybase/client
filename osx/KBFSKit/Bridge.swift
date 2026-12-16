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
    var mode: UInt32?
    var deleteItem: Bool?
    var deleteChild: Bool?
    var size: UInt64?
    var mtime: Int64?
    var xattr: String?
    var policy: String?
}

struct Entry: Decodable {
    let id, parent: UInt64
    let name, kind: String
    let mode: UInt32
    let size: UInt64
    let mtime, ctime: Int64
    let partial: Bool?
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
    private let requestID = Mutex<UInt32>(0)

    init(directory: URL) throws {
        func pipe(_ name: String, _ mode: Int32) throws -> FileHandle {
            let fd = open(directory.appendingPathComponent(name).path,
                          mode | O_NONBLOCK | O_CLOEXEC | O_NOFOLLOW)
            guard fd >= 0 else { throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO) }
            let file = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
            var info = stat()
            guard fstat(fd, &info) == 0, info.st_mode & S_IFMT == S_IFIFO,
                  info.st_uid == getuid(), fcntl(fd, F_SETFL, 0) == 0 else {
                throw POSIXError(.EINVAL)
            }
            return file
        }
        replies = try pipe("replies", O_RDONLY)
        changes = try pipe("changes", O_RDONLY)
        requests = try pipe("requests-v2", O_WRONLY)
        _ = fcntl(requests.fileDescriptor, F_SETNOSIGPIPE, 1)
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
        requestID.withLock { _ in
            try? requests.close()
            try? replies.close()
        }
    }

    // Paired with go/kbfs/libfuse/internal/fskit. Each frame starts with
    // KBF2, then little-endian UInt32 request ID, metadata and payload sizes.
    private static let magic = Data("KBF2".utf8)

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

    // Last close, unmount and asynchronous sync can't return errors to FSKit.
    func callAndLogError(_ request: Request) {
        do {
            _ = try call(request)
        } catch {
            NSLog("KBFS %@ failed: %@", request.op, error.localizedDescription)
        }
    }

    func call(_ request: Request, payload: Data = Data()) throws -> Reply {
        let metadata = try JSONEncoder().encode(request)
        guard metadata.count + payload.count <= 16 << 20 else { throw POSIXError(.E2BIG) }
        // One outstanding call. Never reuse the stream after a framing or I/O
        // failure, since a delayed reply would belong to the wrong request.
        let reply = try requestID.withLock { id in
            id &+= 1
            var prefix = Self.magic
            withUnsafeBytes(of: id.littleEndian) { prefix.append(contentsOf: $0) }
            withUnsafeBytes(of: UInt32(metadata.count).littleEndian) { prefix.append(contentsOf: $0) }
            withUnsafeBytes(of: UInt32(payload.count).littleEndian) { prefix.append(contentsOf: $0) }
            prefix.append(metadata)
            do {
                try requests.write(contentsOf: prefix)
                if !payload.isEmpty { try requests.write(contentsOf: payload) }
                let header = try readExactly(16)
                guard header.starts(with: Self.magic) else { throw POSIXError(.EPROTO) }
                let (replyID, size, length) = header.withUnsafeBytes {
                    ($0.loadUnaligned(fromByteOffset: 4, as: UInt32.self).littleEndian,
                     Int($0.loadUnaligned(fromByteOffset: 8, as: UInt32.self).littleEndian),
                     Int($0.loadUnaligned(fromByteOffset: 12, as: UInt32.self).littleEndian))
                }
                guard replyID == id else { throw POSIXError(.EPROTO) }
                guard size > 0, size + length <= 64 << 20 else { throw POSIXError(.EOVERFLOW) }
                let limit = request.op == "getxattr" ? 8 << 20 : (request.length ?? 0)
                guard length <= limit else { throw POSIXError(.EPROTO) }
                var reply = try JSONDecoder().decode(Reply.self, from: readExactly(size))
                if length > 0 { reply.data = try readExactly(length) }
                return reply
            } catch {
                try? requests.close()
                try? replies.close()
                throw error
            }
        }
        guard reply.errno == 0 else { throw POSIXError(POSIXErrorCode(rawValue: reply.errno) ?? .EIO) }
        return reply
    }
}

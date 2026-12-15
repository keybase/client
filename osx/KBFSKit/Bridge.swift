// Copyright 2026 Keybase Inc. All rights reserved.
// Use of this source code is governed by a BSD
// license that can be found in the LICENSE file.

import Foundation

// Newline-delimited JSON, paired with go/kbfs/libfuse/internal/fskit.
// Codable and encoding/json both use base64 for binary data.
struct Request: Encodable {
    let op: String
    let id: UInt64
    var name: String?
    var newName: String?
    var newParent: UInt64?
    var target: String?
    var offset: Int64?
    var length: Int?
    var data: Data?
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
    let data: Data?
    let count: Int?
    let target: String?
    let stats: Stats?
    let xattrs: [String]?

    func entry() throws -> Entry {
        guard let attr else { throw POSIXError(.EIO) }
        return attr
    }
}

final class Bridge {
    private let requests: FileHandle
    private let replies: FileHandle
    private let changes: FileHandle
    private let lock = NSLock()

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
        requests = try pipe("requests", O_WRONLY)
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
        lock.withLock {
            try? requests.close()
            try? replies.close()
        }
    }

    func call(_ request: Request) throws -> Reply {
        // One outstanding call. Never reuse the stream after a framing or I/O
        // failure, since a delayed reply would belong to the wrong request.
        var line = try JSONEncoder().encode(request)
        line.append(0x0a)
        guard line.count < 16 << 20 else { throw POSIXError(.E2BIG) }
        let reply = try lock.withLock {
            do {
                try requests.write(contentsOf: line)
                var result = Data()
                var chunk = [UInt8](repeating: 0, count: 64 * 1024)
                repeat {
                    // FileHandle.read(upToCount:) waits for a full buffer on a FIFO.
                    let count = Darwin.read(replies.fileDescriptor, &chunk, chunk.count)
                    if count < 0 && errno == EINTR { continue }
                    guard count > 0 else { throw POSIXError(.EPIPE) }
                    result.append(chunk, count: count)
                    guard result.count <= 64 << 20 else { throw POSIXError(.EOVERFLOW) }
                } while result.last != 0x0a
                return try JSONDecoder().decode(Reply.self, from: result)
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

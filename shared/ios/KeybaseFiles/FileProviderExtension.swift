// SPIKE: read-only Keybase location in the Files app. The extension runs its
// own cut-down service and KBFS through the Go framework (FPStart).

import FileProvider
import Foundation
import Keybasego
import UniformTypeIdentifiers
import os

private let log = Logger(subsystem: "com.keybase.app", category: "fileprovider")
private let rootPath = "/keybase"

private var sharedHome: String {
  FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: "group.keybase")?.path ?? ""
}

// Brings up the extension's own service and KBFS once; every caller blocks
// until it is up.
// The extension's own databases and caches; only config and keychain are
// shared with the app.
private var extHome: String {
  let home = (sharedHome as NSString).appendingPathComponent("Library/Caches/fileprovider-home")
  try? FileManager.default.createDirectory(atPath: home, withIntermediateDirectories: true)
  return home
}

private var extLogFile: String { (extHome as NSString).appendingPathComponent("fileprovider.log") }

private func ensureStarted() throws {
  let home = extHome
  let logFile = extLogFile
  var err: NSError?
  let start = Date()
  KeybaseFPStart(home, sharedHome, logFile, &err)
  if let err {
    log.error("FPStart failed: \(err.localizedDescription, privacy: .public)")
    throw goError(err)
  }
  let waited = Date().timeIntervalSince(start)
  if waited > 0.05 { log.info("FPStart waited \(waited, privacy: .public)s") }
}

private func footprintKB() -> UInt64 {
  var info = task_vm_info_data_t()
  var count = mach_msg_type_number_t(MemoryLayout<task_vm_info_data_t>.size / MemoryLayout<integer_t>.size)
  let kr = withUnsafeMutablePointer(to: &info) {
    $0.withMemoryRebound(to: integer_t.self, capacity: Int(count)) {
      task_info(mach_task_self_, task_flavor_t(TASK_VM_INFO), $0, &count)
    }
  }
  return kr == KERN_SUCCESS ? info.phys_footprint / 1024 : 0
}

private func logMemory(_ label: String) {
  log.info("MEM \(label, privacy: .public): footprint=\(footprintKB(), privacy: .public)KB go[\(KeybaseFPMemStats(), privacy: .public)]")
}

// Spike: measures the system's memory limit for this extension by touching
// 1 MB at a time and recording the footprint until the process is killed.
// Runs instead of everything else when Library/Caches/fp-ramp exists.
private func memoryRampIfFlagged() {
  let caches = (sharedHome as NSString).appendingPathComponent("Library/Caches")
  guard FileManager.default.fileExists(atPath: (caches as NSString).appendingPathComponent("fp-ramp")) else { return }
  let path = (extHome as NSString).appendingPathComponent("ramp.log")
  if !FileManager.default.fileExists(atPath: path) {
    FileManager.default.createFile(atPath: path, contents: nil)
  }
  guard let file = FileHandle(forWritingAtPath: path) else { return }
  file.seekToEndOfFile()
  let pid = ProcessInfo.processInfo.processIdentifier
  var blocks: [UnsafeMutableRawPointer] = []
  while true {
    let block = malloc(1 << 20)!
    memset(block, 1, 1 << 20)
    blocks.append(block)
    file.write("\(Date().timeIntervalSince1970) pid=\(pid) blocks=\(blocks.count) footprint=\(footprintKB())KB\n".data(using: .utf8)!)
    try? file.synchronize()
    usleep(30_000)
  }
}

private struct Entry: Decodable {
  let name: String
  let isDir: Bool
  let size: Int
  let mtimeMs: Int64
  let writable: Bool
}

private func path(for id: NSFileProviderItemIdentifier) -> String {
  id == .rootContainer ? rootPath : id.rawValue
}

private func identifier(for path: String) -> NSFileProviderItemIdentifier {
  path == rootPath ? .rootContainer : NSFileProviderItemIdentifier(path)
}

private func goError(_ err: NSError?) -> NSError {
  log.error("go error: \(err?.localizedDescription ?? "nil", privacy: .public)")
  let msg = err?.localizedDescription ?? ""
  if msg.contains("not reachable") || msg.contains("no such file") {
    return NSFileProviderError(.serverUnreachable) as NSError
  }
  if msg.contains("does not exist") || msg.contains("not found") {
    return NSFileProviderError(.noSuchItem) as NSError
  }
  // File Provider rejects errors outside its own and the Cocoa domains.
  var info: [String: Any] = [:]
  if let err { info[NSUnderlyingErrorKey] = err }
  return NSError(domain: NSFileProviderErrorDomain, code: NSFileProviderError.serverUnreachable.rawValue, userInfo: info)
}

final class Item: NSObject, NSFileProviderItem {
  let path: String
  private let entry: Entry

  fileprivate init(path: String, entry: Entry) {
    self.path = path
    self.entry = entry
  }

  var itemIdentifier: NSFileProviderItemIdentifier { identifier(for: path) }
  var parentItemIdentifier: NSFileProviderItemIdentifier {
    identifier(for: (path as NSString).deletingLastPathComponent)
  }
  var filename: String { path == rootPath ? "Keybase" : entry.name }
  var contentType: UTType {
    entry.isDir ? .folder : (UTType(filenameExtension: (entry.name as NSString).pathExtension) ?? .data)
  }
  var capabilities: NSFileProviderItemCapabilities {
    entry.isDir ? [.allowsReading, .allowsContentEnumerating] : [.allowsReading]
  }
  var documentSize: NSNumber? { entry.isDir ? nil : NSNumber(value: entry.size) }
  // KBFS reports 0 for its virtual folders; the system can't set that date.
  var contentModificationDate: Date? {
    entry.mtimeMs > 0 ? Date(timeIntervalSince1970: Double(entry.mtimeMs) / 1000) : nil
  }
  // No change tracking in the spike: a version from size+mtime is enough for
  // the system to notice a re-listed file differs.
  var itemVersion: NSFileProviderItemVersion {
    let v = "\(entry.size)-\(entry.mtimeMs)".data(using: .utf8)!
    return NSFileProviderItemVersion(contentVersion: v, metadataVersion: v)
  }
}

private func rootItem() -> Item {
  Item(path: rootPath, entry: Entry(name: "Keybase", isDir: true, size: 0, mtimeMs: 0, writable: false))
}

private func list(_ dir: String) throws -> [Item] {
  if dir == rootPath {
    return ["private", "public", "team"].map {
      Item(path: "\(rootPath)/\($0)", entry: Entry(name: $0, isDir: true, size: 0, mtimeMs: 0, writable: false))
    }
  }
  try ensureStarted()
  var err: NSError?
  let json = KeybaseFPList(sharedHome, dir, &err)
  if err != nil { throw goError(err) }
  let entries = try JSONDecoder().decode([Entry].self, from: Data(json.utf8))
  return entries.map { Item(path: (dir as NSString).appendingPathComponent($0.name), entry: $0) }
}

final class Enumerator: NSObject, NSFileProviderEnumerator {
  private let dir: String?

  init(dir: String?) {
    self.dir = dir
  }

  func invalidate() {}

  func enumerateItems(for observer: NSFileProviderEnumerationObserver, startingAt page: NSFileProviderPage) {
    guard let dir else {
      observer.finishEnumerating(upTo: nil)
      return
    }
    DispatchQueue.global(qos: .userInitiated).async {
      let start = Date()
      do {
        let items = try list(dir)
        log.info("list \(dir, privacy: .public): \(items.count) items in \(Date().timeIntervalSince(start), privacy: .public)s")
        observer.didEnumerate(items)
        observer.finishEnumerating(upTo: nil)
      } catch {
        observer.finishEnumeratingWithError(error)
      }
      logMemory("after list")
    }
  }

  func enumerateChanges(for observer: NSFileProviderChangeObserver, from anchor: NSFileProviderSyncAnchor) {
    observer.finishEnumeratingChanges(upTo: anchor, moreComing: false)
  }

  func currentSyncAnchor(completionHandler: @escaping (NSFileProviderSyncAnchor?) -> Void) {
    completionHandler(NSFileProviderSyncAnchor(Data("0".utf8)))
  }
}

final class FileProviderExtension: NSObject, NSFileProviderReplicatedExtension {
  required init(domain: NSFileProviderDomain) {
    super.init()
    logMemory("init")
    DispatchQueue.global(qos: .userInitiated).async {
      // With no request from Files in flight the system freezes the
      // extension, so hold it awake while the self test runs.
      let done = DispatchSemaphore(value: 0)
      ProcessInfo.processInfo.performExpiringActivity(withReason: "Keybase self test") { expired in
        if expired { return }
        memoryRampIfFlagged()
        var err: NSError?
        KeybaseFPSelfTest(extHome, sharedHome, extLogFile, &err)
        done.signal()
      }
      done.wait()
      try? ensureStarted()
      logMemory("after start")
    }
  }

  func invalidate() {}

  func item(for identifier: NSFileProviderItemIdentifier, request: NSFileProviderRequest,
            completionHandler: @escaping (NSFileProviderItem?, Error?) -> Void) -> Progress {
    if identifier == .rootContainer {
      completionHandler(rootItem(), nil)
      return Progress()
    }
    let p = path(for: identifier)
    if let top = try? list(rootPath).first(where: { $0.path == p }) {
      completionHandler(top, nil)
      return Progress()
    }
    DispatchQueue.global(qos: .userInitiated).async {
      do { try ensureStarted() } catch {
        completionHandler(nil, error)
        return
      }
      var err: NSError?
      let json = KeybaseFPStat(sharedHome, p, &err)
      if err != nil {
        completionHandler(nil, goError(err))
        return
      }
      do {
        let e = try JSONDecoder().decode(Entry.self, from: Data(json.utf8))
        completionHandler(Item(path: p, entry: e), nil)
      } catch {
        completionHandler(nil, error)
      }
    }
    return Progress()
  }

  func fetchContents(for itemIdentifier: NSFileProviderItemIdentifier, version requestedVersion: NSFileProviderItemVersion?,
                     request: NSFileProviderRequest,
                     completionHandler: @escaping (URL?, NSFileProviderItem?, Error?) -> Void) -> Progress {
    let p = path(for: itemIdentifier)
    let progress = Progress(totalUnitCount: 1)
    DispatchQueue.global(qos: .userInitiated).async {
      do { try ensureStarted() } catch {
        completionHandler(nil, nil, error)
        return
      }
      let start = Date()
      let dir = URL(fileURLWithPath: NSTemporaryDirectory()).appendingPathComponent(UUID().uuidString)
      try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
      let dest = dir.appendingPathComponent((p as NSString).lastPathComponent)
      var err: NSError?
      if !KeybaseFPDownload(sharedHome, p, dest.path, &err) {
        completionHandler(nil, nil, goError(err))
        return
      }
      var statErr: NSError?
      let json = KeybaseFPStat(sharedHome, p, &statErr)
      let entry = (try? JSONDecoder().decode(Entry.self, from: Data(json.utf8)))
        ?? Entry(name: dest.lastPathComponent, isDir: false, size: 0, mtimeMs: 0, writable: false)
      log.info("fetch \(p, privacy: .public): \(entry.size) bytes in \(Date().timeIntervalSince(start), privacy: .public)s")
      progress.completedUnitCount = 1
      completionHandler(dest, Item(path: p, entry: entry), nil)
      logMemory("after fetch")
    }
    return progress
  }

  func createItem(basedOn itemTemplate: NSFileProviderItem, fields: NSFileProviderItemFields, contents url: URL?,
                  options: NSFileProviderCreateItemOptions = [], request: NSFileProviderRequest,
                  completionHandler: @escaping (NSFileProviderItem?, NSFileProviderItemFields, Bool, Error?) -> Void) -> Progress {
    completionHandler(nil, [], false, NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
    return Progress()
  }

  func modifyItem(_ item: NSFileProviderItem, baseVersion version: NSFileProviderItemVersion,
                  changedFields: NSFileProviderItemFields, contents newContents: URL?,
                  options: NSFileProviderModifyItemOptions = [], request: NSFileProviderRequest,
                  completionHandler: @escaping (NSFileProviderItem?, NSFileProviderItemFields, Bool, Error?) -> Void) -> Progress {
    completionHandler(nil, [], false, NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
    return Progress()
  }

  func deleteItem(identifier: NSFileProviderItemIdentifier, baseVersion version: NSFileProviderItemVersion,
                  options: NSFileProviderDeleteItemOptions = [], request: NSFileProviderRequest,
                  completionHandler: @escaping (Error?) -> Void) -> Progress {
    completionHandler(NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
    return Progress()
  }

  func enumerator(for containerItemIdentifier: NSFileProviderItemIdentifier,
                  request: NSFileProviderRequest) throws -> NSFileProviderEnumerator {
    if containerItemIdentifier == .workingSet || containerItemIdentifier == .trashContainer {
      return Enumerator(dir: nil)
    }
    return Enumerator(dir: path(for: containerItemIdentifier))
  }
}

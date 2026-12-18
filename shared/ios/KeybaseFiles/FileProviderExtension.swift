// Read-only Keybase location in the Files app. The system kills this
// extension above 20 MB, so it reads KBFS through a small Go reader
// (go/fpreader) with keys the app has already verified, not the full service.

import FileProvider
import Foundation
import Fpreader
import UniformTypeIdentifiers
import os

private let log = Logger(subsystem: "com.keybase.app", category: "fileprovider")
private let rootPath = "/keybase"

private var sharedHome: String {
  FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: "group.keybase")?.path ?? ""
}

private var extHome: String {
  let home = (sharedHome as NSString).appendingPathComponent("Library/Application Support/fileprovider-home")
  try? FileManager.default.createDirectory(atPath: home, withIntermediateDirectories: true)
  return home
}

private let configureLock = NSLock()
// The label of the keychain item the reader was configured from; the app
// changes it on every save.
private var configuredFrom: String?
// The account the reader was configured for, "" after a logout, nil until
// this process has read the keychain item.
private var configuredUID: String?

private let keysQuery: [String: Any] = [
  kSecClass as String: kSecClassGenericPassword,
  kSecAttrService as String: "keybase-fpreader",
  kSecAttrAccount as String: "bundle",
]

// The app saves the folder keys while a user is logged in and deletes them on
// logout or account switch. Checked before every request: only the item's
// attributes are read unless it changed.
private func ensureConfigured() throws {
  configureLock.lock()
  defer { configureLock.unlock() }
  var attrsQuery = keysQuery
  attrsQuery[kSecReturnAttributes as String] = true
  var attrs: CFTypeRef?
  let status = SecItemCopyMatching(attrsQuery as CFDictionary, &attrs)
  guard status == errSecSuccess, let label = (attrs as? [String: Any])?[kSecAttrLabel as String] as? String
  else {
    // Locked (errSecInteractionNotAllowed) is not a logout: keep the reader.
    if status == errSecItemNotFound, configuredFrom != nil {
      FpreaderReset()
      configuredFrom = nil
      configuredUID = ""
    }
    log.error("no folder keys from the app: status=\(status)")
    throw NSFileProviderError(.notAuthenticated) as NSError
  }
  if label == configuredFrom { return }
  var logErr: NSError?
  FpreaderSetLogFile((extHome as NSString).appendingPathComponent("fpreader.log"), &logErr)
  var dataQuery = keysQuery
  dataQuery[kSecReturnData as String] = true
  var out: CFTypeRef?
  guard SecItemCopyMatching(dataQuery as CFDictionary, &out) == errSecSuccess, let data = out as? Data else {
    throw NSFileProviderError(.notAuthenticated) as NSError
  }
  // Matches the app: libkb's keychain items carry no access group on the
  // simulator.
  #if targetEnvironment(simulator)
    let accessGroupOverride = true
  #else
    let accessGroupOverride = false
  #endif
  var err: NSError?
  FpreaderConfigure(String(decoding: data, as: UTF8.self), extHome, sharedHome, accessGroupOverride, &err)
  if let err {
    FpreaderReset()
    configuredFrom = nil
    throw goError(err)
  }
  configuredFrom = label
  configuredUID = (try? JSONDecoder().decode(BundleUID.self, from: data))?.uid ?? ""
}

private struct BundleUID: Decodable {
  let uid: String
}

private struct Entry: Decodable {
  let name: String
  let isDir: Bool
  let size: Int
  let mtimeMs: Int64
}

private func path(for id: NSFileProviderItemIdentifier) -> String {
  id == .rootContainer ? rootPath : id.rawValue
}

private func identifier(for path: String) -> NSFileProviderItemIdentifier {
  path == rootPath ? .rootContainer : NSFileProviderItemIdentifier(path)
}

private func goError(_ err: NSError?) -> NSError {
  log.error("go error: \(err?.localizedDescription ?? "nil")")
  let msg = err?.localizedDescription ?? ""
  if msg.contains("open Keybase") {
    // Files offers to open the app, which loads the keys.
    return NSFileProviderError(.notAuthenticated) as NSError
  }
  if msg.contains("does not exist") {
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
  // A version from size+mtime is enough for the system to notice a re-listed
  // file differs.
  var version: String { "\(entry.size)-\(entry.mtimeMs)" }
  var itemVersion: NSFileProviderItemVersion {
    let v = Data(version.utf8)
    return NSFileProviderItemVersion(contentVersion: v, metadataVersion: v)
  }
}

private func rootItem() -> Item {
  Item(path: rootPath, entry: Entry(name: "Keybase", isDir: true, size: 0, mtimeMs: 0))
}

private func list(_ dir: String) throws -> [Item] {
  if dir == rootPath {
    return ["private", "team"].map {
      Item(path: "\(rootPath)/\($0)", entry: Entry(name: $0, isDir: true, size: 0, mtimeMs: 0))
    }
  }
  try ensureConfigured()
  var err: NSError?
  let json = FpreaderList(dir, &err)
  if err != nil { throw goError(err) }
  let entries = try JSONDecoder().decode([Entry].self, from: Data(json.utf8))
  return entries.map { Item(path: (dir as NSString).appendingPathComponent($0.name), entry: $0) }
}

private func revision(_ dir: String) throws -> Int64 {
  try ensureConfigured()
  var rev: Int64 = 0
  var err: NSError?
  if !FpreaderRevision(dir, &rev, &err) { throw goError(err) }
  return rev
}

// What the working set last reported: each folder Files has listed with its
// children's versions, the revision of each top-level folder they were last
// compared at, and when Files last used each top-level folder. The anchor is
// epoch:counter; a new state gets a new epoch, so anchors from before it
// expire. evictAt holds when each file Files downloaded becomes due for
// eviction; the app reads it too.
private struct ChangeState: Codable, Equatable {
  var epoch = UUID().uuidString
  var uid = ""
  var counter = 0
  var revisions: [String: Int64] = [:]
  var folders: [String: [String: String]] = [:]
  var usedAt: [String: Date] = [:]
  var evictAt: [String: Date] = [:]

  var anchor: NSFileProviderSyncAnchor { NSFileProviderSyncAnchor(Data("\(epoch):\(counter)".utf8)) }

  // Forgets dir and every folder under it.
  mutating func drop(_ dir: String) {
    for key in folders.keys where key == dir || key.hasPrefix(dir + "/") {
      folders[key] = nil
    }
    for key in revisions.keys where key == dir || key.hasPrefix(dir + "/") {
      revisions[key] = nil
    }
  }

  // Notes that Files used top, at most once an hour so lookups rarely write.
  mutating func use(_ top: String) {
    if let at = usedAt[top], Date().timeIntervalSince(at) < 3600 { return }
    usedAt[top] = Date()
  }
}

// How long Files' last use of a top-level folder keeps its changes tracked.
private let trackUsedFor: TimeInterval = 24 * 3600

private let changesLock = NSLock()
private var changesURL: URL {
  URL(fileURLWithPath: (extHome as NSString).appendingPathComponent("changes.json"))
}
// The saved state as last read or written, and the file's modification date
// then (nil if it was missing).
private var changesCache: (state: ChangeState?, modified: Date?)?

private func changesModified() -> Date? {
  (try? FileManager.default.attributesOfItem(atPath: changesURL.path))?[.modificationDate] as? Date
}

// Runs f on the saved state, starting over if it belongs to another account.
// The file is read again only when it changed since. Callers configure the
// reader first, so the account is known.
private func withChanges<T>(_ f: (inout ChangeState) throws -> T) rethrows -> T {
  changesLock.lock()
  defer { changesLock.unlock() }
  let modified = changesModified()
  if changesCache == nil || changesCache?.modified != modified {
    let state = (try? Data(contentsOf: changesURL)).flatMap { try? JSONDecoder().decode(ChangeState.self, from: $0) }
    changesCache = (state, modified)
  }
  let loaded = changesCache?.state
  var state = loaded ?? ChangeState()
  if let uid = currentUID(), state.uid != uid {
    state = ChangeState()
    state.uid = uid
  }
  let out = try f(&state)
  if state != loaded, let data = try? JSONEncoder().encode(state), (try? data.write(to: changesURL, options: .atomic)) != nil {
    changesCache = (state, changesModified())
  }
  return out
}

// The top-level folder holding a path, such as /keybase/private/x; nil above
// them, where listings come from the folder keys rather than the servers.
private func topFolder(_ path: String) -> String? {
  let parts = path.split(separator: "/", omittingEmptySubsequences: false)
  return parts.count >= 4 ? parts.prefix(4).joined(separator: "/") : nil
}

// The revision of dir's top-level folder, if none is saved for it yet. Read
// before listing dir, so a change made in between is compared again later.
private func unsavedRevision(_ dir: String) -> Int64? {
  guard let top = topFolder(dir), (try? ensureConfigured()) != nil,
        withChanges({ $0.revisions[top] }) == nil else { return nil }
  return try? revision(top)
}

// Remembers what Files was just shown for dir, and rev from unsavedRevision.
// An older revision kept for the other folders it covers still holds: they
// haven't been compared since.
private func recordListing(_ dir: String, _ items: [Item], _ rev: Int64?) {
  guard dir != rootPath else { return }
  let top = topFolder(dir)
  withChanges { state in
    state.folders[dir] = Dictionary(items.map { (($0.path as NSString).lastPathComponent, $0.version) },
                                    uniquingKeysWith: { a, _ in a })
    if let top {
      state.use(top)
      if let rev, state.revisions[top] == nil { state.revisions[top] = rev }
    }
  }
}

private func recordUse(_ path: String) {
  guard let top = topFolder(path) else { return }
  withChanges { $0.use(top) }
}

private func currentUID() -> String? {
  configureLock.lock()
  defer { configureLock.unlock() }
  return configuredUID
}

private let signalLock = NSLock()
private var lastSignal = Date.distantPast
private var lastEvict = Date.distantPast

// How long a downloaded file stays on the phone after Files last fetched or
// used it.
private let evictAfter: TimeInterval = 24 * 3600

// Restarts the eviction clock of a downloaded file; with onlyListed, only if
// it is already listed, so files that were never downloaded aren't added.
private func restartEvictClock(_ id: NSFileProviderItemIdentifier, onlyListed: Bool = false) {
  withChanges { state in
    if onlyListed, state.evictAt[id.rawValue] == nil { return }
    state.evictAt[id.rawValue] = Date().addingTimeInterval(evictAfter)
  }
}

// Makes the downloaded files that are due dataless again, at most every
// 10 min. A file that is open or fails to evict stays listed and is tried
// again next time.
private func evictUnused(_ domain: NSFileProviderDomain) {
  signalLock.lock()
  let due = Date().timeIntervalSince(lastEvict) >= 600
  if due { lastEvict = Date() }
  signalLock.unlock()
  guard due, let manager = NSFileProviderManager(for: domain) else { return }
  let now = Date()
  let expired = withChanges { $0.evictAt.filter { $0.value <= now } }
  for (id, at) in expired {
    manager.evictItem(identifier: NSFileProviderItemIdentifier(id)) { err in
      if let err = err as NSError?,
         err.domain != NSFileProviderErrorDomain || err.code != NSFileProviderError.noSuchItem.rawValue
      {
        log.info("evict: \(err.domain, privacy: .public) \(err.code)")
        return
      }
      // Kept if fetched again meanwhile.
      withChanges { state in
        if state.evictAt[id] == at { state.evictAt[id] = nil }
      }
    }
  }
}

// Asks the system to fetch the working set's changes, at most every 5 s.
private func signalChanges(_ domain: NSFileProviderDomain) {
  signalLock.lock()
  let due = Date().timeIntervalSince(lastSignal) >= 5
  if due { lastSignal = Date() }
  signalLock.unlock()
  guard due else { return }
  NSFileProviderManager(for: domain)?.signalEnumerator(for: .workingSet) { err in
    if let err { log.info("signal working set: \(err.localizedDescription, privacy: .public)") }
  }
}

// Re-lists the remembered folders whose top-level folder Files used in the
// last day and has a new revision, and the ones above top-level folders,
// which cost no request. Folders in top-level folders not used for a day are
// forgotten.
private func changesSince(_ anchor: NSFileProviderSyncAnchor) throws
  -> (updated: [Item], deleted: [NSFileProviderItemIdentifier], anchor: NSFileProviderSyncAnchor)
{
  try ensureConfigured()
  let uid = currentUID()
  // Thrown, so nothing is saved or reported, if the reader was configured for
  // another account meanwhile.
  let switched = NSError(domain: NSFileProviderErrorDomain, code: NSFileProviderError.serverUnreachable.rawValue)
  return try withChanges { state in
    guard anchor == state.anchor else { throw NSFileProviderError(.syncAnchorExpired) }
    var updated: [Item] = []
    var deleted: Set<String> = []
    for (top, dirs) in Dictionary(grouping: state.folders.keys, by: topFolder) {
      var rev: Int64?
      if let top {
        guard let at = state.usedAt[top], Date().timeIntervalSince(at) < trackUsedFor else {
          state.drop(top)
          continue
        }
        guard let r = try? revision(top), r != state.revisions[top] else { continue }
        rev = r
      }
      var failed = false
      for dir in dirs.sorted() where state.folders[dir] != nil {
        let items: [Item]
        do {
          items = try list(dir)
        } catch let err as NSError
          where err.domain == NSFileProviderErrorDomain && err.code == NSFileProviderError.noSuchItem.rawValue
        {
          deleted.insert(dir)
          state.drop(dir)
          continue
        } catch let err as NSError
          where (err.userInfo[NSUnderlyingErrorKey] as? NSError)?.localizedDescription.contains("not a directory") == true
        {
          // Replaced by a file, which its parent's listing reports.
          state.drop(dir)
          continue
        } catch {
          failed = true
          continue
        }
        let old = state.folders[dir] ?? [:]
        var now: [String: String] = [:]
        for item in items {
          let name = (item.path as NSString).lastPathComponent
          now[name] = item.version
          if old[name] != item.version { updated.append(item) }
        }
        state.folders[dir] = now
        for name in old.keys where now[name] == nil {
          let gone = (dir as NSString).appendingPathComponent(name)
          deleted.insert(gone)
          state.drop(gone)
        }
      }
      // A folder that couldn't be listed is compared again next time.
      if let top, let rev, !failed, state.folders.keys.contains(where: { topFolder($0) == top }) {
        state.revisions[top] = rev
      }
    }
    if currentUID() != uid { throw switched }
    state.usedAt = state.usedAt.filter { Date().timeIntervalSince($0.value) < trackUsedFor }
    if !updated.isEmpty || !deleted.isEmpty { state.counter += 1 }
    return (updated, deleted.map { identifier(for: $0) }, state.anchor)
  }
}

final class Enumerator: NSObject, NSFileProviderEnumerator {
  private let dir: String?
  private let workingSet: Bool
  private let domain: NSFileProviderDomain

  init(dir: String?, workingSet: Bool = false, domain: NSFileProviderDomain) {
    self.dir = dir
    self.workingSet = workingSet
    self.domain = domain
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
        let rev = unsavedRevision(dir)
        let items = try list(dir)
        log.info("list \(dir): \(items.count) items in \(Date().timeIntervalSince(start), privacy: .public)s")
        observer.didEnumerate(items)
        observer.finishEnumerating(upTo: nil)
        recordListing(dir, items, rev)
        signalChanges(self.domain)
        evictUnused(self.domain)
      } catch {
        observer.finishEnumeratingWithError(error)
      }
    }
  }

  // Only the working set reports changes; the system ignores signals for
  // other containers of a replicated extension.
  func enumerateChanges(for observer: NSFileProviderChangeObserver, from anchor: NSFileProviderSyncAnchor) {
    guard workingSet else {
      observer.finishEnumeratingChanges(upTo: anchor, moreComing: false)
      return
    }
    DispatchQueue.global(qos: .utility).async {
      do {
        let changes = try changesSince(anchor)
        if !changes.updated.isEmpty { observer.didUpdate(changes.updated) }
        if !changes.deleted.isEmpty { observer.didDeleteItems(withIdentifiers: changes.deleted) }
        log.info("changes: \(changes.updated.count) updated, \(changes.deleted.count) deleted")
        observer.finishEnumeratingChanges(upTo: changes.anchor, moreComing: false)
      } catch {
        observer.finishEnumeratingWithError(error)
      }
    }
  }

  func currentSyncAnchor(completionHandler: @escaping (NSFileProviderSyncAnchor?) -> Void) {
    guard workingSet else {
      completionHandler(NSFileProviderSyncAnchor(Data("0".utf8)))
      return
    }
    DispatchQueue.global(qos: .utility).async {
      try? ensureConfigured()
      completionHandler(withChanges { $0.anchor })
    }
  }
}

final class FileProviderExtension: NSObject, NSFileProviderReplicatedExtension {
  private let domain: NSFileProviderDomain

  required init(domain: NSFileProviderDomain) {
    self.domain = domain
    super.init()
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
      do { try ensureConfigured() } catch {
        completionHandler(nil, error)
        return
      }
      var err: NSError?
      let json = FpreaderStat(p, &err)
      if err != nil {
        log.info("stat \(p) failed")
        completionHandler(nil, goError(err))
        return
      }
      do {
        let e = try JSONDecoder().decode(Entry.self, from: Data(json.utf8))
        completionHandler(Item(path: p, entry: e), nil)
        recordUse(p)
        signalChanges(self.domain)
        evictUnused(self.domain)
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
      do { try ensureConfigured() } catch {
        completionHandler(nil, nil, error)
        return
      }
      let start = Date()
      let dir = URL(fileURLWithPath: NSTemporaryDirectory()).appendingPathComponent(UUID().uuidString)
      try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
      let dest = dir.appendingPathComponent((p as NSString).lastPathComponent)
      var err: NSError?
      if !FpreaderDownload(p, dest.path, &err) {
        try? FileManager.default.removeItem(at: dir)
        completionHandler(nil, nil, goError(err))
        return
      }
      var statErr: NSError?
      let json = FpreaderStat(p, &statErr)
      let entry = (try? JSONDecoder().decode(Entry.self, from: Data(json.utf8)))
        ?? Entry(name: dest.lastPathComponent, isDir: false, size: 0, mtimeMs: 0)
      log.info("fetch \(p): \(entry.size) bytes in \(Date().timeIntervalSince(start), privacy: .public)s")
      progress.completedUnitCount = 1
      completionHandler(dest, Item(path: p, entry: entry), nil)
      restartEvictClock(itemIdentifier)
      recordUse(p)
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
    // Opening a downloaded file restarts its eviction clock. Nothing else can
    // change: the location is read-only.
    guard changedFields.contains(.lastUsedDate), (item.lastUsedDate ?? nil) != nil else {
      completionHandler(nil, [], false, NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
      return Progress()
    }
    DispatchQueue.global(qos: .utility).async {
      if changedFields == .lastUsedDate {
        // Returning the item as the system sent it accepts the new date.
        completionHandler(item, [], false, nil)
      } else {
        completionHandler(nil, [], false, NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
      }
      try? ensureConfigured()
      restartEvictClock(item.itemIdentifier, onlyListed: true)
      recordUse(path(for: item.itemIdentifier))
    }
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
    let listed = containerItemIdentifier != .workingSet && containerItemIdentifier != .trashContainer
    // Files lists a folder only the first time it is opened, but asks for its
    // enumerator again when it is shown, so the change check is asked for here.
    if listed { signalChanges(domain) }
    return Enumerator(dir: listed ? path(for: containerItemIdentifier) : nil,
                      workingSet: containerItemIdentifier == .workingSet, domain: domain)
  }
}

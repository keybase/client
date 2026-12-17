import BackgroundTasks
internal import Expo
import React
import ReactAppDependencyProvider
import KBCommon
import UIKit
import UserNotifications
import AVFoundation
import FileProvider
import Keybasego
import os

private let log = Logger(subsystem: "com.keybase.app", category: "delegate")

@main
class AppDelegate: ExpoAppDelegate, ExpoReactNativeFactoryProvider, UNUserNotificationCenterDelegate, UIDropInteractionDelegate {
  var window: UIWindow?

  var reactNativeDelegate: ExpoReactNativeFactoryDelegate?
  var reactNativeFactory: RCTReactNativeFactory?
  var reactNativeFactoryModuleName: String { "Keybase" }

  var resignImageView: UIImageView?
  var fsPaths: [String: String] = [:]
  var shutdownTask: UIBackgroundTaskIdentifier = .invalid
  // One per drop still being processed, so an overlapping drop can't free
  // an earlier one before its completion runs.
  private var dropHelpers: [ItemProviderHelper] = []
  private var startupLogFileHandle: FileHandle?
  private let logQueue = DispatchQueue(label: "kb.startup.log", qos: .utility)

  override func application(
    _ application: UIApplication,
    didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]? = nil
  ) -> Bool {
    self.fsPaths = FsHelper().setupFs(false, setupSharedHome: true)
    FsPathsHolder.shared().fsPaths = self.fsPaths

    self.writeStartupTimingLog("didFinishLaunchingWithOptions start")

    self.didLaunchSetupBefore()

    // Tell Go the real app state right after init. Go defaults to foreground,
    // so a background launch (silent push, background fetch) would otherwise
    // look foregrounded until didLaunchSetupAfter runs — long enough to join
    // a coin flip it can't finish.
    self.notifyAppState(application)

    NotificationCenter.default.addObserver(forName: UIApplication.didReceiveMemoryWarningNotification, object: nil, queue: .main) { [weak self] notification in
      log.info("Memory warning received - deferring GC during React Native initialization")
      // see if this helps avoid this crash
      DispatchQueue.main.asyncAfter(deadline: .now() + 1.0) {
        guard let self = self, self.reactNativeFactory != nil else { return }
        Keybasego.KeybaseForceGC()
      }
    }

    self.writeStartupTimingLog("Before RN init")

    let delegate = ReactNativeDelegate()
    let factory = ExpoReactNativeFactory(delegate: delegate)
    delegate.dependencyProvider = RCTAppDependencyProvider()

    reactNativeDelegate = delegate
    reactNativeFactory = factory

    self.writeStartupTimingLog("After RN init")
    self.closeStartupLogFile()

    _ = super.application(application, didFinishLaunchingWithOptions: launchOptions)

    // Start FPS monitoring if launched with -PERF_FPS_MONITOR
    PerfFPSMonitor.startIfEnabled()

    self.didLaunchSetupAfter(application: application)

    return true
  }

  // Hardware keyboard enter/shift-enter reaches the app delegate at the end of the
  // responder chain (window -> scene -> application -> delegate).
  override func pressesBegan(_ presses: Set<UIPress>, with event: UIPressesEvent?) {
    guard let key = presses.first?.key else {
      super.pressesBegan(presses, with: event)
      return
    }

    if key.keyCode == .keyboardReturnOrEnter {
      if key.modifierFlags.contains(.shift) {
        NotificationCenter.default.post(name: NSNotification.Name("hardwareKeyPressed"),
                                      object: nil,
                                      userInfo: ["pressedKey": "shift-enter"])
      } else {
        NotificationCenter.default.post(name: NSNotification.Name("hardwareKeyPressed"),
                                      object: nil,
                                      userInfo: ["pressedKey": "enter"])
      }
      return
    }

    super.pressesBegan(presses, with: event)
  }

  /////// KB specific

  private static let logDateFormatter: DateFormatter = {
    let f = DateFormatter()
    f.dateFormat = "yyyy-MM-dd'T'HH:mm:ss"
    f.timeZone = TimeZone(secondsFromGMT: 0)
    return f
  }()

  private func writeStartupTimingLog(_ message: String, file: String = #file, line: Int = #line) {
    guard let logFilePath = self.fsPaths["logFile"], !logFilePath.isEmpty else {
      return
    }

    let now = Date()
    let timeInterval = now.timeIntervalSince1970
    let microseconds = Int(timeInterval.truncatingRemainder(dividingBy: 1) * 1_000_000)
    let dateString = AppDelegate.logDateFormatter.string(from: now)
    let timestamp = String(format: "%@.%06dZ", dateString, microseconds)
    let fileName = URL(fileURLWithPath: file).lastPathComponent
    let logMessage = String(format: "%@ \u{25B6} [DEBU keybase %@:%d] Delegate startup: %@\n", timestamp, fileName, line, message)
    guard let logData = logMessage.data(using: .utf8) else {
      return
    }

    logQueue.async { [weak self] in
      guard let self else { return }
      if self.startupLogFileHandle == nil {
        if !FileManager.default.fileExists(atPath: logFilePath) {
          FileManager.default.createFile(
            atPath: logFilePath,
            contents: nil,
            attributes: [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication]
          )
        }
        if let fileHandle = FileHandle(forWritingAtPath: logFilePath) {
          fileHandle.seekToEndOfFile()
          self.startupLogFileHandle = fileHandle
        } else {
          NSLog("Error opening startup timing log file: \(logFilePath)")
          return
        }
      }
      guard let fileHandle = self.startupLogFileHandle else { return }
      do {
        try fileHandle.write(contentsOf: logData)
        try fileHandle.synchronize()
      } catch {
        NSLog("Error writing startup timing log: \(error)")
      }
    }
  }

  private func closeStartupLogFile() {
    logQueue.sync {
      if let fileHandle = self.startupLogFileHandle {
        do {
          try fileHandle.synchronize()
          try fileHandle.close()
        } catch {
          NSLog("Error closing startup timing log: \(error)")
        }
        self.startupLogFileHandle = nil
      }
    }
  }

  func setupGo() {
    // uncomment to get more console.logs
    // RCTSetLogThreshold(RCTLogLevel.info.rawValue - 1)
    let systemVer = UIDevice.current.systemVersion
    let isIPad = UIDevice.current.userInterfaceIdiom == .pad
    let isIOS = true

#if targetEnvironment(simulator)
    let securityAccessGroupOverride = true
#else
    let securityAccessGroupOverride = false
#endif

    self.writeStartupTimingLog("Before Go init")

    // Initialize Go synchronously - happens during splash screen
    log.info("Starting KeybaseInit (synchronous)...")
    var err: NSError?
    let shareIntentDonator = ShareIntentDonatorImpl()
    Keybasego.KeybaseInit(self.fsPaths["homedir"], self.fsPaths["sharedHome"], self.fsPaths["logFile"], "prod", securityAccessGroupOverride, nil, nil, systemVer, isIPad, nil, isIOS, shareIntentDonator, &err)
    if let err {
      let initResult = "FAILED: \(err.localizedDescription) (code=\(err.code) domain=\(err.domain))"
      log.error("KeybaseInit FAILED: \(err.localizedDescription, privacy: .public)")
      self.writeStartupTimingLog("KeybaseInit \(initResult)")
      fatalError("KeybaseInit failed: \(initResult)")
    } else {
      self.writeStartupTimingLog("KeybaseInit succeeded")
    }

    self.writeStartupTimingLog("After Go init")

    // Shows the Keybase location in the Files app.
    Keybasego.KeybaseSetFileProviderHost(fileProviderHost)
    if UIApplication.shared.applicationState != .background {
      Keybasego.KeybaseFPRefreshFolderKeys()
    }
  }

  func notifyAppState(_ application: UIApplication) {
    let state = application.applicationState
    log.info("notifyAppState: notifying service with new appState: \(state.rawValue)")
    switch state {
    case .background:
      Keybasego.KeybaseSetAppStateBackground()
      KbEmitAppLifecycle("background")
    case .inactive:
      // INACTIVE disconnects gregor (#29664): chat drops until the next
      // FOREGROUND or BACKGROUNDACTIVE. Keep reporting the true state until Go is fixed.
      Keybasego.KeybaseSetAppStateInactive()
      KbEmitAppLifecycle("inactive")
    default:
      Keybasego.KeybaseSetAppStateForeground()
      KbEmitAppLifecycle("active")
    }
  }

  func didLaunchSetupBefore() {
    setupGo()
    try? AVAudioSession.sharedInstance().setCategory(.ambient)
    UNUserNotificationCenter.current().delegate = self
  }

  // BGTaskScheduler.register must run before didFinishLaunching returns, so this
  // can't wait for the scene to connect.
  func didLaunchSetupAfter(application: UIApplication) {
    notifyAppState(application)

    BGTaskScheduler.shared.register(forTaskWithIdentifier: "com.keybase.app.refresh", using: nil) { task in
      self.handleAppRefresh(task: task as! BGAppRefreshTask)
    }
    scheduleAppRefresh()
  }

  // Called by SceneDelegate once the window exists and React Native has started in it.
  func didStartReactNative(in window: UIWindow) {
    guard let rootView = window.rootViewController?.view else { return }
    addDrop(rootView)

    rootView.backgroundColor = .systemBackground

    // Snapshot resizing workaround for iPad
    let screenBounds = window.windowScene?.screen.bounds ?? window.bounds
    var dim = screenBounds.width
    if screenBounds.height > dim {
      dim = screenBounds.height
    }
    let square = CGRect(origin: screenBounds.origin, size: CGSize(width: dim, height: dim))
    self.resignImageView?.removeFromSuperview()
    self.resignImageView = UIImageView(frame: square)
    self.resignImageView?.contentMode = .center
    self.resignImageView?.alpha = 0
    self.resignImageView?.backgroundColor = rootView.backgroundColor
    self.resignImageView?.image = UIImage(named: "LaunchImage")
    if let view = self.resignImageView { window.addSubview(view) }
  }

  // Called by SceneDelegate when the scene goes away; didStartReactNative
  // rebuilds both if a new scene connects.
  func didDisconnectScene() {
    self.window = nil
    self.resignImageView?.removeFromSuperview()
    self.resignImageView = nil
  }

  func addDrop(_ rootView: UIView) {
    let dropInteraction = UIDropInteraction(delegate: self)
    dropInteraction.allowsSimultaneousDropSessions = true
    rootView.addInteraction(dropInteraction)
  }

  public func dropInteraction(_ interaction: UIDropInteraction, canHandle session: UIDropSession) -> Bool {
    return true
  }

  public func dropInteraction(_ interaction: UIDropInteraction, sessionDidUpdate session: UIDropSession) -> UIDropProposal {
    return UIDropProposal(operation: .copy)
  }

  private func showDropFailedAlert(in window: UIWindow?) {
    var top = window?.rootViewController
    while let presented = top?.presentedViewController {
      top = presented
    }
    // One alert is enough when drops fail back to back.
    guard let top, !(top is UIAlertController) else { return }
    let alert = UIAlertController(
      title: "Couldn't add these items", message: "Please try dropping them again.", preferredStyle: .alert)
    alert.addAction(UIAlertAction(title: "OK", style: .default))
    top.present(alert, animated: true)
  }

  public func dropInteraction(_ interaction: UIDropInteraction, performDrop session: UIDropSession) {
    var items: [NSItemProvider] = []
    session.items.forEach { item in items.append(item.itemProvider) }

    weak var dropHelper: ItemProviderHelper?
    let helper = ItemProviderHelper(withItems: [items]) { [weak self] in
      guard let self, let helper = dropHelper else { return }
      self.dropHelpers.removeAll { $0 === helper }
      // Whatever is on disk after a failed write isn't this drop's manifest
      // (the service may still hand out an older share), so the share is only
      // opened to a manifest this drop wrote.
      guard helper.manifestWritten else {
        log.error("drop: manifest not written; not opening the share")
        self.showDropFailedAlert(in: interaction.view?.window)
        return
      }
      let url = URL(string: "keybase://incoming-share")!
      let app = UIApplication.shared
      _ = self.application(app, open: url, options: [:]) || RCTLinkingManager.application(app, open: url, options: [:])
    }
    dropHelper = helper
    dropHelpers.append(helper)
    helper.startProcessing()
  }

  func scheduleAppRefresh() {
    let request = BGAppRefreshTaskRequest(identifier: "com.keybase.app.refresh")
    request.earliestBeginDate = Date(timeIntervalSinceNow: 15 * 60)
    do {
      try BGTaskScheduler.shared.submit(request)
    } catch {
      log.error("Could not schedule app refresh: \(error.localizedDescription, privacy: .public)")
    }
  }

  func handleAppRefresh(task: BGAppRefreshTask) {
    scheduleAppRefresh()

    // setTaskCompleted must be called exactly once, whether the sync finishes
    // or the task expires first.
    let completionQueue = DispatchQueue(label: "kb.bg.refresh.completion")
    var completed = false
    let completeOnce: (Bool) -> Void = { success in
      completionQueue.sync {
        guard !completed else { return }
        completed = true
        task.setTaskCompleted(success: success)
      }
    }

    task.expirationHandler = {
      log.warning("Background refresh task expired")
      completeOnce(false)
    }

    DispatchQueue.global(qos: .default).async {
      log.info("Background fetch started...")
      Keybasego.KeybaseBackgroundSync()
      completeOnce(true)
      log.info("Background fetch completed...")
    }
  }

  override func application(_ application: UIApplication, didRegisterForRemoteNotificationsWithDeviceToken deviceToken: Data) {
    let tokenParts = deviceToken.map { data in String(format: "%02.2hhx", data) }
    let token = tokenParts.joined()
    KbSetDeviceToken(token)
  }

  override func application(_ application: UIApplication, didReceiveRemoteNotification notification: [AnyHashable: Any], fetchCompletionHandler completionHandler: @escaping (UIBackgroundFetchResult) -> Void) {
    switch notification["type"] as? String {
    case "chat.newmessageSilent_2":
      DispatchQueue.global(qos: .default).async {
        let convID = notification["c"] as? String
        let messageID = (notification["d"] as? NSNumber)?.intValue ?? 0
        let pushID = (notification["p"] as? [String])?.first
        let body = notification["m"] as? String ?? ""
        let badgeCount = (notification["b"] as? NSNumber)?.intValue ?? 0
        let unixTime = (notification["x"] as? NSNumber)?.intValue ?? 0
        let soundName = notification["s"] as? String
        let displayPlaintext = (notification["n"] as? NSNumber)?.boolValue ?? false
        let membersType = (notification["t"] as? NSNumber)?.intValue ?? 0
        let sender = notification["u"] as? String
        let targetUID = notification["i"] as? String ?? ""
        let pusher = PushNotifier()

        var err: NSError?
        Keybasego.KeybaseHandleBackgroundNotification(
          convID, body, "", sender, membersType, displayPlaintext, messageID, pushID, badgeCount,
          unixTime, soundName, pusher, false, targetUID, &err)
        if let err { log.error("Failed to handle in engine: \(err.localizedDescription, privacy: .public)") }
        completionHandler(.newData)
        log.info("Remote notification handle finished...")
      }
    case "chat.readmessage":
      Self.clearPendingNotificationsIfAllRead(notification)
      completionHandler(.newData)
    default:
      completionHandler(.noData)
    }
  }

  // A read receipt that leaves this account with nothing unread clears the notification
  // requests still waiting to show.
  private static func clearPendingNotificationsIfAllRead(_ notification: [AnyHashable: Any]) {
    let badge = (notification["b"] as? NSNumber)?.intValue ?? Int(notification["b"] as? String ?? "") ?? -1
    guard badge == 0 else { return }
    let target = notification["i"] as? String ?? ""
    DispatchQueue.global(qos: .default).async {
      guard target.isEmpty || target == Keybasego.KeybaseCurrentUID() else { return }
      UNUserNotificationCenter.current().removeAllPendingNotificationRequests()
    }
  }

  // UIKit calls this only for a notification delivered to this app; URLs other apps open go
  // through Linking instead, so only a real tap can carry an account to switch to. The payload
  // goes over unread: JS resolves where it opens.
  public func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse, withCompletionHandler completionHandler: @escaping () -> Void) {
    KbSetPushTap(response.notification.request.content.userInfo)
    completionHandler()
  }

  public func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification, withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void) {
    completionHandler([])
  }

  override func applicationWillTerminate(_ application: UIApplication) {
    self.window?.rootViewController?.view.isHidden = true
    Keybasego.KeybaseAppWillExit(PushNotifier())
    KbEmitAppLifecycle("background")
  }

  func hideCover() {
    log.info("hideCover: cancelling outstanding animations...")
    self.resignImageView?.layer.removeAllAnimations()
    self.resignImageView?.alpha = 0
  }

  override func applicationWillResignActive(_ application: UIApplication) {
    log.info("applicationWillResignActive: cancelling outstanding animations...")
    self.resignImageView?.layer.removeAllAnimations()
    if let view = self.resignImageView { view.superview?.bringSubviewToFront(view) }
    log.info("applicationWillResignActive: rendering keyz screen...")
    UIView.animate(withDuration: 0.3, delay: 0.1, options: .beginFromCurrentState) {
      self.resignImageView?.alpha = 1
    } completion: { finished in
      log.info("applicationWillResignActive: rendered keyz screen. Finished: \(finished)")
    }
    // INACTIVE disconnects gregor (#29664): chat drops until the next
    // FOREGROUND or BACKGROUNDACTIVE. Keep reporting the true state until Go is fixed.
    Keybasego.KeybaseSetAppStateInactive()
    KbEmitAppLifecycle("inactive")
  }

  override func applicationDidEnterBackground(_ application: UIApplication) {
    application.ignoreSnapshotOnNextApplicationLaunch()
    PerfFPSMonitor.appDidEnterBackground()
    log.info("applicationDidEnterBackground: cancelling outstanding animations...")
    self.resignImageView?.layer.removeAllAnimations()
    log.info("applicationDidEnterBackground: setting keyz screen alpha to 1.")
    self.resignImageView?.alpha = 1

    log.info("applicationDidEnterBackground: notifying go.")
    let requestTime = Keybasego.KeybaseAppDidEnterBackground()
    log.info("applicationDidEnterBackground: after notifying go.")
    KbEmitAppLifecycle("background")

    if requestTime && (self.shutdownTask == UIBackgroundTaskIdentifier.invalid) {
      self.shutdownTask = UIApplication.shared.beginBackgroundTask {
        // Expiration handler runs on the main thread.
        log.info("applicationDidEnterBackground: shutdown task run.")
        Keybasego.KeybaseAppWillExit(PushNotifier())
        self.endShutdownTask()
      }

      DispatchQueue.global(qos: .default).async {
        Keybasego.KeybaseAppBeginBackgroundTask(PushNotifier())
        DispatchQueue.main.async {
          self.endShutdownTask()
        }
      }
    }
  }

  // Main thread only: serializes the expiration handler and the background
  // work both trying to end the same task.
  private func endShutdownTask() {
    let task = self.shutdownTask
    guard task != .invalid else { return }
    self.shutdownTask = .invalid
    UIApplication.shared.endBackgroundTask(task)
  }

  override func applicationDidBecomeActive(_ application: UIApplication) {
    log.info("applicationDidBecomeActive: hiding keyz screen.")
    hideCover()
    log.info("applicationDidBecomeActive: notifying service.")
    // Forwarded from sceneDidBecomeActive, where applicationState still reads
    // .inactive; notifyAppState would stop the http server.
    Keybasego.KeybaseSetAppStateForeground()
    KbEmitAppLifecycle("active")
    Keybasego.KeybaseFPRefreshFolderKeys()
    fileProviderHost.signalChanges()
    fileProviderHost.evictUnused()
  }

  override func applicationWillEnterForeground(_ application: UIApplication) {
    log.info("applicationWillEnterForeground: hiding keyz screen.")
    PerfFPSMonitor.appWillEnterForeground()
    hideCover()
    // HTTP and gregor should come up before React Native resumes painting (image
    // loads race a stopped http server). BACKGROUNDACTIVE starts those without
    // claiming the user is on-screen — FOREGROUND waits for didBecomeActive.
    // Can't use notifyAppState here: applicationState is still .background.
    Keybasego.KeybaseSetAppStateBackgroundActive()
    KbEmitAppLifecycle("inactive")
    NSLog("applicationWillEnterForeground: done")
  }

  func applicationProtectedDataDidBecomeAvailable(_ application: UIApplication) {
    NSLog("[Startup] applicationProtectedDataDidBecomeAvailable")
  }

}

class ReactNativeDelegate: ExpoReactNativeFactoryDelegate {
  // Extension point for config-plugins

  override func bundleURL() -> URL? {
#if DEBUG
    return RCTBundleURLProvider.sharedSettings().jsBundleURL(forBundleRoot: ".expo/.virtual-metro-entry")
#else
    return Bundle.main.url(forResource: "main", withExtension: "jsbundle")
#endif
  }
}

// Keeps the Keybase location in the Files app in step with the folder
// keys Go saves to the shared keychain while a user is logged in.
private let fileProviderHost = FileProviderHost()

private final class FileProviderHost: NSObject, Keybasego.KeybaseFileProviderHostProtocol {
  private let queue = DispatchQueue(label: "keybase.fileprovider.host")
  private let domain = NSFileProviderDomain(identifier: NSFileProviderDomainIdentifier("keybase"), displayName: "Keybase")
  private let shownForKey = "fileProviderUID"

  func folderKeysChanged() {
    queue.async { self.reconcile() }
  }

  // Tells Files to fetch changes made elsewhere while the app was away.
  func signalChanges() {
    queue.async {
      guard UserDefaults.standard.string(forKey: self.shownForKey) != nil,
            let manager = NSFileProviderManager(for: self.domain) else { return }
      manager.signalEnumerator(for: .workingSet) { _ in }
    }
  }

  // Makes the files Files downloaded dataless again once the extension's
  // record says they are due. Only the extension writes that record; it drops
  // a file's entry when its own evictItem call succeeds or finds no such item.
  func evictUnused() {
    queue.async {
      guard UserDefaults.standard.string(forKey: self.shownForKey) != nil,
            let manager = NSFileProviderManager(for: self.domain),
            let group = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: "group.keybase"),
            let data = try? Data(contentsOf: group.appendingPathComponent(self.changesPath)),
            let evictAt = (try? JSONDecoder().decode(EvictRecord.self, from: data))?.evictAt
      else { return }
      let now = Date()
      for (id, at) in evictAt where at <= now {
        manager.evictItem(identifier: NSFileProviderItemIdentifier(id)) { _ in }
      }
    }
  }

  private let changesPath = "Library/Application Support/fileprovider-home/changes.json"

  private struct EvictRecord: Decodable {
    let evictAt: [String: Date]?
  }

  private var exportTask: UIBackgroundTaskIdentifier = .invalid

  // Asks iOS for time to finish an export if the app leaves the foreground;
  // whatever is left is picked up on the next launch or foreground.
  func exportRunning(_ running: Bool) {
    DispatchQueue.main.async {
      if self.exportTask != .invalid {
        UIApplication.shared.endBackgroundTask(self.exportTask)
        self.exportTask = .invalid
      }
      guard running else { return }
      self.exportTask = UIApplication.shared.beginBackgroundTask(withName: "keybase.fileprovider.export") {
        UIApplication.shared.endBackgroundTask(self.exportTask)
        self.exportTask = .invalid
      }
    }
  }

  // Runs one at a time and reads the item, so the last call leaves the
  // location matching whatever Go last saved or deleted.
  private func reconcile() {
    let query: [String: Any] = [
      kSecClass as String: kSecClassGenericPassword,
      kSecAttrService as String: "keybase-fpreader",
      kSecAttrAccount as String: "bundle",
      kSecReturnData as String: true,
    ]
    var out: CFTypeRef?
    let status = SecItemCopyMatching(query as CFDictionary, &out)
    // Locked: the item can't be read, which is not a logout.
    if status == errSecInteractionNotAllowed { return }
    let uid = (out as? Data).flatMap { try? JSONDecoder().decode(SavedKeys.self, from: $0) }?.uid
    // The location, and the copies of files the system keeps for it, never
    // carry over from one account to another.
    if uid == nil || UserDefaults.standard.string(forKey: shownForKey) != uid {
      wait { done in
        NSFileProviderManager.remove(self.domain, mode: .removeAll) { _, err in
          if let err { log.info("file provider remove: \(err.localizedDescription, privacy: .public)") }
          done()
        }
      }
      // The extension's record of what Files was shown goes with the location.
      if let group = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: "group.keybase") {
        try? FileManager.default.removeItem(at: group.appendingPathComponent(changesPath))
      }
      UserDefaults.standard.removeObject(forKey: shownForKey)
    }
    guard let uid else {
      log.info("file provider location removed")
      return
    }
    wait { done in
      NSFileProviderManager.add(self.domain) { err in
        if let err { log.error("file provider add: \(err.localizedDescription, privacy: .public)") }
        // Tells Files the location's contents may have changed.
        guard let manager = NSFileProviderManager(for: self.domain) else {
          done()
          return
        }
        manager.signalEnumerator(for: .workingSet) { _ in done() }
      }
    }
    UserDefaults.standard.set(uid, forKey: shownForKey)
    log.info("file provider location added")
  }

  private struct SavedKeys: Decodable {
    let uid: String
  }

  private func wait(_ f: (@escaping () -> Void) -> Void) {
    let sem = DispatchSemaphore(value: 0)
    f { sem.signal() }
    sem.wait()
  }
}

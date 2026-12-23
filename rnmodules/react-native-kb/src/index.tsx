import {Platform} from 'react-native'
import type {EventSubscription} from 'react-native'
import KbNative from './NativeKb'

const Kb = KbNative

export const logSend = (
  status: string,
  feedback: string,
  sendLogs: boolean,
  sendMaxBytes: boolean,
  traceDir: string,
  cpuProfileDir: string
): Promise<string> => {
  return Kb.logSend(status, feedback, sendLogs, sendMaxBytes, traceDir, cpuProfileDir)
}

export const iosGetHasShownPushPrompt = (): Promise<boolean> => {
  if (Platform.OS === 'ios') {
    return Kb.iosGetHasShownPushPrompt()
  }
  return Promise.resolve(false)
}

// iOS only. The native Android method rejects, so short-circuit and hand the
// path back untouched instead.
export const processMedia = (
  path: string,
  isVideo: boolean,
  compress: boolean,
  startMs = 0,
  endMs = 0,
  removeAudio = false,
  stripLocation = false
): Promise<string> => {
  if (Platform.OS === 'ios') {
    return Kb.processMedia(path, isVideo, compress, startMs, endMs, removeAudio, stripLocation)
  }
  return Promise.resolve(path)
}

// iOS only. Shares the file, offering `text` (pass '' for none) alongside it so
// targets that only take text get the contents, without the ones that write a
// file getting both.
export const iosShareFile = (path: string, text: string): Promise<boolean> => {
  if (Platform.OS === 'ios') {
    return Kb.iosShareFile(path, text)
  }
  return Promise.reject(new Error('wrong platform'))
}

// iOS only: whether Keybase shows in the Files app.
export const iosSetFilesAppEnabled = (enabled: boolean): Promise<void> => {
  if (Platform.OS === 'ios') {
    return Kb.iosSetFilesAppEnabled(enabled)
  }
  return Promise.reject(new Error('wrong platform'))
}

export const androidShareText = (text: string, mimeType: string): Promise<boolean> => {
  if (Platform.OS === 'android') {
    return Kb.androidShareText(text, mimeType)
  }
  return Promise.resolve(false)
}

export const androidShare = (text: string, mimeType: string): Promise<boolean> => {
  if (Platform.OS === 'android') {
    return Kb.androidShare(text, mimeType)
  }
  return Promise.resolve(false)
}

export const androidSaveToDownloads = (o: {
  path: string
  filename: string
  mime: string
  deleteSource: boolean
}): Promise<string> => {
  if (Platform.OS === 'android') {
    return Kb.androidSaveToDownloads(o)
  }
  return Promise.reject(new Error('wrong platform'))
}

export const androidSaveToGallery = (o: {path: string; mime: string}): Promise<string> => {
  if (Platform.OS === 'android') {
    return Kb.androidSaveToGallery(o)
  }
  return Promise.reject(new Error('wrong platform'))
}

export const androidOpenFile = (o: {uri: string; mime: string}): Promise<void> => {
  if (Platform.OS === 'android') {
    return Kb.androidOpenFile(o)
  }
  return Promise.reject(new Error('wrong platform'))
}

export const checkPushPermissions = (): Promise<boolean> => {
  return Kb.checkPushPermissions()
}

export const requestPushPermissions = (): Promise<boolean> => {
  return Kb.requestPushPermissions()
}

export const getRegistrationToken = (): Promise<string> => {
  return Kb.getRegistrationToken()
}

export const setApplicationIconBadgeNumber = (n: number): void => {
  Kb.setApplicationIconBadgeNumber(n)
}

export const removeAllPendingNotificationRequests = (): void => {
  Kb.removeAllPendingNotificationRequests()
}

export const addNotificationRequest = (config: {body: string; id: string}): Promise<void> => {
  return Kb.addNotificationRequest(config)
}

// Hardware keyboard events
const hwKeyPressedListeners: Array<EventSubscription> = []

export const onHWKeyPressed = (callback: (event: {pressedKey: string}) => void): void => {
  const listener = Kb.onHardwareKeyPressed(pressedKey => callback({pressedKey}))
  hwKeyPressedListeners.push(listener)
}

export const removeOnHWKeyPressed = (): void => {
  hwKeyPressedListeners.forEach(listener => listener.remove())
  hwKeyPressedListeners.length = 0
}

// Paste image events (iOS)
let pasteImageListenerCount = 0

export const registerPasteImage = (callback: (uris: Array<string>) => void): (() => void) => {
  if (Platform.OS !== 'ios') return () => {}
  const listener = Kb.onPasteImage(uris => callback(uris))
  pasteImageListenerCount++
  Kb.setEnablePasteImage(true)
  return () => {
    listener.remove()
    pasteImageListenerCount--
    Kb.setEnablePasteImage(pasteImageListenerCount > 0)
  }
}

// Engine meta events (e.g. 'kb-engine-reset')
export const onMetaEvent = (callback: (payload: string) => void): EventSubscription => {
  return Kb.onMetaEvent(callback)
}

// Push events
export const onPushToken = (callback: (token: string) => void): EventSubscription => {
  return Kb.onPushToken(callback)
}

// Android share-into-app intents
export const onShareData = (
  callback: (evt: {id: number}) => void
): EventSubscription => {
  return Kb.onShareData(callback)
}

export type AppLifecycleState = 'active' | 'inactive' | 'background'

export const addAppLifecycleListener = (callback: (state: AppLifecycleState) => void): (() => void) => {
  const sub = Kb.onAppLifecycle(e => callback(e.state as AppLifecycleState))
  return () => sub.remove()
}

export const getAppLifecycleState = (): AppLifecycleState => {
  return Kb.getAppLifecycleState() as AppLifecycleState
}

// iOS only
export const startLocationWatch = (): void => {
  if (Platform.OS === 'ios') {
    Kb.startLocationWatch()
  }
}

export const stopLocationWatch = (): void => {
  if (Platform.OS === 'ios') {
    Kb.stopLocationWatch()
  }
}

export const addLocationFixListener = (
  callback: (fix: {lat: number; lon: number; accuracy: number}) => void
): (() => void) => {
  const sub = Kb.onLocationFix(callback)
  return () => sub.remove()
}

export const peekPushTap = (): {payload: string; id: number} | null => {
  return Kb.peekPushTap()
}

export const ackPushTap = (id: number): void => {
  Kb.ackPushTap(id)
}

export const addPushTapListener = (callback: () => void): (() => void) => {
  const sub = Kb.onPushTapAvailable(callback)
  return () => sub.remove()
}

export const notifyJSReady = (): void => {
  return Kb.notifyJSReady()
}
export const heldIncomingShareID = (): number => {
  return Kb.heldIncomingShareID()
}
export const peekIncomingShare = (
  id: number
): {text?: string; localPaths?: Array<string>; droppedCount: number} | null => {
  return Kb.peekIncomingShare(id)
}
export const ackIncomingShare = (id: number): void => {
  Kb.ackIncomingShare(id)
}

export const clearLocalLogs = (): Promise<void> => {
  return Kb.clearLocalLogs()
}

const KBC = Kb.getTypedConstants()
export const androidIsDeviceSecure: boolean = KBC.androidIsDeviceSecure
export const androidIsTestDevice: boolean = KBC.androidIsTestDevice
export const appVersionCode: string = KBC.appVersionCode
export const appVersionName: string = KBC.appVersionName
export const darkModeSupported: boolean = KBC.darkModeSupported
export const fsCacheDir: string = KBC.fsCacheDir
export const fsDownloadDir: string = KBC.fsDownloadDir
export const guiConfig: string = KBC.guiConfig
export const serverConfig: string = KBC.serverConfig
export const uses24HourClock: boolean = KBC.uses24HourClock
export const version: string = KBC.version

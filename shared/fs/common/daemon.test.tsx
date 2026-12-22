/** @jest-environment jsdom */
/// <reference types="jest" />
import * as Platform from '@/constants/platform'
import * as Tabs from '@/constants/tabs'
import * as T from '@/constants/types'
import {act, cleanup, render, screen} from '@testing-library/react'
import {notifyEngineActionListeners} from '@/engine/action-listener'
import {useConfigState} from '@/stores/config'
import {useDaemonState} from '@/stores/daemon'
import {useNotifState} from '@/stores/notifications'
import {useRouterState} from '@/stores/router'
import {installFakeEngine} from '@/test/fake-engine'
import {flush} from '@/test/flush'
import {installNavigation, makeRootState, uninstallNavigation} from '@/test/navigation'
import {kbfsNotification} from '@/util/platform-specific/kbfs-notifications'
import {resetAllStores} from '@/util/zustand'
import {FsDaemonProvider} from './daemon'
import {SystemFileManagerIntegrationProvider, useSystemFileManagerIntegration} from './sfmi'
import {FsStatusProvider, useFsUploadStatus} from './status'
import {useFilesTabUploadIcon} from './use-files-tab-upload-icon'

const userIn = 'keybase.1.SimpleFS.simpleFSUserIn'
const userOut = 'keybase.1.SimpleFS.simpleFSUserOut'

const UploadStatus = () => {
  const {totalSyncingBytes} = useFsUploadStatus()
  const icon = useFilesTabUploadIcon()
  return <>{totalSyncingBytes} bytes, {icon ?? 'idle'}</>
}

const subscribe = 'keybase.1.SimpleFS.simpleFSSubscribeNonPath'
const syncStatus = 'keybase.1.SimpleFS.simpleFSSyncStatus'
const startupNotification: T.RPCGen.FSNotification = {
  errorType: T.RPCGen.FSErrorType.accessDenied,
  filename: '',
  folderType: T.RPCGen.FolderType.unknown,
  localTime: 0,
  notificationType: T.RPCGen.FSNotificationType.initialized,
  status: '',
  statusCode: T.RPCGen.FSStatusCode.finish,
  writerUid: '',
}
const statusScreen = (
  <FsStatusProvider>
    <UploadStatus />
  </FsStatusProvider>
)

const setupStatus = () => {
  const fake = installFakeEngine({onEngineIncoming: notifyEngineActionListeners})
  useConfigState.setState({loggedIn: true})
  useDaemonState.setState({handshakeState: 'done'})
  fake.answer('keybase.1.config.waitForClient', () => true)
  fake.answer('keybase.1.SimpleFS.simpleFSSettings', () => ({spaceAvailableNotificationThreshold: 0}))
  fake.answer('keybase.1.SimpleFS.simpleFSGetUploadStatus', () => [])
  fake.answer('keybase.1.SimpleFS.simpleFSGetFilesTabBadge', () => T.RPCGen.FilesTabBadge.none)
  fake.answer('keybase.1.SimpleFS.simpleFSUnsubscribe', () => null)
  fake.answer(subscribe, () => null)
  fake.answer(syncStatus, () => ({totalSyncingBytes: 0}))
  const initialized = async (statusCode = T.RPCGen.FSStatusCode.finish) => {
    const notification = {...startupNotification, statusCode}
    await act(async () => {
      await fake.push('keybase.1.NotifyFS.FSActivity', {notification})
    })
    await flush(10)
  }
  return {fake, initialized}
}

afterEach(() => {
  cleanup()
  jest.restoreAllMocks()
  uninstallNavigation()
  resetAllStores()
  // a reset keeps the nav state, as the navigator outlives an account; each test starts the app afresh
  useRouterState.setState({navState: undefined})
})

const FinderStatus = () => {
  const {driverStatus} = useSystemFileManagerIntegration()
  return <>{driverStatus.type === T.FS.DriverStatusType.Enabled ? 'mounted' : 'not mounted'}</>
}

test('Finder checks the new mount even when KBFS restarts without a visible disconnect', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  const {fake, initialized} = setupStatus()
  fake.answer('keybase.1.kbfsMount.GetCurrentMountDir', () => '/Volumes/Keybase (test)')
  fake.answer('keybase.1.kbfsMount.GetPreferredMountDirs', () => [])
  const check = jest.fn().mockResolvedValueOnce(T.RPCGen.FSKitStatus.mounted).mockResolvedValue(T.RPCGen.FSKitStatus.disabled)
  fake.answer('keybase.1.install.fsKit', check)
  render(
    <FsDaemonProvider>
      <SystemFileManagerIntegrationProvider>
        <FinderStatus />
      </SystemFileManagerIntegrationProvider>
    </FsDaemonProvider>
  )
  await flush(12)
  screen.getByText('mounted')
  await initialized()
  screen.getByText('not mounted')
  expect(check).toHaveBeenCalledTimes(2)
})

test('successful KBFS startup does not display a desktop notification', () => {
  const notify = jest.fn()
  kbfsNotification(startupNotification, notify)
  expect(notify).not.toHaveBeenCalled()
})

test('a copy started after a fast KBFS restart reaches the upload indicator', async () => {
  const {fake, initialized} = setupStatus()
  const subscriptions: Array<T.RPCGen.RpcIn<typeof subscribe>> = []
  fake.answer(subscribe, (params: T.RPCGen.RpcIn<typeof subscribe>) => {
    subscriptions.push(params)
    return null
  })
  render(statusScreen)
  await flush(10)
  screen.getByText('0 bytes, idle')
  const before = subscriptions.slice()
  const {filesTabBadge, journalStatus, settings, uploadStatus} = T.RPCGen.SubscriptionTopic
  const topics = new Set([filesTabBadge, journalStatus, settings, uploadStatus])
  expect(new Set(before.map(s => s.topic))).toEqual(topics)

  await initialized(T.RPCGen.FSStatusCode.error)
  expect(subscriptions).toEqual(before)

  await initialized()
  const after = subscriptions.slice(before.length)
  expect(new Set(after.map(s => s.topic))).toEqual(topics)
  expect(new Set(subscriptions.map(s => s.subscriptionID)).size).toBe(before.length * 2)
  screen.getByText('0 bytes, idle')

  fake.answer('keybase.1.SimpleFS.simpleFSGetFilesTabBadge', () => T.RPCGen.FilesTabBadge.uploading)
  fake.answer(syncStatus, () => ({totalSyncingBytes: 4096}))
  for (const {clientID, subscriptionID, topic} of after) {
    if (topic !== journalStatus && topic !== filesTabBadge) continue
    await fake.push(
      'keybase.1.NotifyFS.FSSubscriptionNotify',
      {clientID, subscriptionIDs: [subscriptionID], topic},
      {oneway: true}
    )
  }
  await flush(8)
  screen.getByText(`4096 bytes, ${T.FS.UploadIcon.Uploading}`)
  expect(useNotifState.getState().widgetBadge).toBe('uploading')
})

test('a late journal reply from the old process cannot hide an upload after restart', async () => {
  const {fake, initialized} = setupStatus()
  const held = fake.hold(syncStatus)
  render(statusScreen)
  await flush(10)
  expect(held).toHaveLength(1)
  fake.answer(syncStatus, () => ({totalSyncingBytes: 42}))
  await initialized()
  held[0]?.reply({totalSyncingBytes: 0})
  await flush()
  screen.getByText('42 bytes, idle')
  expect(useNotifState.getState().widgetBadge).toBe('uploading')
})

test('a copy started while KBFS is accepting the new subscriptions is picked up', async () => {
  const {fake, initialized} = setupStatus()
  render(statusScreen)
  await flush(10)
  const held = fake.hold(subscribe)
  await initialized()
  expect(held).toHaveLength(4)
  fake.answer('keybase.1.SimpleFS.simpleFSGetFilesTabBadge', () => T.RPCGen.FilesTabBadge.uploading)
  fake.answer(syncStatus, () => ({totalSyncingBytes: 512}))
  for (const sub of held) sub.reply(null)
  await flush(8)
  screen.getByText(`512 bytes, ${T.FS.UploadIcon.Uploading}`)
})

// The router store starts with no nav state, so the first state the provider sees has an
// undefined predecessor. That must read as "was on no screen", not as whatever the live
// navigator shows right now - which is already the new state.
test('landing on a files screen from the initial undefined nav state counts as entering files', async () => {
  const fake = installFakeEngine()
  fake.answer(userIn, () => null)
  fake.answer(userOut, () => null)
  render(<FsDaemonProvider>{null}</FsDaemonProvider>)

  installNavigation({rootState: makeRootState({tab: Tabs.fsTab})})
  await flush()

  expect(fake.calls.map(c => c.method)).toEqual([userIn])
})

test('leaving the files screens tells the service the user is out', async () => {
  const fake = installFakeEngine()
  fake.answer(userIn, () => null)
  fake.answer(userOut, () => null)
  render(<FsDaemonProvider>{null}</FsDaemonProvider>)
  const nav = installNavigation({rootState: makeRootState({tab: Tabs.fsTab})})
  await flush()

  nav.setRootState(makeRootState({tab: Tabs.chatTab}))
  await flush()

  expect(fake.calls.map(c => c.method)).toEqual([userIn, userOut])
})

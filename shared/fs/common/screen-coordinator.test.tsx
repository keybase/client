/** @jest-environment jsdom */
/// <reference types="jest" />
import * as Kb from '@/common-adapters'
import * as T from '@/constants/types'
import {act, cleanup, render, screen} from '@testing-library/react'
import {notifyEngineActionListeners} from '@/engine/action-listener'
import * as Tabs from '@/constants/tabs'
import {useConfigState} from '@/stores/config'
import {useCurrentUserState} from '@/stores/current-user'
import {useDaemonState} from '@/stores/daemon'
import {navigationWrapper} from '@/test/navigation'
import {fakeError, installFakeEngine, type FakeEngine} from '@/test/fake-engine'
import {flush} from '@/test/flush'
import {resetAllStores} from '@/util/zustand'
import {FsDaemonProvider} from './daemon'
import {FsDataProvider, useFsFolderChildItems, useFsScreenCoordinator} from './hooks'

const subscribePath = 'keybase.1.SimpleFS.simpleFSSubscribePath'
const folder = T.FS.stringToPath('/keybase/private/testuser/work')

let fake: FakeEngine
// what the folder holds now, as the service lists it
let entries: Array<T.RPCGen.Dirent> = []

const dirent = (name: string): T.RPCGen.Dirent => ({
  direntType: T.RPCGen.DirentType.file,
  lastWriterUnverified: {uid: '', username: 'testuser'},
  name,
  prefetchProgress: {bytesFetched: 0, bytesTotal: 0, endEstimate: 0, start: 0},
  prefetchStatus: T.RPCGen.PrefetchStatus.notStarted,
  size: 585,
  symlinkTarget: '',
  time: 0,
  writable: true,
})

// The folder's screen, as the Files tab draws it: its coordinator, and the names it lists
const FolderScreen = () => {
  useFsScreenCoordinator(folder)
  const {childPaths} = useFsFolderChildItems(folder)
  return (
    <>
      {childPaths.map(p => (
        <Kb.Text key={T.FS.pathToString(p)} type="Body">
          {T.FS.getPathName(p)}
        </Kb.Text>
      ))}
    </>
  )
}

beforeEach(() => {
  entries = []
  fake = installFakeEngine({onEngineIncoming: notifyEngineActionListeners})
  useConfigState.setState({loggedIn: true})
  useDaemonState.setState({handshakeState: 'done'})
  useCurrentUserState.getState().dispatch.setBootstrap({
    deviceID: 'device-id',
    deviceName: 'testuser-mac',
    uid: 'uid',
    username: 'testuser',
  })
  fake.answer('keybase.1.config.waitForClient', () => true)
  fake.answer('keybase.1.SimpleFS.simpleFSSubscribeNonPath', () => null)
  fake.answer('keybase.1.SimpleFS.simpleFSUnsubscribe', () => null)
  fake.answer('keybase.1.SimpleFS.simpleFSUserIn', () => null)
  fake.answer('keybase.1.SimpleFS.simpleFSListFavorites', () => ({favoriteFolders: [], ignoredFolders: [], newFolders: []}))
  fake.answer('keybase.1.SimpleFS.simpleFSStat', () => ({...dirent('work'), direntType: T.RPCGen.DirentType.dir}))
  fake.answer('keybase.1.SimpleFS.simpleFSListRecursiveToDepth', () => null)
  fake.answer('keybase.1.SimpleFS.simpleFSWait', () => null)
  fake.answer('keybase.1.SimpleFS.simpleFSReadList', () => ({entries, progress: 0}))
})

afterEach(() => {
  cleanup()
  resetAllStores()
})

test('a KBFS restart renews the open folder subscription even during the unsubscribe grace period', async () => {
  fake.answer(subscribePath, () => null)
  render(
    <FsDaemonProvider>
      <FsDataProvider>
        <FolderScreen />
      </FsDataProvider>
    </FsDaemonProvider>,
    {wrapper: navigationWrapper({route: 'fsRoot', tab: Tabs.fsTab}).wrapper}
  )
  await flush(10)
  const subscriptions = () => fake.calls.filter(c => c.method === subscribePath)
  const before = subscriptions()
  expect(before.length).toBeGreaterThan(0)
  entries = [dirent('added-during-restart.pdf')]
  await act(async () => {
    await fake.push('keybase.1.NotifyFS.FSActivity', {
      notification: {
        notificationType: T.RPCGen.FSNotificationType.initialized,
        statusCode: T.RPCGen.FSStatusCode.finish,
      },
    })
  })
  await flush(10)
  expect(subscriptions()).toHaveLength(before.length * 2)
  screen.getByText('added-during-restart.pdf')
})

// A change made before the service holds the folder's subscription sends no notification, so the
// screen reads the folder again once it does: here the listing was empty when the screen opened,
// and a file came in while the subscription was still on its way.
test('a file added before the folder subscription is live is listed once it is', async () => {
  const held = fake.hold(subscribePath)
  render(
    <FsDaemonProvider>
      <FsDataProvider>
        <FolderScreen />
      </FsDataProvider>
    </FsDaemonProvider>,
    {wrapper: navigationWrapper({route: 'fsRoot', tab: Tabs.fsTab}).wrapper}
  )
  await flush()
  expect(held.length).toBeGreaterThan(0)
  expect(screen.queryByText('e2e-c.pdf')).toBeNull()

  entries = [dirent('e2e-c.pdf')]
  for (const c of held) c.reply(null)
  await flush(8)

  screen.getByText('e2e-c.pdf')
})

// The subscription can answer while the screen's first read of the folder is still on its way: the
// read it asks for then runs after that one, rather than being dropped as a duplicate.
test('a subscription that answers during the first read still gets the folder read again', async () => {
  const heldSubscribes = fake.hold(subscribePath)
  const heldReads = fake.hold('keybase.1.SimpleFS.simpleFSReadList')
  render(
    <FsDaemonProvider>
      <FsDataProvider>
        <FolderScreen />
      </FsDataProvider>
    </FsDaemonProvider>,
    {wrapper: navigationWrapper({route: 'fsRoot', tab: Tabs.fsTab}).wrapper}
  )
  await flush()
  expect(heldReads).toHaveLength(1)

  // the file comes in, then the subscription answers, while the first read (empty) is held
  entries = [dirent('e2e-c.pdf')]
  for (const c of heldSubscribes) c.reply(null)
  await flush()
  expect(heldReads).toHaveLength(1)
  heldReads[0]?.reply({entries: [], progress: 0})
  await flush()
  expect(heldReads).toHaveLength(2)
  heldReads[1]?.reply({entries, progress: 0})
  await flush()

  screen.getByText('e2e-c.pdf')
})

// A read that fails still leaves the read asked for during it to run.
test('a read asked for during a failed read still runs', async () => {
  const heldSubscribes = fake.hold(subscribePath)
  const heldReads = fake.hold('keybase.1.SimpleFS.simpleFSReadList')
  render(
    <FsDaemonProvider>
      <FsDataProvider>
        <FolderScreen />
      </FsDataProvider>
    </FsDaemonProvider>,
    {wrapper: navigationWrapper({route: 'fsRoot', tab: Tabs.fsTab}).wrapper}
  )
  await flush()
  expect(heldReads).toHaveLength(1)

  entries = [dirent('e2e-c.pdf')]
  for (const c of heldSubscribes) c.reply(null)
  await flush()
  heldReads[0]?.reply(fakeError(100, 'listing failed'))
  await flush()
  expect(heldReads).toHaveLength(2)
  heldReads[1]?.reply({entries, progress: 0})
  await flush()

  screen.getByText('e2e-c.pdf')
})

const answerBootstrap = () =>
  fake.answer('keybase.1.config.getBootstrapStatus', () => ({
    loggedIn: true,
    sessionSeq: 0,
    uid: 'uid',
    username: 'testuser',
  }))

const renderFolder = () =>
  render(
    <FsDaemonProvider>
      <FsDataProvider>
        <FolderScreen />
      </FsDataProvider>
    </FsDaemonProvider>,
    {wrapper: navigationWrapper({route: 'fsRoot', tab: Tabs.fsTab}).wrapper}
  )

// Whether the service restarted or only the link dropped, a change made while the app was away sent
// it no notification. The new connection subscribes again under new ids and reads the folder once
// the service holds them; the old ids are let go without touching the new ones.
test('a reconnect subscribes the folder again and lists a file added while away', async () => {
  const subscribed: Array<string> = []
  const unsubscribed: Array<string> = []
  fake.answer(subscribePath, (p: {subscriptionID: string}) => {
    subscribed.push(p.subscriptionID)
    return null
  })
  fake.answer('keybase.1.SimpleFS.simpleFSUnsubscribe', (p: {subscriptionID: string}) => {
    unsubscribed.push(p.subscriptionID)
    return null
  })
  answerBootstrap()
  fake.answer('keybase.1.notifyCtl.setNotifications', () => null)
  useDaemonState.getState().dispatch.initBootstrapSteps([])
  act(() => useDaemonState.getState().dispatch.startHandshake())
  await flush()
  renderFolder()
  await flush(8)
  const firstIDs = [...subscribed]
  expect(firstIDs.length).toBeGreaterThan(0)
  expect(screen.queryByText('e2e-c.pdf')).toBeNull()

  act(() => fake.drop())
  await flush()
  entries = [dirent('e2e-c.pdf')]
  act(() => fake.restart())
  await flush()
  act(() => useDaemonState.getState().dispatch.startHandshake())
  await flush(8)
  // past the delay before an unused subscription is let go
  await act(async () => new Promise(resolve => setTimeout(resolve, 1100)))
  await flush()

  screen.getByText('e2e-c.pdf')
  const newIDs = subscribed.filter(id => !firstIDs.includes(id))
  expect(newIDs.length).toBe(firstIDs.length)
  expect(unsubscribed.some(id => newIDs.includes(id))).toBe(false)
})

// Favorites changed while the app was away sent no notification either
test('a reconnect reads the favorites again once their new subscription lands', async () => {
  const favoritesReads = () => fake.calls.filter(c => c.method === 'keybase.1.SimpleFS.simpleFSListFavorites').length
  fake.answer(subscribePath, () => null)
  answerBootstrap()
  fake.answer('keybase.1.notifyCtl.setNotifications', () => null)
  useDaemonState.getState().dispatch.initBootstrapSteps([])
  act(() => useDaemonState.getState().dispatch.startHandshake())
  await flush()
  renderFolder()
  await flush(8)
  const before = favoritesReads()

  act(() => fake.drop())
  await flush()
  act(() => fake.restart())
  await flush()
  const held = fake.hold('keybase.1.SimpleFS.simpleFSSubscribeNonPath')
  act(() => useDaemonState.getState().dispatch.startHandshake())
  await flush(8)
  expect(held.length).toBeGreaterThan(0)
  expect(favoritesReads()).toBe(before)

  for (const c of held) c.reply(null)
  await flush(8)

  expect(favoritesReads()).toBe(before + 1)
})

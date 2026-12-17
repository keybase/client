/** @jest-environment jsdom */
/// <reference types="jest" />
import {act, cleanup, fireEvent, render, screen} from '@testing-library/react'
import * as Platform from '@/constants/platform'
import * as T from '@/constants/types'
import * as Daemon from '@/fs/common/daemon'
import {SystemFileManagerIntegrationProvider} from '@/fs/common/sfmi'
import {useShellState} from '@/stores/shell'
import {fakeError, installFakeEngine, type FakeAnswer} from '@/test/fake-engine'
import {flush, tick} from '@/test/flush'
import KB2 from '@/util/electron'
import {resetAllStores} from '@/util/zustand'
import Banner from './container'

const mountDir = '/Volumes/Keybase (test)'
const {FSKitAction: Action, FSKitStatus: Status} = T.RPCGen
type FSKitRequest = {action: T.RPCGen.FSKitAction}
const showBanner = async (fsKit?: (request: FSKitRequest) => FakeAnswer, sfmiBannerDismissed = false) => {
  jest.spyOn(Daemon, 'useKbfsDaemonStatus').mockReturnValue({
    onlineStatus: T.FS.KbfsDaemonOnlineStatus.Online,
    rpcStatus: T.FS.KbfsDaemonRpcStatus.Connected,
  })
  const fake = installFakeEngine()
  if (fsKit) fake.answer('keybase.1.install.fsKit', fsKit)
  fake.answer('keybase.1.SimpleFS.simpleFSSettings', () => ({sfmiBannerDismissed}))
  fake.answer('keybase.1.SimpleFS.simpleFSSetSfmiBannerDismissed', () => null)
  fake.answer('keybase.1.kbfsMount.GetCurrentMountDir', () => mountDir)
  fake.answer('keybase.1.kbfsMount.GetPreferredMountDirs', () => [mountDir])
  fake.answer('keybase.1.install.fuseStatus', () => ({kextStarted: false}))
  render(
    <SystemFileManagerIntegrationProvider>
      <Banner />
    </SystemFileManagerIntegrationProvider>
  )
  await flush(10)
  return fake
}

afterEach(() => {
  cleanup()
  resetAllStores()
  jest.restoreAllMocks()
})

test.each([26, 27, 28])('macOS %i selects the right integration', version => {
  jest.replaceProperty(KB2.constants, 'darwinMajorVersion', version)
  jest.isolateModules(() => {
    const platform = jest.requireActual<typeof Platform>('@/constants/platform')
    expect(platform.isFSKitMac).toBe(version >= 27)
  })
})

test('macOS 26 still shows the FUSE consent checkbox', async () => {
  expect(Platform.isFSKitMac).toBe(false)
  await showBanner()
  expect(screen.getByText(/closed-source kernel extension/)).toBeTruthy()
  expect(screen.queryByText(/KeybaseFS/)).toBeNull()
})

test('macOS 27 keeps the install prompt hidden while the initial mount check is pending', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  const check = Promise.withResolvers<T.RPCGen.FSKitStatus>()
  const checkFSKit = jest.fn().mockReturnValue(check.promise)
  await showBanner(checkFSKit)
  expect(screen.getByText('Checking Finder integration…')).toBeTruthy()
  expect(screen.queryByText('Install KeybaseFS')).toBeNull()
  act(() => useShellState.getState().dispatch.changedFocus(false))
  act(() => useShellState.getState().dispatch.changedFocus(true))
  await flush()
  expect(checkFSKit).toHaveBeenCalledTimes(1)
  expect(checkFSKit).toHaveBeenCalledWith(expect.objectContaining({action: Action.initialStatus}))
  await act(async () => {
    check.resolve(Status.mounted)
    await check.promise
  })
  await flush()
  expect(screen.queryByText('Checking Finder integration…')).toBeNull()
  expect(screen.getByText(/Keybase is enabled in your Finder/)).toBeTruthy()
})

test('a dismissed banner stays hidden during the initial mount check', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  const check = Promise.withResolvers<T.RPCGen.FSKitStatus>()
  await showBanner(async () => check.promise, true)
  expect(screen.queryByText('Checking Finder integration…')).toBeNull()
  await act(async () => {
    check.resolve(Status.unregistered)
    await check.promise
  })
  expect(screen.queryByText('Install KeybaseFS')).toBeNull()
})

test('macOS 27 offers registration and reconnects when the user returns after approval', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  let status: T.RPCGen.FSKitStatus = Status.unregistered
  const actions: T.RPCGen.FSKitAction[] = []
  const fake = await showBanner(async ({action}) => {
    await tick()
    actions.push(action)
    if (action === Action.install) status = Status.disabled
    if (action === Action.resume && status === Status.enabled) status = Status.mounted
    return status
  })
  expect(screen.queryByText(/kernel extension/)).toBeNull()
  expect(screen.getByText(/Login Items & Extensions/)).toBeTruthy()
  fireEvent.click(screen.getByText('Install KeybaseFS'))
  await flush(12)
  expect(actions).toEqual([Action.initialStatus, Action.install])
  expect(screen.getByText('Open System Settings')).toBeTruthy()
  act(() => useShellState.getState().dispatch.changedFocus(false))
  status = Status.enabled
  act(() => useShellState.getState().dispatch.changedFocus(true))
  await flush(20)
  expect(actions).toEqual([Action.initialStatus, Action.install, Action.resume, Action.status])
  expect(screen.getByText(/Keybase is enabled in your Finder/)).toBeTruthy()
  const installCalls = fake.calls.filter(c => c.method.startsWith('keybase.1.install.'))
  expect(installCalls.every(c => c.method === 'keybase.1.install.fsKit')).toBe(true)
})

test('backing out of Settings leaves a working button and does not prompt again on focus', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  const checkFSKit = jest.fn<Promise<T.RPCGen.FSKitStatus>, [FSKitRequest]>().mockResolvedValue(Status.disabled)
  await showBanner(checkFSKit)
  fireEvent.click(screen.getByText('Open System Settings'))
  await flush(10)
  for (let i = 0; i < 2; ++i) {
    act(() => useShellState.getState().dispatch.changedFocus(false))
    act(() => useShellState.getState().dispatch.changedFocus(true))
    await flush(10)
  }
  expect(screen.getByText('Open System Settings')).toBeTruthy()
  expect(checkFSKit.mock.calls.map(([request]) => request.action)).toEqual([
    Action.initialStatus,
    Action.install,
    Action.resume,
    Action.status,
    Action.status,
  ])
})

test('an enabled extension with a failed mount offers a retry instead of reporting success', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  const checkFSKit = jest.fn().mockResolvedValue(Status.enabled)
  await showBanner(checkFSKit)
  checkFSKit.mockReturnValueOnce(fakeError(1, 'Did not mount'))
  fireEvent.click(screen.getByText('Connect to Finder'))
  await flush(10)
  expect(screen.queryByText(/Keybase is enabled in your Finder/)).toBeNull()
  checkFSKit.mockResolvedValue(Status.mounted)
  fireEvent.click(screen.getByText('Try again'))
  await flush(16)
  expect(screen.getByText(/Keybase is enabled in your Finder/)).toBeTruthy()
})

test('a focus check cannot interrupt or overwrite a pending Finder connection', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  const focusCheck = Promise.withResolvers<T.RPCGen.FSKitStatus>()
  const install = Promise.withResolvers<T.RPCGen.FSKitStatus>()
  const check = jest
    .fn<Promise<T.RPCGen.FSKitStatus>, [FSKitRequest]>()
    .mockResolvedValueOnce(Status.enabled)
    .mockReturnValueOnce(focusCheck.promise)
    .mockReturnValueOnce(install.promise)
    .mockResolvedValue(Status.mounted)
  await showBanner(check)
  const refocus = async () => {
    act(() => useShellState.getState().dispatch.changedFocus(false))
    act(() => useShellState.getState().dispatch.changedFocus(true))
    await flush()
  }
  await refocus()
  fireEvent.click(screen.getByText('Connect to Finder'))
  await flush()
  await refocus()
  expect(check.mock.calls.map(([request]) => request.action)).toEqual([Action.initialStatus, Action.status, Action.install])
  install.resolve(Status.mounted)
  await flush(12)
  focusCheck.resolve(Status.disabled)
  await flush(10)
  screen.getByText(/Keybase is enabled in your Finder/)
})

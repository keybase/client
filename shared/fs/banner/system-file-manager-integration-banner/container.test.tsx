/** @jest-environment jsdom */
/// <reference types="jest" />
import {act, cleanup, fireEvent, render, screen} from '@testing-library/react'
import * as Platform from '@/constants/platform'
import * as T from '@/constants/types'
import * as Daemon from '@/fs/common/daemon'
import {SystemFileManagerIntegrationProvider} from '@/fs/common/sfmi'
import {useShellState} from '@/stores/shell'
import {installFakeEngine} from '@/test/fake-engine'
import {flush, tick} from '@/test/flush'
import KB2, {type FSKitRequest} from '@/util/electron'
import {resetAllStores} from '@/util/zustand'
import Banner from './container'

const mountDir = '/Volumes/Keybase (test)'
const showBanner = async (sfmiBannerDismissed = false) => {
  jest.spyOn(Daemon, 'useKbfsDaemonStatus').mockReturnValue({
    onlineStatus: T.FS.KbfsDaemonOnlineStatus.Online,
    rpcStatus: T.FS.KbfsDaemonRpcStatus.Connected,
  })
  const fake = installFakeEngine()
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
  delete KB2.functions.darwinFSKit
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
  const check = Promise.withResolvers<T.FS.FSKitStatus>()
  const darwinFSKit = jest.fn().mockReturnValue(check.promise)
  KB2.functions.darwinFSKit = darwinFSKit
  await showBanner()
  expect(screen.getByText('Checking Finder integration…')).toBeTruthy()
  expect(screen.queryByText('Install KeybaseFS')).toBeNull()
  act(() => useShellState.getState().dispatch.changedFocus(false))
  act(() => useShellState.getState().dispatch.changedFocus(true))
  await flush()
  expect(darwinFSKit).toHaveBeenCalledTimes(1)
  expect(darwinFSKit).toHaveBeenCalledWith({action: 'initialStatus', mountDir})
  await act(async () => {
    check.resolve('mounted')
    await check.promise
  })
  await flush()
  expect(screen.queryByText('Checking Finder integration…')).toBeNull()
  expect(screen.getByText(/Keybase is enabled in your Finder/)).toBeTruthy()
})

test('a dismissed banner stays hidden during the initial mount check', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  const check = Promise.withResolvers<T.FS.FSKitStatus>()
  KB2.functions.darwinFSKit = jest.fn().mockReturnValue(check.promise)
  await showBanner(true)
  expect(screen.queryByText('Checking Finder integration…')).toBeNull()
  await act(async () => {
    check.resolve('unregistered')
    await check.promise
  })
  expect(screen.queryByText('Install KeybaseFS')).toBeNull()
})

test('macOS 27 offers registration and reconnects when the user returns after approval', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  let status: T.FS.FSKitStatus = 'unregistered'
  const actions: string[] = []
  KB2.functions.darwinFSKit = async ({action}) => {
    await tick()
    actions.push(action)
    if (action === 'install') status = 'disabled'
    if (action === 'resume' && status === 'enabled') status = 'mounted'
    return status
  }
  const fake = await showBanner()
  expect(screen.queryByText(/kernel extension/)).toBeNull()
  expect(screen.getByText(/Login Items & Extensions/)).toBeTruthy()
  fireEvent.click(screen.getByText('Install KeybaseFS'))
  await flush(12)
  expect(actions).toEqual(['initialStatus', 'install'])
  expect(screen.getByText('Open System Settings')).toBeTruthy()
  act(() => useShellState.getState().dispatch.changedFocus(false))
  status = 'enabled'
  act(() => useShellState.getState().dispatch.changedFocus(true))
  await flush(20)
  expect(actions).toEqual(['initialStatus', 'install', 'resume', 'status'])
  expect(screen.getByText(/Keybase is enabled in your Finder/)).toBeTruthy()
  expect(fake.calls.filter(c => c.method.startsWith('keybase.1.install.'))).toEqual([])
})

test('backing out of Settings leaves a working button and does not prompt again on focus', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  const darwinFSKit = jest.fn<Promise<T.FS.FSKitStatus>, [FSKitRequest]>().mockResolvedValue('disabled')
  KB2.functions.darwinFSKit = darwinFSKit
  await showBanner()
  fireEvent.click(screen.getByText('Open System Settings'))
  await flush(10)
  for (let i = 0; i < 2; ++i) {
    act(() => useShellState.getState().dispatch.changedFocus(false))
    act(() => useShellState.getState().dispatch.changedFocus(true))
    await flush(10)
  }
  expect(screen.getByText('Open System Settings')).toBeTruthy()
  expect(darwinFSKit.mock.calls.map(([request]) => request.action)).toEqual([
    'initialStatus',
    'install',
    'resume',
    'status',
    'status',
  ])
})

test('an enabled extension with a failed mount offers a retry instead of reporting success', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  const darwinFSKit = jest.fn().mockResolvedValue('enabled')
  KB2.functions.darwinFSKit = darwinFSKit
  await showBanner()
  darwinFSKit.mockRejectedValueOnce(new Error('Did not mount'))
  fireEvent.click(screen.getByText('Connect to Finder'))
  await flush(10)
  expect(screen.queryByText(/Keybase is enabled in your Finder/)).toBeNull()
  darwinFSKit.mockResolvedValue('mounted')
  fireEvent.click(screen.getByText('Try again'))
  await flush(16)
  expect(screen.getByText(/Keybase is enabled in your Finder/)).toBeTruthy()
})

test('a focus check cannot interrupt or overwrite a pending Finder connection', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  const focusCheck = Promise.withResolvers<T.FS.FSKitStatus>()
  const install = Promise.withResolvers<T.FS.FSKitStatus>()
  const check = jest
    .fn<Promise<T.FS.FSKitStatus>, [FSKitRequest]>()
    .mockResolvedValueOnce('enabled')
    .mockReturnValueOnce(focusCheck.promise)
    .mockReturnValueOnce(install.promise)
    .mockResolvedValue('mounted')
  KB2.functions.darwinFSKit = check
  await showBanner()
  const refocus = async () => {
    act(() => useShellState.getState().dispatch.changedFocus(false))
    act(() => useShellState.getState().dispatch.changedFocus(true))
    await flush()
  }
  await refocus()
  fireEvent.click(screen.getByText('Connect to Finder'))
  await flush()
  await refocus()
  expect(check.mock.calls.map(([request]) => request.action)).toEqual(['initialStatus', 'status', 'install'])
  install.resolve('mounted')
  await flush(12)
  focusCheck.resolve('disabled')
  await flush(10)
  screen.getByText(/Keybase is enabled in your Finder/)
})

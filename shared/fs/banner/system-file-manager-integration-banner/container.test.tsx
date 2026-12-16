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
import KB2 from '@/util/electron'
import {resetAllStores} from '@/util/zustand'
import Banner from './container'

const mountDir = '/Volumes/Keybase (test)'
const showBanner = async () => {
  jest.spyOn(Daemon, 'useKbfsDaemonStatus').mockReturnValue({
    onlineStatus: T.FS.KbfsDaemonOnlineStatus.Online,
    rpcStatus: T.FS.KbfsDaemonRpcStatus.Connected,
  })
  const fake = installFakeEngine()
  fake.answer('keybase.1.SimpleFS.simpleFSSettings', () => ({sfmiBannerDismissed: false}))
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

test('macOS 27 offers registration and reconnects when the user returns after approval', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  let status: T.FS.FSKitStatus = 'unregistered'
  const actions: string[] = []
  KB2.functions.darwinFSKit = async ({action}) => {
    await tick()
    if (action !== 'status') actions.push(action)
    if (action === 'install') status = 'disabled'
    if (action === 'resume' && status === 'enabled') status = 'mounted'
    return status
  }
  const fake = await showBanner()
  expect(screen.queryByText(/kernel extension/)).toBeNull()
  expect(screen.getByText(/Login Items & Extensions/)).toBeTruthy()
  fireEvent.click(screen.getByText('Install KeybaseFS'))
  await flush(12)
  expect(actions).toEqual(['install'])
  expect(screen.getByText('Open System Settings')).toBeTruthy()
  act(() => useShellState.getState().dispatch.changedFocus(false))
  status = 'enabled'
  act(() => useShellState.getState().dispatch.changedFocus(true))
  await flush(20)
  expect(actions).toEqual(['install', 'resume'])
  expect(screen.getByText(/Keybase is enabled in your Finder/)).toBeTruthy()
  expect(fake.calls.filter(c => c.method.startsWith('keybase.1.install.'))).toEqual([])
})

test('backing out of Settings leaves a working button and does not prompt again on focus', async () => {
  jest.replaceProperty(Platform, 'isFSKitMac', true)
  const darwinFSKit = jest.fn().mockResolvedValue('disabled')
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
  expect(darwinFSKit.mock.calls.map(([request]) => request.action).filter(a => a !== 'status')).toEqual([
    'install',
    'resume',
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

/** @jest-environment jsdom */
/// <reference types="jest" />
// The iOS "Show Keybase in the Files app" switch: read from the phone's GUI config, saved and applied
// by native.
import {act, cleanup, renderHook, waitFor} from '@testing-library/react'
import {Platform} from 'react-native'
import {installFakeEngine, uninstallFakeEngine} from '@/test/fake-engine'
import {fakeNativeKb, type FakeNativeKbModule} from '@/test/fake-native-kb'
import {resetAllStores} from '@/util/zustand'
import {useFilesAppSetting} from './hooks'

jest.mock('react-native-kb', () => jest.requireActual<FakeNativeKbModule>('@/test/fake-native-kb').realKb())

const guiGetValue = 'keybase.1.config.guiGetValue'

beforeEach(() => {
  jest.replaceProperty(Platform, 'OS', 'ios')
})

afterEach(() => {
  cleanup()
  uninstallFakeEngine()
  jest.restoreAllMocks()
  resetAllStores()
})

const render = async (stored: {isNull: boolean; b?: boolean}) => {
  const fake = installFakeEngine()
  fake.answer(guiGetValue, () => stored)
  const saved = new Array<boolean>()
  let fail = false
  fakeNativeKb.give({
    iosSetFilesAppEnabled: async (enabled: boolean) => {
      if (fail) throw new Error('native failed')
      saved.push(enabled)
      return Promise.resolve()
    },
  })
  const {result} = renderHook(() => useFilesAppSetting())
  await waitFor(() => expect(result.current.enabled).not.toBeUndefined())
  expect(fake.calls.filter(c => c.method === guiGetValue)[0]?.params).toMatchObject({path: 'ui.iosFilesApp'})
  return {
    failNext: () => {
      fail = true
    },
    result,
    saved,
  }
}

test('it is on when the user never chose', async () => {
  const {result} = await render({isNull: true})
  expect(result.current.enabled).toBe(true)
})

test('it is off once the user turned it off', async () => {
  const {result} = await render({b: false, isNull: false})
  expect(result.current.enabled).toBe(false)
})

test('toggling hands native the new value', async () => {
  const {result, saved} = await render({isNull: true})
  act(() => result.current.toggle())
  await waitFor(() => expect(result.current.saving).toBe(false))
  expect(saved).toEqual([false])
  expect(result.current.enabled).toBe(false)
})

test('a failed save puts the switch back', async () => {
  const {failNext, result, saved} = await render({isNull: true})
  failNext()
  act(() => result.current.toggle())
  await waitFor(() => expect(result.current.saving).toBe(false))
  expect(saved).toEqual([])
  expect(result.current.enabled).toBe(true)
})

/// <reference types="jest" />
// The contacts store is a no-op on desktop, so load it as mobile.
import type * as ContactsStore from '../settings-contacts'
import type * as Config from '../config'
import type * as CurrentUser from '../current-user'
import type * as FakeEngineModule from '@/test/fake-engine'
import type * as Flush from '@/test/flush'
import type * as Logger from '@/logger'
import type {FakeNativeKbModule} from '@/test/fake-native-kb'

const mockRequestPermissions = jest.fn()
jest.mock('expo-contacts', () => ({
  Contact: {getAllDetails: async () => Promise.resolve([])},
  ContactField: {EMAILS: 'emails', FULL_NAME: 'fullName', PHONES: 'phones'},
  Contacts: {
    getPermissions: async () => Promise.resolve({status: 'granted'}),
    requestPermissions: async (...args: Array<unknown>) => mockRequestPermissions(...args) as Promise<unknown>,
  },
  PermissionStatus: {GRANTED: 'granted'},
}))
jest.mock('expo-localization', () => ({getLocales: () => [{regionCode: 'US'}]}))
jest.mock('react-native-kb', () => jest.requireActual<FakeNativeKbModule>('@/test/fake-native-kb').realKb())

const g = globalThis as {isMobile?: boolean}
g.isMobile = true
const store = require('../settings-contacts') as typeof ContactsStore
const config = require('../config') as typeof Config
const currentUser = require('../current-user') as typeof CurrentUser
const {fakeError, installFakeEngine} = require('@/test/fake-engine') as typeof FakeEngineModule
const {default: logger} = require('@/logger') as typeof Logger
const {tick} = require('@/test/flush') as typeof Flush

afterAll(() => {
  g.isMobile = false
})

const getRpc = 'keybase.1.config.guiGetValue'
const setRpc = 'keybase.1.config.guiSetValue'
const saveRpc = 'keybase.1.contacts.saveContactList'

const setUser = (username: string) =>
  currentUser.useCurrentUserState
    .getState()
    .dispatch.setBootstrap({deviceID: 'd1', deviceName: 'testuser-mac', uid: username, username})

const settle = async () => {
  for (let i = 0; i < 10; i++) await tick()
}

// Loads the setting while import is on, with the service answering the read as given
const loadWhileOn = async (answerRead: () => unknown) => {
  const fake = installFakeEngine()
  fake.answer(getRpc, answerRead)
  fake.answer(saveRpc, () => ({newlyResolved: [], resolved: []}))
  store.useSettingsContactsState.setState({importEnabled: true})
  store.useSettingsContactsState.getState().dispatch.loadContactImportEnabled()
  await settle()
  return fake.calls
}

const readCall = {method: getRpc, params: expect.objectContaining({path: 'ui.importContacts.testuser'})}

beforeEach(() => {
  store.useSettingsContactsState.getState().dispatch.resetState()
  config.useConfigState.setState({loggedIn: true})
  setUser('testuser')
})

test('a failed read keeps the setting and the uploaded contacts', async () => {
  const logged = jest.spyOn(logger, 'error').mockImplementation(() => {})

  const calls = await loadWhileOn(() => fakeError(1, 'config unavailable'))

  expect(store.useSettingsContactsState.getState().importEnabled).toBe(true)
  expect(calls).toEqual([readCall])
  expect(logged).toHaveBeenCalledWith(expect.stringContaining('config unavailable'))
  logged.mockRestore()
})

test('a setting that was never stored is off, and clears the uploaded contacts', async () => {
  const calls = await loadWhileOn(() => fakeError(1, 'no such key: importContacts'))

  expect(store.useSettingsContactsState.getState().importEnabled).toBe(false)
  expect(calls).toEqual([readCall, {method: saveRpc, params: expect.objectContaining({contacts: []})}])
})

test('with no account known, nothing is read, uploaded or cleared', async () => {
  setUser('')

  const calls = await loadWhileOn(() => ({b: true, isNull: false}))

  expect(store.useSettingsContactsState.getState().importEnabled).toBe(true)
  expect(calls).toEqual([])
})

test.each([
  ['on', () => ({b: true, isNull: false})],
  ['never stored', () => fakeError(1, 'no such key: importContacts')],
])('a setting read for one account is applied only to it: %s', async (_, answer) => {
  const fake = installFakeEngine()
  const held = fake.hold(getRpc)
  fake.answer(saveRpc, () => ({newlyResolved: [], resolved: []}))
  store.useSettingsContactsState.getState().dispatch.loadContactImportEnabled()
  await settle()
  expect(held).toHaveLength(1)

  setUser('testuser-mac')
  held[0]?.reply(answer())
  await settle()

  expect(store.useSettingsContactsState.getState().importEnabled).toBeUndefined()
  expect(fake.calls).toEqual([readCall])
})

test.each([
  ['the same account is still current', 'testuser', ['ui.importContacts.testuser']],
  ['another account became current', 'testuser-mac', []],
])('contacts permission granted turns import on only for the account that asked: %s', async (_, current, written) => {
  const fake = installFakeEngine()
  fake.answer(setRpc, () => undefined)
  fake.answer(getRpc, () => ({b: true, isNull: false}))
  fake.answer(saveRpc, () => ({newlyResolved: [], resolved: []}))
  let answer: (r: {status: string}) => void = () => {}
  mockRequestPermissions.mockImplementation(async () => new Promise(resolve => (answer = resolve)))
  store.useSettingsContactsState.getState().dispatch.requestPermissions(true, true)
  await settle()

  setUser(current)
  answer({status: 'granted'})
  await settle()

  const writes = fake.calls.filter(c => c.method === setRpc)
  expect(writes.map(c => (c.params as {path: string}).path)).toEqual(written)
  expect(store.useSettingsContactsState.getState().permissionStatus).toBe('granted')
})

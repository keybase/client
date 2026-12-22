/** @jest-environment jsdom */
/// <reference types="jest" />
import * as T from '@/constants/types'
import {resetAllStores} from '@/util/zustand'
import {fakeError, installFakeEngine, uninstallFakeEngine, type FakeEngine} from '@/test/fake-engine'
import {settle, tick} from '@/test/flush'
import {useConfigState} from '@/stores/config'
import {useCurrentUserState} from '@/stores/current-user'
import {useDaemonState} from '@/stores/daemon'
import {updateInboxTyping, useInboxTypingState} from '@/chat/inbox/typing-state'
import {useSettingsEmailState} from '@/stores/settings-email'
import {useSettingsPhoneState} from '@/stores/settings-phone'
import {useNotifState} from '@/stores/notifications'
import * as Tabs from '@/constants/tabs'
import {
  _onEngineIncoming,
  initSharedSubscriptions,
  loadAccountsStep,
  onEngineConnected,
  onEngineDisconnected,
  onNetworkOnlineChanged,
} from './shared'

// isPhone is a plain property set per test: shared.tsx reads it when it runs
jest.mock('@/constants/platform', () => ({...jest.requireActual<object>('@/constants/platform'), isPhone: false}))
const setPhone = (phone: boolean) => {
  jest.requireMock<{isPhone: boolean}>('@/constants/platform').isPhone = phone
}

describe('loadAccountsStep', () => {
  const originalDispatch = useConfigState.getState().dispatch
  let resolveRefresh: (() => void) | undefined

  const withDeferredRefreshAccounts = () => {
    useConfigState.setState({
      dispatch: {
        ...originalDispatch,
        refreshAccounts: async () =>
          new Promise<void>(resolve => {
            resolveRefresh = resolve
          }),
      },
    })
  }

  afterEach(() => {
    resolveRefresh?.()
    resolveRefresh = undefined
    jest.restoreAllMocks()
    useConfigState.setState({dispatch: originalDispatch})
    resetAllStores()
  })

  test('does not wait for accounts while switching', async () => {
    withDeferredRefreshAccounts()
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser')
    useDaemonState.setState(s => {
      s.bootstrapStatus = {loggedIn: false} as any
    })

    await expect(loadAccountsStep()).resolves.toBeUndefined()
  })

  test('does not wait for accounts when already logged in', async () => {
    withDeferredRefreshAccounts()
    useDaemonState.setState(s => {
      s.bootstrapStatus = {loggedIn: true} as any
    })

    await expect(loadAccountsStep()).resolves.toBeUndefined()
  })

  test('logged-out handshake still waits for the local account list', async () => {
    const spy = jest.spyOn(T.RPCGen, 'loginGetConfiguredAccountsRpcPromise').mockResolvedValue([
      {
        fullname: '',
        hasStoredSecret: true,
        isCurrent: true,
        uid: '00',
        username: 'testuser',
      },
    ])

    await loadAccountsStep()

    expect(spy).toHaveBeenCalled()
    expect(useConfigState.getState().configuredAccounts.map(a => a.username)).toEqual(['testuser'])
  })
})

describe('onNetworkOnlineChanged', () => {
  const originalDaemonDispatch = useDaemonState.getState().dispatch
  afterEach(() => {
    jest.restoreAllMocks()
    useDaemonState.setState({dispatch: originalDaemonDispatch})
    resetAllStores()
  })

  const spyOnReRead = () => {
    // userSwitching survives resetAllStores on purpose, and an earlier test in this file sets it
    useConfigState.getState().dispatch.setUserSwitching(false)
    const reRead = jest.fn()
    useDaemonState.setState({
      dispatch: {...originalDaemonDispatch, refreshSessionFromDaemon: reRead},
      handshakeState: 'done',
    })
    return reRead
  }

  test('re-reads the session when the network comes back', () => {
    const reRead = spyOnReRead()
    onNetworkOnlineChanged(true, false)
    expect(reRead).toHaveBeenCalledTimes(1)
  })

  test('does not re-read on the first reading of the network at startup', () => {
    const reRead = spyOnReRead()
    onNetworkOnlineChanged(true, undefined)
    expect(reRead).not.toHaveBeenCalled()
  })

  test('does not re-read when going offline', () => {
    const reRead = spyOnReRead()
    onNetworkOnlineChanged(false, true)
    expect(reRead).not.toHaveBeenCalled()
  })

  test('does not re-read during an account switch', () => {
    const reRead = spyOnReRead()
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser')
    onNetworkOnlineChanged(true, false)
    expect(reRead).not.toHaveBeenCalled()
  })

  test('does not re-read before the handshake is done', () => {
    const reRead = spyOnReRead()
    useDaemonState.setState({handshakeState: 'loading'})
    onNetworkOnlineChanged(true, false)
    expect(reRead).not.toHaveBeenCalled()
  })
})

describe('the session comes from the service', () => {
  const status = (over: Partial<T.RPCGen.BootstrapStatus> = {}) =>
    ({
      deviceID: 'd1',
      deviceName: 'testuser-mac',
      fullname: '',
      httpSrvInfo: null,
      loggedIn: true,
      registered: true,
      uid: 'u1',
      userReacjis: {skinTone: 0, topReacjis: null},
      username: 'testuser',
      ...over,
    }) as T.RPCGen.BootstrapStatus
  const userA = status()
  const userB = status({deviceID: 'd2', uid: 'u2', username: 'testuser2'})
  const loggedOut = status({deviceID: '', deviceName: '', loggedIn: false, uid: '', username: ''})

  let fake: FakeEngine
  // The session the service has, which a read returns
  let current = loggedOut
  const hint = async (loggedIn: boolean) =>
    loggedIn
      ? fake.push('keybase.1.NotifySession.loggedIn', {signedUp: false, username: 'testuser'}, {oneway: true})
      : fake.push('keybase.1.NotifySession.loggedOut', {}, {oneway: true})
  // The service changes to this session and says so; the app then reads it
  const changeTo = async (bs: T.RPCGen.BootstrapStatus) => {
    current = bs
    await hint(bs.loggedIn)
    await settle(2)
  }
  // reads of the session, the handshake's own included
  const sessionReads = () => fake.calls.filter(c => c.method === 'keybase.1.config.getBootstrapStatus').length

  // what resetAllStores clears, standing in for the previous account's state
  const markAccountState = () => useConfigState.setState({justDeletedSelf: 'testuser'})
  const accountStateCleared = () => useConfigState.getState().justDeletedSelf === ''
  const loginChanges = () => {
    const changes: Array<boolean> = []
    const unsub = useConfigState.subscribe((st, prev) => {
      if (st.loggedIn !== prev.loggedIn) {
        changes.push(st.loggedIn)
      }
    })
    return {changes, unsub}
  }

  // A new connection's handshake
  beforeEach(async () => {
    current = loggedOut
    fake = installFakeEngine({onEngineIncoming: _onEngineIncoming})
    // the app reads the gregor UI prefs once it knows the signed-in account
    fake.answer('keybase.1.gregor.getUIPrefs', () => ({prefs: {allowAnimatedEmojis: false, blockButtonsAdders: {}, chosenChannelsTeamnames: [], explodingModes: {}, pinnedConvs: [], teamAccessRequests: {}}, uid: current.uid}))
    fake.answer('keybase.1.config.getBootstrapStatus', () => current)
    fake.answer('keybase.1.login.getConfiguredAccounts', () => [])
    fake.answer('keybase.1.notifyCtl.setNotifications', () => null)
    useConfigState.getState().dispatch.setUserSwitching(false)
    initSharedSubscriptions()
    useDaemonState.getState().dispatch.initBootstrapSteps([])
    useDaemonState.getState().dispatch.startHandshake()
    // the subscription, then the read
    await settle(2)
    expect(useDaemonState.getState().handshakeState).toBe('done')
  })
  afterEach(() => {
    uninstallFakeEngine()
    useConfigState.getState().dispatch.setUserSwitching(false)
    resetAllStores()
  })

  test('a read that brings no HTTP server keeps the one an earlier read got', async () => {
    current = {...userA, httpSrvInfo: {address: '127.0.0.1:1234', token: 'tok'}}
    await useDaemonState.getState().dispatch.readSessionFromDaemon('test')
    await settle()
    expect(useConfigState.getState().httpSrv).toEqual({address: '127.0.0.1:1234', token: 'tok'})

    await changeTo(userB)
    expect(useCurrentUserState.getState().username).toBe('testuser2')
    expect(useConfigState.getState().httpSrv).toEqual({address: '127.0.0.1:1234', token: 'tok'})
  })

  // iOS restarts the HTTP server with a new token on every foreground and only announces it
  const rotateHTTPSrv = async () => {
    current = {...userA, httpSrvInfo: {address: '127.0.0.1:1234', token: 'old'}}
    await useDaemonState.getState().dispatch.readSessionFromDaemon('test')
    await settle()
    await fake.push(
      'keybase.1.NotifyService.HTTPSrvInfoUpdate',
      {info: {address: '127.0.0.1:5678', token: 'new'}},
      {oneway: true}
    )
    await settle()
  }

  test('a logged-out read that sampled the token before it rotated does not put it back', async () => {
    await rotateHTTPSrv()
    const old = {address: '127.0.0.1:1234', token: 'old'}
    await changeTo({...loggedOut, httpSrvInfo: old})
    expect(useConfigState.getState().loggedIn).toBe(false)
    await changeTo({...userA, httpSrvInfo: old})

    expect(useConfigState.getState().loggedIn).toBe(true)
    expect(useConfigState.getState().httpSrv).toEqual({address: '127.0.0.1:5678', token: 'new'})
  })

  test('a read that brings a new HTTP server sets it', async () => {
    await rotateHTTPSrv()
    await changeTo({...userA, httpSrvInfo: {address: '127.0.0.1:9', token: 'restarted'}})

    expect(useConfigState.getState().httpSrv).toEqual({address: '127.0.0.1:9', token: 'restarted'})
  })

  test('the status applied again when a switch ends keeps the rotated token', async () => {
    await rotateHTTPSrv()
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser')
    useConfigState.getState().dispatch.setUserSwitching(false)
    await settle()

    expect(useConfigState.getState().httpSrv).toEqual({address: '127.0.0.1:5678', token: 'new'})
  })

  test('a read that sampled the token before it rotated does not put it back', async () => {
    await rotateHTTPSrv()
    // the service changed the session; the read answering it carries the token it saw before
    current = {...userB, httpSrvInfo: {address: '127.0.0.1:1234', token: 'old'}}
    await useDaemonState.getState().dispatch.readSessionFromDaemon('test')
    await settle()

    expect(useCurrentUserState.getState().username).toBe('testuser2')
    expect(useConfigState.getState().httpSrv).toEqual({address: '127.0.0.1:5678', token: 'new'})
  })

  test('once the app knows the signed-in account it reads that account\'s gregor prefs', async () => {
    expect(useConfigState.getState().gregorUIPrefs.allowAnimatedEmojis).toBe(true)
    await changeTo(userA)
    await settle()
    expect(fake.calls.filter(c => c.method === 'keybase.1.gregor.getUIPrefs')).toHaveLength(1)
    expect(useConfigState.getState().gregorUIPrefs.allowAnimatedEmojis).toBe(false)
  })

  test('gregor prefs the service read for another account are dropped', async () => {
    fake.answer('keybase.1.gregor.getUIPrefs', () => ({prefs: {allowAnimatedEmojis: false}, uid: userB.uid}))
    await changeTo(userA)
    await settle()
    expect(fake.calls.filter(c => c.method === 'keybase.1.gregor.getUIPrefs')).toHaveLength(1)
    expect(useConfigState.getState().gregorUIPrefs.allowAnimatedEmojis).toBe(true)
  })

  test('a push that lands while the login read is in flight is not overwritten by its answer', async () => {
    const reads = fake.hold('keybase.1.gregor.getUIPrefs')
    await changeTo(userA)
    await fake.push(
      'keybase.1.gregorUI.pushUIPrefs',
      {prefs: {allowAnimatedEmojis: false}, uid: userA.uid},
      {oneway: true}
    )
    await settle()
    expect(useConfigState.getState().gregorUIPrefs.allowAnimatedEmojis).toBe(false)

    reads.forEach(c => c.reply({prefs: {allowAnimatedEmojis: true}, uid: userA.uid}))
    await settle()
    expect(reads).toHaveLength(1)
    expect(useConfigState.getState().gregorUIPrefs.allowAnimatedEmojis).toBe(false)
  })

  test('a loggedIn hint reads the session, which applies', async () => {
    await changeTo(userA)

    expect(useConfigState.getState().loggedIn).toBe(true)
    expect(useCurrentUserState.getState().username).toBe('testuser')
    expect(sessionReads()).toBe(2)
  })

  test('a loggedOut hint logs out once the read says so', async () => {
    await changeTo(userA)
    const reads = fake.hold('keybase.1.config.getBootstrapStatus')
    await hint(false)
    await settle()
    expect(useConfigState.getState().loggedIn).toBe(true)

    reads[0]!.reply(loggedOut)
    await settle()
    expect(useConfigState.getState().loggedIn).toBe(false)
  })

  test('loggedOut and loggedIn delivered reversed still end with the latest read', async () => {
    const reads = fake.hold('keybase.1.config.getBootstrapStatus')
    // the service logged out and then in; its two notifications reached us the other way round
    await hint(true)
    await hint(false)
    await settle()
    expect(reads).toHaveLength(2)
    reads[1]!.reply(userA)
    await settle()
    reads[0]!.reply(loggedOut)
    await settle()

    expect(useConfigState.getState().loggedIn).toBe(true)
    expect(useCurrentUserState.getState().username).toBe('testuser')
  })

  test('an http server update applies at once without reading the service', async () => {
    await fake.push(
      'keybase.1.NotifyService.HTTPSrvInfoUpdate',
      {info: {address: '127.0.0.1:2', token: 'token'}},
      {oneway: true}
    )
    await settle()

    expect(useConfigState.getState().httpSrv).toEqual({address: '127.0.0.1:2', token: 'token'})
    expect(sessionReads()).toBe(1)
  })

  // The read a logout asked for can already return the next login.
  test('another user while logged in logs out first, clearing the old account', async () => {
    await changeTo(userA)
    markAccountState()
    const {changes, unsub} = loginChanges()

    await changeTo(userB)
    unsub()

    expect(changes).toEqual([false, true])
    expect(accountStateCleared()).toBe(true)
    expect(useCurrentUserState.getState().uid).toBe('u2')
    expect(useCurrentUserState.getState().username).toBe('testuser2')
    expect(useDaemonState.getState().bootstrapStatus?.uid).toBe('u2')
  })

  test('the same user again is not a switch', async () => {
    await changeTo(userA)
    markAccountState()
    const {changes, unsub} = loginChanges()

    await changeTo({...userA, fullname: 'changed'})
    unsub()

    expect(changes).toEqual([])
    expect(accountStateCleared()).toBe(false)
  })

  test('logged in with no current user yet is not a switch', async () => {
    useConfigState.getState().dispatch.setLoggedIn(true)
    markAccountState()
    const {changes, unsub} = loginChanges()

    await changeTo(userA)
    unsub()

    expect(changes).toEqual([])
    expect(accountStateCleared()).toBe(false)
    expect(useCurrentUserState.getState().uid).toBe('u1')
  })

  test('starting a switch logs the old account out of our stores', async () => {
    await changeTo(userA)
    markAccountState()
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser2')

    expect(useConfigState.getState().loggedIn).toBe(false)
    expect(accountStateCleared()).toBe(true)
  })

  // The switch's own logout, then its login: the navigator for the new account ends the switch
  // (endUserSwitchLandedOn), not its session.
  test('a switch applies its target and leaves the switch for its navigator to end', async () => {
    await changeTo(userA)
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser2')
    const {changes, unsub} = loginChanges()

    await changeTo(loggedOut)
    await changeTo(userB)
    unsub()

    expect(changes).toEqual([true])
    expect(useCurrentUserState.getState().username).toBe('testuser2')
    expect(useConfigState.getState().userSwitching).toBe(true)
  })

  // A read of the old account in flight when the switch began replies after the reset
  test("mid-switch, the old account's session is ignored, and the target's still applies", async () => {
    await changeTo(userA)
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser2')

    await changeTo(userA)
    expect(useConfigState.getState().loggedIn).toBe(false)
    expect(useCurrentUserState.getState().uid).toBe('')

    await changeTo(userB)
    expect(useCurrentUserState.getState().username).toBe('testuser2')
  })

  test('a switch whose login fails after the logout ends logged out, no longer switching', async () => {
    await changeTo(userA)
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser2')
    await changeTo(loggedOut)
    const logins = fake.hold('keybase.1.login.login')
    useConfigState.getState().dispatch.login('testuser2', '')
    await settle()

    logins[0]!.reply(fakeError(T.RPCGen.StatusCode.scgeneric, 'bad password'))
    await settle(2)

    expect(useConfigState.getState().userSwitching).toBe(false)
    expect(useConfigState.getState().loggedIn).toBe(false)
    expect(useCurrentUserState.getState().uid).toBe('')
  })

  // The service logged A out, but its notification for that has not reached us when the login
  // fails: ending the switch must not put A back.
  test('a switch whose login fails before its logout reaches us ends logged out, never back on the old account', async () => {
    await changeTo(userA)
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser2')
    const logins = fake.hold('keybase.1.login.login')
    useConfigState.getState().dispatch.login('testuser2', '')
    await settle()
    current = loggedOut
    const {changes, unsub} = loginChanges()

    logins[0]!.reply(fakeError(T.RPCGen.StatusCode.scgeneric, 'bad password'))
    await settle(2)
    await changeTo(loggedOut)
    unsub()

    expect(changes).toEqual([])
    expect(useConfigState.getState().userSwitching).toBe(false)
    expect(useConfigState.getState().loggedIn).toBe(false)
    expect(useCurrentUserState.getState().uid).toBe('')
  })

  // The switch-start reset logged A out of our stores, and the service sends nothing: nothing
  // changed there.
  test('a switch whose login fails before the service logs out ends back on the old account', async () => {
    await changeTo(userA)
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser2')
    expect(useConfigState.getState().loggedIn).toBe(false)
    const logins = fake.hold('keybase.1.login.login')
    useConfigState.getState().dispatch.login('testuser2', '')
    await settle()

    logins[0]!.reply(fakeError(T.RPCGen.StatusCode.scgeneric, 'network'))
    await settle(2)

    expect(useConfigState.getState().userSwitching).toBe(false)
    expect(useConfigState.getState().loggedIn).toBe(true)
    expect(useCurrentUserState.getState().username).toBe('testuser')
  })

  test('a switch whose login is cancelled after the logout ends logged out, with no error', async () => {
    await changeTo(userA)
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser2')
    await changeTo(loggedOut)
    const logins = fake.hold('keybase.1.login.login')
    useConfigState.getState().dispatch.login('testuser2', '')
    await settle()

    logins[0]!.reply(fakeError(T.RPCGen.StatusCode.scgeneric, 'Canceling RPC'))
    await settle(2)

    expect(useConfigState.getState().userSwitching).toBe(false)
    expect(useConfigState.getState().loggedIn).toBe(false)
    expect(useConfigState.getState().loginError).toBeUndefined()
  })
})

// The service sends typers only when they change, so a "stopped typing" sent while disconnected is
// never heard: who was typing is unknown until the next update.
describe('onEngineDisconnected', () => {
  afterEach(() => {
    jest.restoreAllMocks()
    resetAllStores()
  })

  test('forgets who is typing', () => {
    updateInboxTyping([
      {
        convID: new Uint8Array([1, 2, 3, 4]),
        typers: [{deviceID: 'd', uid: 'u', username: 'testuser-mac'}],
      },
    ])
    expect(useInboxTypingState.getState().typing.size).toBe(1)
    onEngineDisconnected()
    expect(useInboxTypingState.getState().typing.size).toBe(0)
  })
})

describe('email notifications', () => {
  const notify = (type: string, params: unknown) => _onEngineIncoming({payload: {params}, type} as never)
  const row = (email: string, isVerified: boolean) =>
    ({email, isPrimary: false, isVerified, lastVerifyEmailDate: 0, visibility: 0}) as T.RPCGen.Email
  const isVerified = (email: string) => useSettingsEmailState.getState().emails.get(email)?.isVerified

  beforeEach(() => {
    useCurrentUserState
      .getState()
      .dispatch.setBootstrap({deviceID: 'd1', deviceName: 'testuser-mac', uid: 'u1', username: 'testuser'})
    useSettingsEmailState.getState().dispatch.notifyEmailAddressEmailsChanged([row('a@keybase.io', false)])
  })
  afterEach(() => {
    resetAllStores()
  })

  test('a list for the current account replaces the emails', () => {
    notify('keybase.1.NotifyEmailAddress.emailsChanged', {
      category: 'email.verified',
      email: 'a@keybase.io',
      list: [row('a@keybase.io', true)],
      uid: 'u1',
    })
    expect(isVerified('a@keybase.io')).toBe(true)
  })

  test('verification flips the row at once, and the later fetched list still wins', () => {
    notify('keybase.1.NotifyEmailAddress.emailAddressVerified', {emailAddress: 'a@keybase.io', uid: 'u1'})
    expect(isVerified('a@keybase.io')).toBe(true)
    notify('keybase.1.NotifyEmailAddress.emailsChanged', {
      category: 'email.verified',
      email: 'a@keybase.io',
      list: [row('a@keybase.io', false)],
      uid: 'u1',
    })
    expect(isVerified('a@keybase.io')).toBe(false)
  })

  test('a verification for another account is dropped', () => {
    notify('keybase.1.NotifyEmailAddress.emailAddressVerified', {emailAddress: 'a@keybase.io', uid: 'u2'})
    expect(isVerified('a@keybase.io')).toBe(false)
  })

  test('a list for another account is dropped', () => {
    notify('keybase.1.NotifyEmailAddress.emailsChanged', {
      category: 'email.verified',
      email: 'b@keybase.io',
      list: [row('b@keybase.io', true)],
      uid: 'u2',
    })
    expect([...useSettingsEmailState.getState().emails.keys()]).toEqual(['a@keybase.io'])
  })
})

describe('phone number notifications', () => {
  const notifyList = (phoneNumber: string, uid: string) =>
    _onEngineIncoming({
      payload: {
        params: {
          category: 'phone.added',
          list: [{ctime: 0, phoneNumber, superseded: false, verified: true, visibility: 0}],
          phoneNumber,
          uid,
        },
      },
      type: 'keybase.1.NotifyPhoneNumber.phoneNumbersChanged',
    } as never)
  const numbers = () => [...(useSettingsPhoneState.getState().phones?.keys() ?? [])]

  afterEach(() => {
    resetAllStores()
  })

  test('only a list for the current account is applied', () => {
    useCurrentUserState
      .getState()
      .dispatch.setBootstrap({deviceID: 'd1', deviceName: 'testuser-mac', uid: 'u1', username: 'testuser'})
    notifyList('+15555550100', 'u1')
    expect(numbers()).toEqual(['+15555550100'])
    notifyList('+15555550101', 'u2')
    expect(numbers()).toEqual(['+15555550100'])
  })
})

describe('a new connection', () => {
  const userA = {
    deviceID: 'd1',
    deviceName: 'testuser-mac',
    fullname: '',
    httpSrvInfo: null,
    loggedIn: true,
    registered: true,
    uid: 'u1',
    userReacjis: {skinTone: 0, topReacjis: null},
    username: 'testuser',
  } as T.RPCGen.BootstrapStatus
  const loggedOut = {...userA, deviceID: '', deviceName: '', loggedIn: false, uid: '', username: ''}
  const badges = {
    bigTeamBadgeCount: 0,
    homeTodoItems: 0,
    inboxVers: 1,
    newTeamAccessRequestCount: 0,
    smallTeamBadgeCount: 3,
    unverifiedEmails: 0,
    unverifiedPhones: 0,
  }

  let fake: FakeEngine
  // The service's session, and whether the current connection subscribed to its notifications
  let session: T.RPCGen.BootstrapStatus
  let subscribed = false
  let connections = 0
  const followerRequests = () =>
    fake.calls.filter(c => c.method === 'keybase.1.config.requestFollowingAndUnverifiedFollowers').length
  const inboxRefreshes = () => fake.calls.filter(c => c.method === 'chat.1.local.requestInboxLayout').length

  // The service as each connection meets it: it sends a notification only to a subscribed
  // connection, and resends the badge state when the identify UI registers
  beforeEach(() => {
    fake = installFakeEngine({onEngineIncoming: _onEngineIncoming})
    // the app reads the gregor UI prefs once it knows the signed-in account
    fake.answer('keybase.1.gregor.getUIPrefs', () => ({prefs: {allowAnimatedEmojis: false, blockButtonsAdders: {}, chosenChannelsTeamnames: [], explodingModes: {}, pinnedConvs: [], teamAccessRequests: {}}, uid: session.uid}))
    session = loggedOut
    subscribed = false
    connections = 0
    fake.answer('keybase.1.config.getBootstrapStatus', () => session)
    fake.answer('keybase.1.login.getConfiguredAccounts', () => [])
    fake.answer('keybase.1.notifyCtl.setNotifications', () => {
      subscribed = true
      return null
    })
    fake.answer('keybase.1.delegateUiCtl.registerIdentify3UI', () => {
      if (subscribed) {
        void fake.push('keybase.1.NotifyBadges.badgeState', {badgeState: badges}, {oneway: true})
      }
      return null
    })
    for (const m of [
      'keybase.1.delegateUiCtl.registerChatUI',
      'keybase.1.delegateUiCtl.registerLogUI',
      'keybase.1.delegateUiCtl.registerHomeUI',
      'keybase.1.delegateUiCtl.registerSecretUI',
      'keybase.1.delegateUiCtl.registerRekeyUI',
      'keybase.1.delegateUiCtl.registerGregorUIPrefs',
      'keybase.1.config.helloIAm',
      'keybase.1.config.requestFollowingAndUnverifiedFollowers',
      'keybase.1.config.updateLastLoggedInAndServerConfig',
      'chat.1.local.requestInboxLayout',
    ]) {
      fake.answer(m, () => null)
    }
    fake.answer('keybase.1.config.guiGetValue', () => fakeError(1, 'no value'))
    useConfigState.setState({chatBuiltinCommands: {} as any, chatDeletableByDeleteHistory: new Set()})
    initSharedSubscriptions()
  })
  afterEach(() => {
    setPhone(false)
    uninstallFakeEngine()
    resetAllStores()
  })

  // Until the handshake is done and the last UI is registered
  const connected = async () => {
    for (let i = 0; i < 100; i++) {
      const rekeyRegistrations = fake.calls.filter(c => c.method === 'keybase.1.delegateUiCtl.registerRekeyUI')
      if (useDaemonState.getState().handshakeState === 'done' && rekeyRegistrations.length === connections) {
        return
      }
      await settle()
    }
    throw new Error('the handshake never finished registering the UIs')
  }
  const connect = async () => {
    connections++
    onEngineConnected()
    await connected()
  }

  // Subscribing is held until the test lets it land
  const holdSubscribe = () => {
    const held = fake.hold('keybase.1.notifyCtl.setNotifications')
    return () =>
      held.forEach(c => {
        subscribed = true
        c.reply(null)
      })
  }

  // A change made after the handshake read the session but before the subscription landed would
  // reach no one
  test('a login between the read and the subscription still reaches the app', async () => {
    const subscribe = holdSubscribe()
    connections++
    onEngineConnected()
    await settle(10)

    session = userA
    if (subscribed) {
      await fake.push('keybase.1.NotifySession.loggedIn', {signedUp: false, username: 'testuser'}, {oneway: true})
    }
    subscribe()
    await connected()

    expect(useDaemonState.getState().handshakeState).toBe('done')
    expect(useConfigState.getState().loggedIn).toBe(true)
  })

  // A connection left unsubscribed would run with no notifications at all
  test('a failed subscription fails the attempt and the retry subscribes again', async () => {
    let attempts = 0
    let readBeforeSubscribed = false
    fake.answer('keybase.1.notifyCtl.setNotifications', () => {
      attempts++
      if (attempts === 1) {
        return fakeError(1, 'subscribe failed')
      }
      subscribed = true
      return null
    })
    fake.answer('keybase.1.config.getBootstrapStatus', () => {
      readBeforeSubscribed ||= !subscribed
      return session
    })
    connections++
    onEngineConnected()
    // past the delay before a retry
    for (let i = 0; i < 300 && useDaemonState.getState().handshakeState !== 'done'; i++) {
      await new Promise(resolve => setTimeout(resolve, 10))
    }
    await connected()

    expect(useDaemonState.getState().handshakeState).toBe('done')
    expect(attempts).toBe(2)
    expect(readBeforeSubscribed).toBe(false)
  })

  describe('on fake timers', () => {
    beforeEach(() => {
      jest.useFakeTimers()
    })
    afterEach(() => {
      jest.useRealTimers()
    })
    // The engine's replies travel on node's setImmediate, which fake timers leave alone
    const advance = async (ms: number) => {
      jest.advanceTimersByTime(ms)
      for (let i = 0; i < 10; i++) {
        await tick()
      }
    }

    // Both connections' subscriptions land on the live link; only the newer one's UIs register
    test('a connection superseded before its subscription lands registers no UIs', async () => {
      const held = fake.hold('keybase.1.notifyCtl.setNotifications')
      onEngineConnected()
      await advance(0)
      onEngineConnected()
      await advance(0)
      expect(held.length).toBe(2)
      held.forEach(c => c.reply(null))
      await advance(0)
      await advance(0)

      expect(fake.calls.filter(c => c.method === 'keybase.1.delegateUiCtl.registerChatUI').length).toBe(1)
    })
  })

  test('the badge state the service resends on connect reaches the app', async () => {
    const subscribe = holdSubscribe()
    connections++
    onEngineConnected()
    await settle(10)
    subscribe()
    await connected()
    await settle()

    expect(useNotifState.getState().navBadges.get(Tabs.chatTab)).toBe(3)
  })

  // The reloads a login or a reconnect starts wait out first paint: a second and a frame
  const pastFirstPaint = async () => {
    await new Promise(resolve => setTimeout(resolve, 1100))
    await settle(3)
  }
  const reconnect = async () => {
    fake.drop()
    await settle()
    onEngineDisconnected()
    fake.restart()
    await settle()
    await connect()
  }

  // A link drop keeps the user logged in, so the new connection's handshake starts and ends with
  // the same user, and no login reloads what the missed notifications keep current
  test('a link drop keeps the user logged in through the next handshake', async () => {
    session = userA
    await connect()
    fake.drop()
    await settle()
    onEngineDisconnected()

    expect(useConfigState.getState().loggedIn).toBe(true)
    expect(useCurrentUserState.getState().uid).toBe('u1')
  })

  // Tracking changes made while disconnected were sent to no one
  test('a reconnect that keeps the user logged in reloads who they follow', async () => {
    session = userA
    await connect()
    expect(useConfigState.getState().loggedIn).toBe(true)
    await pastFirstPaint()
    const before = followerRequests()

    await reconnect()
    expect(useDaemonState.getState().handshakeState).toBe('done')
    await pastFirstPaint()

    expect(followerRequests()).toBe(before + 1)
  })

  // Chat changes made while disconnected were sent to no one, and the service's own chat sync runs
  // only when it reaches the server
  test('a reconnect that keeps the user logged in refreshes the inbox after first paint', async () => {
    session = userA
    await connect()
    await pastFirstPaint()
    const before = inboxRefreshes()

    await reconnect()
    expect(inboxRefreshes()).toBe(before)
    await pastFirstPaint()

    expect(inboxRefreshes()).toBe(before + 1)
  })

  // Each reconnect waits out first paint; one that a newer reconnect overtook leaves the reload to it
  test('two quick reconnects reload once', async () => {
    session = userA
    await connect()
    await pastFirstPaint()
    const before = followerRequests()
    const inboxBefore = inboxRefreshes()

    await reconnect()
    await reconnect()
    await pastFirstPaint()

    expect(followerRequests()).toBe(before + 1)
    expect(inboxRefreshes()).toBe(inboxBefore + 1)
  })

  // Go logs in with the paper key before a password recovery's last prompts; the app is not up yet
  test('a reconnect during a held password recovery does not reload', async () => {
    session = userA
    await connect()
    await pastFirstPaint()
    const before = followerRequests()

    useConfigState.getState().dispatch.holdForRecoverPassword(1, true)
    await reconnect()
    await pastFirstPaint()

    expect(followerRequests()).toBe(before)
  })

  // A phone's reconnect leaves the inbox alone; at login the inbox screen does the first refresh
  test('a reconnect on a phone leaves the inbox refresh to the inbox screen', async () => {
    session = userA
    await connect()
    await pastFirstPaint()
    setPhone(true)
    const before = inboxRefreshes()
    const followersBefore = followerRequests()

    await reconnect()
    await pastFirstPaint()

    expect(followerRequests()).toBe(followersBefore + 1)
    expect(inboxRefreshes()).toBe(before)
  })

  // The login of the new user reloads it; a second reload from the handshake is a duplicate
  test('a reconnect that finds another user logged in reloads once', async () => {
    session = userA
    await connect()
    await pastFirstPaint()
    const before = followerRequests()

    session = {...userA, uid: 'u2', username: 'testuser-mac'}
    await reconnect()
    await pastFirstPaint()

    expect(useCurrentUserState.getState().uid).toBe('u2')
    expect(followerRequests()).toBe(before + 1)
  })

  test('the first handshake leaves the follower load to the login', async () => {
    session = userA
    await connect()
    await pastFirstPaint()

    expect(useConfigState.getState().loggedIn).toBe(true)
    expect(followerRequests()).toBe(1)
  })
})

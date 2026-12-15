/** @jest-environment jsdom */
/// <reference types="jest" />
import * as T from '@/constants/types'
import {resetAllStores} from '@/util/zustand'
import {RPCError} from '@/util/errors'
import {fakeError, installFakeEngine, uninstallFakeEngine, type FakeEngine} from '@/test/fake-engine'
import {settle} from '@/test/flush'
import {useConfigState} from '@/stores/config'
import {useCurrentUserState} from '@/stores/current-user'
import {useDaemonState} from '@/stores/daemon'
import {updateInboxTyping, useInboxTypingState} from '@/chat/inbox/typing-state'
import {useSettingsEmailState} from '@/stores/settings-email'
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

describe('the session comes from the daemon; notifications only say to read it', () => {
  const status = (over: Partial<T.RPCGen.BootstrapStatus> = {}) =>
    ({
      deviceID: 'd1',
      deviceName: 'testuser-mac',
      fullname: '',
      loggedIn: true,
      registered: true,
      uid: 'u1',
      username: 'testuser',
      ...over,
    }) as unknown as T.RPCGen.BootstrapStatus
  const userA = status()
  const userB = status({deviceID: 'd2', uid: 'u2', username: 'testuser2'})
  const loggedOut = status({deviceID: '', deviceName: '', loggedIn: false, uid: '', username: ''})

  let replies: Array<(bs: T.RPCGen.BootstrapStatus) => void> = []
  const flush = async () => jest.advanceTimersByTimeAsync(0)
  const notify = (type: string, params: unknown) => _onEngineIncoming({payload: {params}, type} as never)
  const readReplying = async (bs: T.RPCGen.BootstrapStatus) => {
    useDaemonState.getState().dispatch.refreshSessionFromDaemon('test')
    await flush()
    replies[replies.length - 1]?.(bs)
    await flush()
  }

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

  beforeEach(() => {
    jest.useFakeTimers()
    replies = []
    jest.spyOn(T.RPCGen, 'configGetBootstrapStatusRpcPromise').mockImplementation(
      async () =>
        new Promise<T.RPCGen.BootstrapStatus>(resolve => {
          replies.push(resolve)
        })
    )
    jest.spyOn(T.RPCGen, 'loginGetConfiguredAccountsRpcPromise').mockResolvedValue([])
    useConfigState.getState().dispatch.setUserSwitching(false)
    initSharedSubscriptions()
  })
  afterEach(() => {
    jest.useRealTimers()
    jest.restoreAllMocks()
    useConfigState.getState().dispatch.setUserSwitching(false)
    resetAllStores()
  })

  test('loggedOut and loggedIn delivered reversed still end with the last reply', async () => {
    // the service logged out and then in; its two notifications reached us the other way round
    notify('keybase.1.NotifySession.loggedIn', {signedUp: false, username: 'testuser'})
    notify('keybase.1.NotifySession.loggedOut', undefined)
    await flush()
    replies[1]?.(userA)
    await flush()
    replies[0]?.(loggedOut)
    await flush()

    expect(useConfigState.getState().loggedIn).toBe(true)
    expect(useCurrentUserState.getState().username).toBe('testuser')
  })

  test('a loggedOut hint logs out once the daemon says so', async () => {
    await readReplying(userA)
    expect(useConfigState.getState().loggedIn).toBe(true)

    notify('keybase.1.NotifySession.loggedOut', undefined)
    expect(useConfigState.getState().loggedIn).toBe(true)
    await flush()
    replies[replies.length - 1]?.(loggedOut)
    await flush()

    expect(useConfigState.getState().loggedIn).toBe(false)
  })

  test('an http server update applies at once without re-reading the daemon', async () => {
    const before = replies.length
    notify('keybase.1.NotifyService.HTTPSrvInfoUpdate', {info: {address: '127.0.0.1:2', token: 'token'}})
    expect(useConfigState.getState().httpSrv).toEqual({address: '127.0.0.1:2', token: 'token'})
    await flush()
    expect(replies.length).toBe(before)
  })

  test('a reply for another user while logged in logs out first, clearing the old account', async () => {
    await readReplying(userA)
    markAccountState()
    const {changes, unsub} = loginChanges()

    await readReplying(userB)
    unsub()

    expect(changes).toEqual([false, true])
    expect(accountStateCleared()).toBe(true)
    expect(useCurrentUserState.getState().uid).toBe('u2')
    expect(useCurrentUserState.getState().username).toBe('testuser2')
    expect(useDaemonState.getState().bootstrapStatus?.uid).toBe('u2')
  })

  test('the same user again is not a switch', async () => {
    await readReplying(userA)
    markAccountState()
    const {changes, unsub} = loginChanges()

    await readReplying({...userA, fullname: 'changed'} as T.RPCGen.BootstrapStatus)
    unsub()

    expect(changes).toEqual([])
    expect(accountStateCleared()).toBe(false)
  })

  test('logged in with no current user yet is not a switch', async () => {
    useConfigState.getState().dispatch.setLoggedIn(true)
    markAccountState()
    const {changes, unsub} = loginChanges()

    await readReplying(userA)
    unsub()

    expect(changes).toEqual([])
    expect(accountStateCleared()).toBe(false)
    expect(useCurrentUserState.getState().uid).toBe('u1')
  })

  test('starting a switch logs the old account out of our stores', async () => {
    await readReplying(userA)
    markAccountState()
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser2')

    expect(useConfigState.getState().loggedIn).toBe(false)
    expect(accountStateCleared()).toBe(true)
  })

  test("once the switch's target is logged in, a logged-out reply mid-switch is ignored", async () => {
    await readReplying(userA)
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser2')
    await readReplying(userB)
    expect(useConfigState.getState().loggedIn).toBe(true)

    await readReplying(loggedOut)

    expect(useConfigState.getState().loggedIn).toBe(true)
    expect(useCurrentUserState.getState().username).toBe('testuser2')
    expect(useConfigState.getState().userSwitching).toBe(true)
  })

  // A read of the old account in flight when the switch began replies after the reset.
  test("mid-switch, the old account's reply is ignored, and the target's still applies", async () => {
    await readReplying(userA)
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser2')
    const {changes, unsub} = loginChanges()

    await readReplying(userA)
    expect(useConfigState.getState().loggedIn).toBe(false)
    expect(useCurrentUserState.getState().uid).toBe('')

    await readReplying(userB)
    unsub()

    expect(changes).toEqual([true])
    expect(useCurrentUserState.getState().username).toBe('testuser2')
    expect(useConfigState.getState().userSwitching).toBe(true)
  })

  // The navigator for the new account ends the switch (endUserSwitchLandedOn), not its bootstrap.
  test("the switch's target logging in leaves the switch for its navigator to end", async () => {
    await readReplying(userA)
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser2')

    await readReplying(userB)

    expect(useConfigState.getState().loggedIn).toBe(true)
    expect(useCurrentUserState.getState().username).toBe('testuser2')
    expect(useConfigState.getState().userSwitching).toBe(true)
  })

  test('a switch whose login fails ends logged out, no longer switching', async () => {
    await readReplying(userA)
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser')
    await readReplying(loggedOut)

    useConfigState.getState().dispatch.setLoginError(new Error('bad password') as never)
    await readReplying(loggedOut)

    expect(useConfigState.getState().loggedIn).toBe(false)
    expect(useConfigState.getState().userSwitching).toBe(false)
  })

  test.each([
    ['cancelled', new RPCError('Canceling RPC', T.RPCGen.StatusCode.scgeneric)],
    ['ended by a non-RPC error', new Error('engine reset')],
  ])('a switch whose login is %s ends logged out, no longer switching', async (_, error) => {
    await readReplying(userA)
    useConfigState.getState().dispatch.setUserSwitching(true, 'testuser')
    await readReplying(loggedOut)
    expect(useConfigState.getState().userSwitching).toBe(true)

    jest.spyOn(T.RPCGen, 'loginLoginRpcListener').mockRejectedValue(error)
    useConfigState.getState().dispatch.login('testuser2', 'password')
    await flush()

    expect(useConfigState.getState().userSwitching).toBe(false)
    expect(useConfigState.getState().loggedIn).toBe(false)
    replies[replies.length - 1]?.(loggedOut)
    await flush()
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

describe('a reconnect', () => {
  const userA = {
    deviceID: 'd1',
    deviceName: 'testuser-mac',
    fullname: '',
    loggedIn: true,
    registered: true,
    uid: 'u1',
    username: 'testuser',
  } as T.RPCGen.BootstrapStatus
  const loggedOut = {...userA, deviceID: '', deviceName: '', loggedIn: false, uid: '', username: ''}

  let fake: FakeEngine
  // The service's session
  let session: T.RPCGen.BootstrapStatus
  let connections = 0
  const followerRequests = () =>
    fake.calls.filter(c => c.method === 'keybase.1.config.requestFollowingAndUnverifiedFollowers').length
  const inboxRefreshes = () => fake.calls.filter(c => c.method === 'chat.1.local.requestInboxLayout').length

  beforeEach(() => {
    fake = installFakeEngine({onEngineIncoming: _onEngineIncoming})
    // the app reads the gregor UI prefs once it knows the signed-in account
    fake.answer('keybase.1.gregor.getUIPrefs', () => ({prefs: {allowAnimatedEmojis: false, blockButtonsAdders: {}, chosenChannelsTeamnames: [], explodingModes: {}, pinnedConvs: [], teamAccessRequests: {}}, uid: session.uid}))
    session = loggedOut
    connections = 0
    fake.answer('keybase.1.config.getBootstrapStatus', () => session)
    fake.answer('keybase.1.login.getConfiguredAccounts', () => [])
    for (const m of [
      'keybase.1.delegateUiCtl.registerChatUI',
      'keybase.1.delegateUiCtl.registerLogUI',
      'keybase.1.delegateUiCtl.registerHomeUI',
      'keybase.1.delegateUiCtl.registerSecretUI',
      'keybase.1.delegateUiCtl.registerIdentify3UI',
      'keybase.1.delegateUiCtl.registerRekeyUI',
      'keybase.1.delegateUiCtl.registerGregorUIPrefs',
      'keybase.1.delegateUiCtl.registerGregorFirehoseFiltered',
      'keybase.1.notifyCtl.setNotifications',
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
    // resetAllStores keeps the service's last session, which the next test's fresh service does not have
    useDaemonState.setState({bootstrapStatus: undefined})
  })

  // Until the handshake is done and the last UI is registered
  const connect = async () => {
    connections++
    onEngineConnected()
    for (let i = 0; i < 100; i++) {
      const rekeyRegistrations = fake.calls.filter(c => c.method === 'keybase.1.delegateUiCtl.registerRekeyUI')
      if (useDaemonState.getState().handshakeState === 'done' && rekeyRegistrations.length === connections) {
        return
      }
      await settle()
    }
    throw new Error('the handshake never finished registering the UIs')
  }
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

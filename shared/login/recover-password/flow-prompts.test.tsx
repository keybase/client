/** @jest-environment jsdom */
/// <reference types="jest" />
// Each of Go's prompts in a password recovery, through the real flow and engine listener against
// the fake service: where it navigates, and what Go gets back. screens.test.tsx drives the paper key
// path end to end with its screens; logged-out-hold.test.tsx covers the router holding the logged-out
// screens through the run.
import * as T from '@/constants/types'
import {act, cleanup} from '@testing-library/react'
import {CommonActions, StackActions} from '@react-navigation/core'
import {navigationRef} from '@/constants/navigator'
import {resetAllStores} from '@/util/zustand'
import {useConfigState} from '@/stores/config'
import {fakeError, installFakeEngine, type FakeEngine} from '@/test/fake-engine'
import {installNavigation, makeRootState, type MountedNavigation} from '@/test/navigation'
import {
  answerLoggedOut,
  answerPaperKey,
  askNewPassword,
  askPgp,
  flush,
  recover,
  setPassword,
  startRun as startRunOn,
  type Push,
} from '@/test/recover-password'
import {
  cancelRecoverPassword,
  restartRecoverPassword,
  startRecoverPassword,
  submitRecoverPasswordDeviceSelect,
  submitRecoverPasswordNoDevice,
  submitRecoverPasswordPassword,
  submitRecoverPasswordPgpWarning,
} from './flow'
import PromptResetPassword from './prompt-reset-password'

let nav: MountedNavigation
let fake: FakeEngine

const resetPassword = 'recoverPasswordPromptResetPassword'

// Logged out; recovery starts from a screen above login, as from the provisioning screens.
const install = (
  above: ReadonlyArray<{name: string; params?: object}> = [{name: 'username', params: {username: 'testuser'}}]
) => {
  nav = installNavigation({
    rootState: makeRootState({above, loggedIn: false}),
    screen: r => (r.name === resetPassword ? <PromptResetPassword route={r as never} /> : null),
  })
}

beforeEach(() => {
  fake = installFakeEngine()
  answerLoggedOut(fake)
})

afterEach(() => {
  cleanup()
  resetAllStores()
})

const loggedOutStack = () => nav.getRootState()?.routes?.[0]?.state?.routes.map(r => r.name)
const rootNames = () => nav.getRootState()?.routes?.map(r => r.name)
const recoverCalls = () => fake.calls.filter(c => c.method === recover).length
const inputCanceled = {error: {code: T.RPCGen.StatusCode.scinputcanceled}}

const startRun = async (start?: () => void) => startRunOn(fake, start)

const askDevice = async (push: Push) => {
  const chosen = push('keybase.1.loginUi.chooseDeviceToRecoverWith', {devices: []})
  await flush()
  return {chosen}
}

const askPaperKey = async (push: Push, retryLabel = '') => {
  const paperKey = push('keybase.1.secretUi.getPassphrase', {
    pinentry: {retryLabel, type: T.RPCGen.PassphraseType.paperKey},
  })
  await flush()
  return {paperKey}
}

// The user answers from a screen; the answer crosses to the service a turn later.
const user = async (f: () => void) => {
  act(f)
  await flush()
}

describe('device selection', () => {
  test('cancelling the chooser answers input-canceled and pops it', async () => {
    install()
    const {push} = await startRun()
    const {chosen} = await askDevice(push)
    expect(loggedOutStack()).toEqual(['login', 'username', 'recoverPasswordDeviceSelector'])

    await user(cancelRecoverPassword)
    expect(await chosen).toMatchObject(inputCanceled)
    expect(loggedOutStack()).toEqual(['login', 'username'])
  })

  test('selecting no device answers with an empty device id', async () => {
    install()
    const {push} = await startRun()
    const {chosen} = await askDevice(push)
    await user(submitRecoverPasswordNoDevice)
    await expect(chosen).resolves.toEqual({result: ''})
  })

  test('an empty device id from the selector is a cancel', async () => {
    install()
    const {push} = await startRun()
    const {chosen} = await askDevice(push)
    await user(() => submitRecoverPasswordDeviceSelect(undefined))
    expect(await chosen).toMatchObject(inputCanceled)
  })

  test('the device selector replaces the current screen when asked to', async () => {
    install()
    const {push} = await startRun(() => startRecoverPassword({replaceRoute: true, username: 'testuser'}))
    await askDevice(push)
    expect(loggedOutStack()).toEqual(['login', 'recoverPasswordDeviceSelector'])
    expect(nav.visibleScreen()?.params).toEqual({devices: []})
  })
})

describe('paper key prompt', () => {
  test("Go's retry label shows as the screen's error", async () => {
    install()
    const {push} = await startRun()
    await askPaperKey(push, 'nope')
    expect(loggedOutStack()).toEqual(['login', 'recoverPasswordPaperKey'])
    expect(nav.visibleScreen()?.params).toEqual({error: 'nope'})
  })

  test('an empty retry label shows no error', async () => {
    install()
    const {push} = await startRun()
    await askPaperKey(push)
    expect(nav.visibleScreen()?.params).toEqual({error: undefined})
  })

  test('backing out of the paper key prompt answers input-canceled and restarts recovery', async () => {
    install()
    const {push} = await startRun()
    const {paperKey} = await askPaperKey(push)

    await user(cancelRecoverPassword)
    expect(await paperKey).toMatchObject(inputCanceled)
    expect(recoverCalls()).toBe(2)
  })
})

// Go asks about pgp keys and for a new password once the paper key has logged it in, holding back
// its login notification.
describe('after the paper key', () => {
  // Go asks for the paper key once the user picks it in the device chooser, which it replaces.
  const pastPaperKey = async () => {
    install()
    const run = await startRun()
    const {chosen} = await askDevice(run.push)
    await user(() => submitRecoverPasswordDeviceSelect(T.Devices.stringToDeviceID('paper-1')))
    await chosen
    await answerPaperKey(run.push)
    return run
  }

  test('Continue answers true, and a cancel after it does not change the answer', async () => {
    const {push} = await pastPaperKey()
    const {answer: pgp} = await askPgp(push)
    await user(() => {
      submitRecoverPasswordPgpWarning()
      submitRecoverPasswordPgpWarning()
      cancelRecoverPassword()
    })
    await expect(pgp).resolves.toEqual({result: true})
  })

  test('cancelling the pgp warning answers false without restarting', async () => {
    const {push} = await pastPaperKey()
    const {answer: pgp} = await askPgp(push)
    await user(() => {
      cancelRecoverPassword()
      submitRecoverPasswordPgpWarning()
    })
    await expect(pgp).resolves.toEqual({result: false})
    expect(recoverCalls()).toBe(1)
  })

  test("a rejected password shows Go's error in place", async () => {
    const {push} = await pastPaperKey()
    const {answer: first} = await askNewPassword(push)
    await user(() => submitRecoverPasswordPassword('hunter2'))
    await first

    void push('keybase.1.secretUi.getPassphrase', {
      pinentry: {retryLabel: 'too short', type: T.RPCGen.PassphraseType.passPhrase},
    })
    await flush()
    expect(loggedOutStack()).toEqual(['login', 'username', setPassword])
    expect(nav.visibleScreen()?.params).toEqual({error: 'too short'})
  })

  // A back press while Go checks the paper key declines whichever prompt comes next, once.
  test('a back press after the paper key declines only the next prompt', async () => {
    const {push} = await pastPaperKey()
    await user(cancelRecoverPassword)
    const {answer: pgp} = await askPgp(push)
    await expect(pgp).resolves.toEqual({result: false})
    // the decline closes the paper key screen, as the back would have
    expect(loggedOutStack()).toEqual(['login', 'username'])

    const {answer: password} = await askNewPassword(push)
    expect(loggedOutStack()).toEqual(['login', setPassword])
    await user(() => submitRecoverPasswordPassword('hunter2hunter2'))
    await expect(password).resolves.toEqual({result: {passphrase: 'hunter2hunter2', storeSecret: true}})
  })

  test('a prompt left up when the run ends takes no answer', async () => {
    const {push, reply} = await pastPaperKey()
    const answered = jest.fn()
    const {answer: password} = await askNewPassword(push)
    void password.then(answered)
    expect(nav.visibleScreen()?.name).toBe(setPassword)

    reply(fakeError(T.RPCGen.StatusCode.scgeneric, 'the service gave up'))
    await flush()
    await user(() => {
      submitRecoverPasswordPassword('hunter2hunter2')
      cancelRecoverPassword()
    })
    expect(answered).not.toHaveBeenCalled()
  })
})

test('a device-recovery explanation replaces the current screen, and stays once the run ends', async () => {
  install()
  const {push, reply} = await startRun()
  void push('keybase.1.loginUi.explainDeviceRecovery', {
    kind: T.RPCGen.DeviceType.mobile,
    name: 'testuser-mac',
  })
  await flush()
  expect(loggedOutStack()).toEqual(['login', 'recoverPasswordExplainDevice'])
  expect(nav.visibleScreen()?.params).toEqual({
    deviceName: 'testuser-mac',
    deviceType: T.RPCGen.DeviceType.mobile,
    username: 'testuser',
  })

  // Go ends the run here: the explanation is what the user acts on.
  reply(null)
  await flush()
  expect(loggedOutStack()).toEqual(['login', 'recoverPasswordExplainDevice'])
  expect(useConfigState.getState().recoverPasswordHold).toBe(0)
})

test('a reset prompt that is not a password reset hands off to the account reset flow', async () => {
  install()
  const {push} = await startRun()
  const prompt = push('keybase.1.loginUi.promptResetAccount', {
    prompt: {t: T.RPCGen.ResetPromptType.enterNoDevices},
  })
  await flush()
  await expect(prompt).resolves.toEqual({result: T.RPCGen.ResetPromptResponse.nothing})
  expect(loggedOutStack()).toEqual(['login', 'recoverPasswordPromptResetAccount'])
  expect(nav.visibleScreen()?.params).toEqual({skipPassword: true, username: 'testuser'})
})

// Go waits on the reset-password prompt, so the user taking its screen away has to answer it.
test.each([
  ['a back press', () => CommonActions.goBack()],
  ['a pop', () => StackActions.pop()],
] as const)('%s on the reset-password screen answers Go, and the run lets go of the hold', async (_, removal) => {
  install()
  const {push, reply} = await startRun()
  const prompt = push('keybase.1.loginUi.promptResetAccount', {
    prompt: {t: T.RPCGen.ResetPromptType.enterResetPw},
  })
  await flush()
  expect(loggedOutStack()).toEqual(['login', 'username', resetPassword])
  expect(useConfigState.getState().recoverPasswordHold).not.toBe(0)

  await user(() => navigationRef.dispatch(removal()))
  await expect(prompt).resolves.toEqual({result: T.RPCGen.ResetPromptResponse.nothing})
  // the back alone took the screen away
  expect(loggedOutStack()).toEqual(['login', 'username'])

  // Go ends the run on that answer, and the hold on the logged-out screens goes with it.
  reply(null)
  await flush()
  expect(useConfigState.getState().recoverPasswordHold).toBe(0)
})

// The header back on the reset-password screen starts over; the old run's prompt gets its answer.
test('the reset-password back that restarts recovery answers Go first', async () => {
  install()
  const {push} = await startRun()
  const prompt = push('keybase.1.loginUi.promptResetAccount', {
    prompt: {t: T.RPCGen.ResetPromptType.enterResetPw},
  })
  await flush()
  expect(nav.visibleScreen()?.name).toBe(resetPassword)

  await user(() => restartRecoverPassword('testuser'))
  await expect(prompt).resolves.toEqual({result: T.RPCGen.ResetPromptResponse.nothing})
  expect(recoverCalls()).toBe(2)
})

// Go refuses a logged-in run; the app stays up, so its error shows as a modal over it.
test('a start while logged in takes no hold, and Go refusing it shows a modal', async () => {
  useConfigState.getState().dispatch.setLoggedIn(true)
  nav = installNavigation({rootState: makeRootState()})
  const {reply} = await startRun()
  expect(useConfigState.getState().recoverPasswordHold).toBe(0)

  reply(fakeError(T.RPCGen.StatusCode.scalreadyloggedin, 'Already logged in as a different user'))
  await flush()
  expect(rootNames()).toEqual(['loggedIn', 'recoverPasswordErrorModal'])
  expect(nav.visibleScreen()?.params).toEqual({error: expect.stringContaining('Already logged in')})
})

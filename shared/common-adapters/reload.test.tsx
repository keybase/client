/** @jest-environment jsdom */
/// <reference types="jest" />

import {act, cleanup, render} from '@testing-library/react'
import * as T from '@/constants/types'
import * as Tabs from '@/constants/tabs'
import {navigationRef} from '@/constants/navigator'
import {switchTab} from '@/constants/router'
import {installNavigation, makeRootState, renders, rendersUntil} from '@/test/navigation'
import {RPCError} from '@/util/errors'
import {useConfigState} from '@/stores/config'
import {useDaemonState} from '@/stores/daemon'
import {useShellState} from '@/stores/shell'
import {useWaitingState} from '@/stores/waiting'
import {testWaitingKey} from '@/test/waiting-key'
import {installFakeEngine, uninstallFakeEngine} from '@/test/fake-engine'
import Reloadable from './reload'
import Text from './text'

const key = testWaitingKey('test:reloadable')
const errorText = "We're having a hard time loading this page."
const networkError = () => new RPCError('load failed', T.RPCGen.StatusCode.scapinetworkerror)

const setOnline = (online: boolean) => {
  act(() => {
    useShellState.getState().dispatch.osNetworkStatusChanged(online, 'notavailable')
  })
}

const startLoad = () => {
  act(() => {
    useWaitingState.getState().dispatch.increment([key])
  })
}

const endLoad = (error?: RPCError) => {
  act(() => {
    useWaitingState.getState().dispatch.decrement([key], error)
  })
}

const failLoad = () => {
  startLoad()
  endLoad(networkError())
}

const renderReloadable = (onReload: jest.Mock) =>
  render(
    <Reloadable onReload={onReload} waitingKeys={[key]}>
      <Text type="Body">loaded</Text>
    </Reloadable>
  )

describe('Reloadable', () => {
  beforeEach(() => {
    // the service side of osNetworkStatusChanged's reachability nudges
    const fake = installFakeEngine()
    fake.answer('keybase.1.reachability.checkReachability', () => ({reachable: 1}))
    fake.answer('keybase.1.SimpleFS.simpleFSCheckReachability', () => null)
    useDaemonState.setState({handshakeState: 'done'})
    useConfigState.setState({loggedIn: true})
  })

  afterEach(() => {
    cleanup()
    uninstallFakeEngine()
    act(() => {
      useShellState.setState({mobileAppState: 'unknown', networkStatus: undefined})
      useConfigState.setState({loggedIn: false, userSwitching: false})
      useDaemonState.setState({handshakeState: 'loading'})
      useWaitingState.getState().dispatch.clear([key])
    })
  })

  test('retries a failed load once the network is back', () => {
    setOnline(false)
    const onReload = jest.fn()
    const {container} = renderReloadable(onReload)
    failLoad()
    expect(container.textContent).toContain(errorText)
    expect(onReload).not.toHaveBeenCalled()

    setOnline(true)
    expect(onReload).toHaveBeenCalledTimes(1)
    expect(onReload).toHaveBeenCalledWith(true)
  })

  test('does not reload on the network coming back when nothing failed', () => {
    setOnline(false)
    const onReload = jest.fn()
    const {container} = renderReloadable(onReload)
    setOnline(true)
    expect(container.textContent).toContain('loaded')
    expect(onReload).not.toHaveBeenCalled()
  })

  test('does not reload when the network was never seen offline', () => {
    setOnline(true)
    const onReload = jest.fn()
    renderReloadable(onReload)
    failLoad()
    setOnline(true)
    expect(onReload).not.toHaveBeenCalled()
  })

  test('a reconnect during a load retries once that load fails', () => {
    setOnline(false)
    const onReload = jest.fn()
    const {container} = renderReloadable(onReload)
    failLoad()
    startLoad()
    setOnline(true)
    expect(onReload).not.toHaveBeenCalled()

    endLoad(networkError())
    expect(container.textContent).toContain(errorText)
    expect(onReload).toHaveBeenCalledTimes(1)
  })

  test('a reconnect during a load does nothing once that load succeeds', () => {
    setOnline(false)
    const onReload = jest.fn()
    const {container} = renderReloadable(onReload)
    failLoad()
    startLoad()
    setOnline(true)
    endLoad()
    expect(container.textContent).toContain('loaded')
    expect(onReload).not.toHaveBeenCalled()

    // nothing left over for a later failure
    failLoad()
    expect(onReload).not.toHaveBeenCalled()
  })

  test('waits for the service handshake before retrying', () => {
    setOnline(false)
    const onReload = jest.fn()
    renderReloadable(onReload)
    failLoad()
    act(() => {
      useDaemonState.setState({handshakeState: 'loading'})
    })
    setOnline(true)
    expect(onReload).not.toHaveBeenCalled()

    act(() => {
      useDaemonState.setState({handshakeState: 'done'})
    })
    expect(onReload).toHaveBeenCalledTimes(1)
  })

  test('only the focused screen retries; a covered one retries once it is focused', async () => {
    const onRootReload = jest.fn()
    const onTopReload = jest.fn()
    setOnline(false)
    act(() => {
      installNavigation({
        rootState: makeRootState({
          tab: Tabs.peopleTab,
          tabStack: [{name: 'peopleRoot'}, {name: 'profile', params: {username: 'testuser'}}],
        }),
        screen: r =>
          r.name === 'peopleRoot' || r.name === 'profile' ? (
            <Reloadable onReload={r.name === 'peopleRoot' ? onRootReload : onTopReload} waitingKeys={[key]}>
              <Text type="Body">loaded</Text>
            </Reloadable>
          ) : null,
      })
    })
    await rendersUntil(() => navigationRef.isReady())
    // both screens show the error of the key they share
    failLoad()
    setOnline(true)
    expect(onTopReload).toHaveBeenCalledTimes(1)
    expect(onRootReload).not.toHaveBeenCalled()

    act(() => {
      navigationRef.goBack()
    })
    await rendersUntil(() => onRootReload.mock.calls.length > 0)
    expect(onRootReload).toHaveBeenCalledTimes(1)
    expect(onRootReload).toHaveBeenCalledWith(true)
  })

  test('going back to a screen showing the error does not retry it without a reconnect', async () => {
    const onRootReload = jest.fn()
    const onTopReload = jest.fn()
    setOnline(true)
    act(() => {
      installNavigation({
        rootState: makeRootState({
          tab: Tabs.peopleTab,
          tabStack: [{name: 'peopleRoot'}, {name: 'profile', params: {username: 'testuser'}}],
        }),
        screen: r =>
          r.name === 'peopleRoot' || r.name === 'profile' ? (
            <Reloadable onReload={r.name === 'peopleRoot' ? onRootReload : onTopReload} waitingKeys={[key]}>
              <Text type="Body">loaded</Text>
            </Reloadable>
          ) : null,
      })
    })
    await rendersUntil(() => navigationRef.isReady())
    failLoad()
    act(() => {
      navigationRef.goBack()
    })
    await renders()
    expect(onRootReload).not.toHaveBeenCalled()
    expect(onTopReload).not.toHaveBeenCalled()
  })

  test('mounting while the key still holds an old error does not reload', () => {
    setOnline(false)
    setOnline(true)
    failLoad()
    const onReload = jest.fn()
    const {container} = renderReloadable(onReload)
    expect(container.textContent).toContain(errorText)
    expect(onReload).not.toHaveBeenCalled()
  })

  test('on a phone, a visited tab that is not showing retries once it is shown', async () => {
    const onPeopleReload = jest.fn()
    const onTeamsReload = jest.fn()
    setOnline(false)
    act(() => {
      installNavigation({
        layout: 'phone',
        rootState: makeRootState({tab: Tabs.peopleTab}),
        screen: r =>
          r.name === 'peopleRoot' || r.name === 'teamsRoot' ? (
            <Reloadable onReload={r.name === 'peopleRoot' ? onPeopleReload : onTeamsReload} waitingKeys={[key]}>
              <Text type="Body">loaded</Text>
            </Reloadable>
          ) : null,
      })
    })
    await rendersUntil(() => navigationRef.isReady())
    act(() => {
      switchTab(Tabs.teamsTab)
    })
    await rendersUntil(() => navigationRef.getCurrentRoute()?.name === 'teamsRoot')
    await renders()
    failLoad()
    setOnline(true)
    expect(onTeamsReload).toHaveBeenCalledTimes(1)
    expect(onPeopleReload).not.toHaveBeenCalled()

    act(() => {
      switchTab(Tabs.peopleTab)
    })
    await rendersUntil(() => onPeopleReload.mock.calls.length > 0)
    expect(onPeopleReload).toHaveBeenCalledTimes(1)
    expect(onPeopleReload).toHaveBeenCalledWith(true)
  })

  test('a retry owed while the network dropped again waits for it to come back', () => {
    setOnline(false)
    const onReload = jest.fn()
    renderReloadable(onReload)
    failLoad()
    startLoad()
    setOnline(true)
    setOnline(false)
    endLoad(networkError())
    expect(onReload).not.toHaveBeenCalled()

    setOnline(true)
    expect(onReload).toHaveBeenCalledTimes(1)
  })

  test('pressing Retry covers a reconnect retry still owed', () => {
    setOnline(false)
    const onReload = jest.fn()
    const {container} = renderReloadable(onReload)
    failLoad()
    act(() => {
      useConfigState.setState({userSwitching: true})
    })
    setOnline(true)
    const retry = Array.from(container.querySelectorAll('*')).find(el => el.textContent === 'Retry')
    act(() => {
      retry?.dispatchEvent(new MouseEvent('click', {bubbles: true}))
    })
    expect(onReload).toHaveBeenCalledTimes(1)

    act(() => {
      useConfigState.setState({userSwitching: false})
    })
    expect(onReload).toHaveBeenCalledTimes(1)
  })

  test('does not retry while logged out', () => {
    setOnline(false)
    const onReload = jest.fn()
    renderReloadable(onReload)
    failLoad()
    act(() => {
      useConfigState.setState({loggedIn: false})
    })
    setOnline(true)
    expect(onReload).not.toHaveBeenCalled()
  })

  test('waits for a backgrounded app to come back before retrying', () => {
    setOnline(false)
    const onReload = jest.fn()
    renderReloadable(onReload)
    failLoad()
    act(() => {
      useShellState.setState({mobileAppState: 'background'})
    })
    setOnline(true)
    expect(onReload).not.toHaveBeenCalled()

    act(() => {
      useShellState.setState({mobileAppState: 'active'})
    })
    expect(onReload).toHaveBeenCalledTimes(1)
  })

  test('a covered screen that reloads on focus loads once when shown after a reconnect', async () => {
    const onRootReload = jest.fn()
    setOnline(false)
    act(() => {
      installNavigation({
        rootState: makeRootState({
          tab: Tabs.peopleTab,
          tabStack: [{name: 'peopleRoot'}, {name: 'profile', params: {username: 'testuser'}}],
        }),
        screen: r =>
          r.name === 'peopleRoot' ? (
            <Reloadable onReload={onRootReload} reloadOnMount={true} waitingKeys={[key]}>
              <Text type="Body">loaded</Text>
            </Reloadable>
          ) : null,
      })
    })
    await rendersUntil(() => navigationRef.isReady())
    failLoad()
    setOnline(true)
    act(() => {
      navigationRef.goBack()
    })
    await rendersUntil(() => onRootReload.mock.calls.length > 0)
    await renders()
    expect(onRootReload).toHaveBeenCalledTimes(1)
  })

  test('waits for an account switch to end before retrying', () => {
    setOnline(false)
    const onReload = jest.fn()
    renderReloadable(onReload)
    failLoad()
    act(() => {
      useConfigState.setState({userSwitching: true})
    })
    setOnline(true)
    expect(onReload).not.toHaveBeenCalled()

    act(() => {
      useConfigState.setState({userSwitching: false})
    })
    expect(onReload).toHaveBeenCalledTimes(1)
  })
})

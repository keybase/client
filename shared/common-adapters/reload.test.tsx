/** @jest-environment jsdom */
/// <reference types="jest" />

import {act, cleanup, render} from '@testing-library/react'
import * as T from '@/constants/types'
import {RPCError} from '@/util/errors'
import {useShellState} from '@/stores/shell'
import {useWaitingState} from '@/stores/waiting'
import {testWaitingKey} from '@/test/waiting-key'
import Reloadable from './reload'
import Text from './text'

const key = testWaitingKey('test:reloadable')

const setOnline = (online: boolean) => {
  act(() => {
    useShellState.setState({networkStatus: {online, type: 'notavailable'}})
  })
}

const failLoad = (code: number) => {
  act(() => {
    const {decrement, increment} = useWaitingState.getState().dispatch
    increment([key])
    decrement([key], new RPCError('load failed', code))
  })
}

const renderReloadable = (onReload: jest.Mock) =>
  render(
    <Reloadable onReload={onReload} waitingKeys={[key]}>
      <Text type="Body">loaded</Text>
    </Reloadable>
  )

describe('Reloadable', () => {
  afterEach(() => {
    cleanup()
    act(() => {
      useShellState.setState({networkStatus: undefined})
      useWaitingState.getState().dispatch.clear([key])
    })
  })

  test('retries a load that failed offline once the network is back', () => {
    setOnline(false)
    const onReload = jest.fn()
    const {container} = renderReloadable(onReload)
    failLoad(T.RPCGen.StatusCode.scapinetworkerror)
    expect(container.textContent).toContain("We're having a hard time loading this page.")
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
    failLoad(T.RPCGen.StatusCode.scapinetworkerror)
    setOnline(true)
    expect(onReload).not.toHaveBeenCalled()
  })

  test('does not reload while a retry is already in flight', () => {
    setOnline(false)
    const onReload = jest.fn()
    const {container} = renderReloadable(onReload)
    failLoad(T.RPCGen.StatusCode.scapinetworkerror)
    // A Retry in flight whose earlier error is still showing
    act(() => {
      const {batch} = useWaitingState.getState().dispatch
      batch([{increment: true, key}])
      batch([{error: new RPCError('load failed', T.RPCGen.StatusCode.scapinetworkerror), key}])
    })
    expect(container.textContent).toContain("We're having a hard time loading this page.")
    setOnline(true)
    expect(onReload).not.toHaveBeenCalled()
  })
})

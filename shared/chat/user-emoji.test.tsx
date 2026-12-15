/** @jest-environment jsdom */
/// <reference types="jest" />

import {afterEach, beforeEach, expect, test} from '@jest/globals'
import {cleanup, renderHook} from '@testing-library/react'
import * as T from '@/constants/types'
import {useDaemonState} from '@/stores/daemon'
import {installFakeEngine, type FakeEngine} from '@/test/fake-engine'
import {flush} from '@/test/flush'
import {resetAllStores} from '@/util/zustand'
import {useUserEmoji} from './user-emoji'

const userEmojis = 'chat.1.local.userEmojis'
let fake: FakeEngine

beforeEach(() => {
  fake = installFakeEngine()
  fake.answer(userEmojis, () => ({emojis: {emojis: []}}))
  useDaemonState.setState({handshakeState: 'done'})
})

afterEach(() => {
  cleanup()
  resetAllStores()
})

const conv = (i: number) => T.Chat.stringToConversationIDKey(i.toString(16).padStart(4, '0'))
const calls = () => fake.calls.filter(c => c.method === userEmojis).length
const open = async (i: number) => {
  const {unmount} = renderHook(() => useUserEmoji({conversationIDKey: conv(i)}))
  await flush()
  unmount()
}

test('only the 32 most recently opened conversations keep their emoji', async () => {
  for (let i = 0; i < 33; i++) {
    await open(i)
  }
  expect(calls()).toBe(33)

  // the second one is still cached, inside its stale window
  await open(1)
  expect(calls()).toBe(33)

  // the first was the least recently asked for when the 33rd came in
  await open(0)
  expect(calls()).toBe(34)
})

test('a conversation still open keeps its emoji past the cap, and they are dropped in turn once it closes', async () => {
  const first = renderHook(() => useUserEmoji({conversationIDKey: conv(0)}))
  await flush()
  for (let i = 1; i < 33; i++) {
    await open(i)
  }
  // the first is still open, so the second was dropped in its place
  await open(1)
  expect(calls()).toBe(34)

  first.unmount()
  for (let i = 33; i < 64; i++) {
    await open(i)
  }
  await open(0)
  expect(calls()).toBe(66)
})

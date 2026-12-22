/** @jest-environment jsdom */
/// <reference types="jest" />
import * as T from '@/constants/types'
import {makeMessageText} from '@/constants/chat/message'
import {act, cleanup, render} from '@testing-library/react'
import {useCurrentUserState} from '@/stores/current-user'
import {resetAllStores} from '@/util/zustand'
import {installFakeEngine, type FakeEngine} from '@/test/fake-engine'
import {paramsOf} from '@/test/fake-thread-load'
import {settle} from '@/test/flush'
import {navigationWrapper} from '@/test/navigation'
import {ConversationThreadProvider, useConversationThreadActions} from '../thread-context'
import {
  ConversationInputProvider,
  useConversationInput,
  type ConversationInputState,
} from '../input-area/input-state'
import type GiphyType from '.'

type WebViewProps = {onMessage: (e: {nativeEvent: {data: string}}) => void; source: {uri: string}}
let mockWebView: WebViewProps | undefined
// the web view is native
jest.mock('react-native-webview', () => ({
  WebView: (p: WebViewProps) => {
    mockWebView = p
    return null
  },
}))

// The export is picked at module load, so load it with isMobile set and put the flag back before
// rendering, keeping the desktop common-adapters.
const g = globalThis as unknown as {isMobile: boolean}
g.isMobile = true
const Giphy = (require('.') as {default: typeof GiphyType}).default
g.isMobile = false

const convID = T.Chat.conversationIDToKey(new Uint8Array([1, 2, 3, 4]))
const postText = 'chat.1.local.postTextNonblock'
const trackGiphySelect = 'chat.1.local.trackGiphySelect'
const gif = {
  preferredPreviewUrl: '',
  previewHeight: 120,
  previewIsVideo: false,
  previewUrl: 'http://127.0.0.1/preview',
  previewWidth: 160,
  targetUrl: 'https://keybase.io/a.gif?x=1&y=2',
}

type Handles = {
  input: ReturnType<typeof useConversationInput<ConversationInputState>>
  thread: ReturnType<typeof useConversationThreadActions>
}
let handles: Handles | undefined
const Probe = (p: {onRender: (h: Handles) => void}) => {
  p.onRender({input: useConversationInput(s => s), thread: useConversationThreadActions()})
  return null
}

let fake: FakeEngine
const renderGallery = () => {
  const {wrapper: Nav} = navigationWrapper({params: {conversationIDKey: convID}, route: 'chatRoot'})
  render(
    <Nav>
      <ConversationThreadProvider id={convID}>
        <ConversationInputProvider id={convID}>
          <Giphy />
          <Probe
            onRender={h => {
              handles = h
            }}
          />
        </ConversationInputProvider>
      </ConversationThreadProvider>
    </Nav>
  )
  act(() => {
    handles?.input.dispatch.setGiphyResult({galleryUrl: 'http://127.0.0.1/gallery', results: [gif]})
  })
}
const tapInPage = async (data: string) => {
  const webView = mockWebView
  if (!webView) throw new Error('the gallery did not render')
  act(() => {
    webView.onMessage({nativeEvent: {data}})
  })
  await act(async () => settle(4))
}

beforeEach(() => {
  useCurrentUserState.getState().dispatch.setBootstrap({
    deviceID: 'device-id',
    deviceName: 'test-device',
    uid: 'uid',
    username: 'testuser',
  })
  fake = installFakeEngine()
  fake.answer(postText, () => ({outboxID: new Uint8Array([1])}))
  fake.answer(trackGiphySelect, () => null)
})

afterEach(() => {
  cleanup()
  mockWebView = undefined
  handles = undefined
  resetAllStores()
})

test('tapping a gif in the mobile gallery sends it as the pending reply', async () => {
  renderGallery()
  const ordinal = T.Chat.numberToOrdinal(1001)
  const id = T.Chat.numberToMessageID(1001)
  act(() => {
    handles?.thread.addMessages([makeMessageText({author: 'testuser', conversationIDKey: convID, id, ordinal})], {
      markAsRead: false,
    })
    handles?.input.dispatch.reply(ordinal)
  })

  await tapInPage(gif.targetUrl)

  expect(paramsOf(fake, trackGiphySelect)).toEqual([{result: gif}])
  expect(paramsOf(fake, postText)).toEqual([expect.objectContaining({body: gif.targetUrl, replyTo: id})])
  expect(handles?.input.replyTo).toBe(T.Chat.numberToOrdinal(0))
})

test('a page message that is not one of the results sends nothing', async () => {
  renderGallery()
  await tapInPage('https://keybase.io/other.gif')
  expect(paramsOf(fake, postText)).toEqual([])
})

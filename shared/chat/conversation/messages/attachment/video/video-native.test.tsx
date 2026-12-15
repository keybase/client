/** @jest-environment jsdom */
/// <reference types="jest" />
import type * as React from 'react'
import type * as RTL from '@testing-library/react'
import type * as MessageModule from '@/constants/chat/message'
import type * as T from '@/constants/types'
import type * as VideoImplModule from './videoimpl'

// videoimpl picks its native half when it loads, so the platform globals flip before any require.
// isIOS stays off: the iOS theme needs DynamicColorIOS, which the react-native test stub lacks.
const g = globalThis as unknown as {isElectron: boolean; isIOS: boolean; isMobile: boolean}
g.isMobile = true
g.isIOS = false
g.isElectron = false

type HostProps = {children?: unknown; onLongPress?: () => void; onPress?: () => void; style?: unknown}
let mockPressables: Array<HostProps> = []
let mockViews: Array<HostProps> = []
// emit is native sending the player an event
type FakePlayer = {emit: (event: string) => void; loop: boolean; pause: jest.Mock; play: jest.Mock; replay: jest.Mock}
let mockPlayers: Array<FakePlayer> = []
let mockPlayerReleased = false
let mockMountedVideoViews = 0
type VideoViewProps = {contentFit?: string; fullscreenOptions?: {enable?: boolean}; style?: {height: number; width: number}}
let mockVideoViewProps: VideoViewProps | undefined

jest.mock('react-native', () => {
  const actual = jest.requireActual<Record<string, unknown>>('react-native')
  const mockHost = (p: HostProps) => {
    if (p.onPress) mockPressables.push(p)
    return typeof p.children === 'function' ? null : (p.children ?? null)
  }
  // a phone's window: the test environment's is 0 wide, which sizes every preview below zero
  const dimensions = actual['Dimensions'] as object
  const window = {fontScale: 1, height: 874, scale: 3, width: 402}
  return {
    ...actual,
    Dimensions: {...dimensions, get: () => window},
    Image: mockHost,
    Keyboard: {dismiss: () => {}},
    Pressable: mockHost,
    Text: mockHost,
    View: (p: HostProps) => {
      mockViews.push(p)
      return mockHost(p)
    },
    useColorScheme: () => 'light',
  }
})
// expo-image's view is native
jest.mock('expo-image', () => ({Image: () => null}))
// expo's own useEvent hooks, which subscribe through the player's addListener
jest.mock('expo', () => jest.requireActual<object>('@/node_modules/expo/build/hooks/useEvent'))
// the player and its view are native
jest.mock('expo-video', () => {
  // eslint-disable-next-line @typescript-eslint/no-require-imports
  const {useEffect, useState} = require('react') as typeof React
  return {
    VideoView: (p: VideoViewProps) => {
      mockVideoViewProps = p
      useEffect(() => {
        mockMountedVideoViews++
        return () => {
          mockMountedVideoViews--
        }
      }, [])
      return null
    },
    useVideoPlayer: (_source: string, setup: (p: FakePlayer) => void) => {
      const [player] = useState(() => {
        const released = () => {
          if (mockPlayerReleased) throw new Error('NativeSharedObjectNotFoundException')
        }
        const listeners = new Map<string, Set<() => void>>()
        const listenersTo = (event: string) => {
          const set = listeners.get(event) ?? new Set()
          listeners.set(event, set)
          return set
        }
        let loop = true
        const p = {
          addListener: (event: string, listener: () => void) => {
            listenersTo(event).add(listener)
            return {remove: () => listenersTo(event).delete(listener)}
          },
          emit: (event: string) => {
            for (const l of [...listenersTo(event)]) l()
          },
          pause: jest.fn(released),
          play: jest.fn(released),
          removeListener: (event: string, listener: () => void) => {
            listenersTo(event).delete(listener)
          },
          replay: jest.fn(released),
        } as Omit<FakePlayer, 'loop'> as FakePlayer
        Object.defineProperty(p, 'loop', {
          get: () => loop,
          set: (v: boolean) => {
            released()
            loop = v
          },
        })
        mockPlayers.push(p)
        setup(p)
        return p
      })
      return player
    },
  }
})

/* eslint-disable @typescript-eslint/no-require-imports */
const {act, cleanup, render} = require('@testing-library/react') as typeof RTL
const Message = require('@/constants/chat/message') as typeof MessageModule
const TT = require('@/constants/types') as typeof T
const VideoImpl = (require('./videoimpl') as typeof VideoImplModule).default
/* eslint-enable @typescript-eslint/no-require-imports */

const message = Message.makeMessageAttachment({
  attachmentType: 'image',
  author: 'testuser',
  fileURL: 'http://127.0.0.1/file?id=1',
  id: TT.Chat.numberToMessageID(10),
  ordinal: TT.Chat.numberToOrdinal(10),
  previewHeight: 100,
  previewURL: 'http://127.0.0.1/preview?id=1',
  previewWidth: 200,
  videoDuration: '0:05',
})

const renderVideo = (m = message) => render(<VideoImpl allowPlay={true} message={m} showPopup={() => {}} />)

const press = (pred: (p: HostProps) => boolean) => {
  const target = mockPressables.findLast(pred)
  if (!target) throw new Error('nothing to press')
  act(() => {
    target.onPress?.()
  })
}
const pressPoster = () => press(p => !!p.onLongPress)
const lastPlayer = () => mockPlayers.at(-1)

afterEach(() => {
  cleanup()
  mockPressables = []
  mockViews = []
  mockPlayers = []
  mockPlayerReleased = false
  mockMountedVideoViews = 0
  mockVideoViewProps = undefined
})

test('the poster plays the video inline, once', () => {
  renderVideo()

  pressPoster()

  const player = lastPlayer()!
  expect(player.play).toHaveBeenCalledTimes(1)
  expect(player.loop).toBe(false)
  act(() => {
    player.emit('playToEnd')
  })
  expect(player.replay).not.toHaveBeenCalled()
  expect(player.play).toHaveBeenCalledTimes(1)
})

// Fullscreen is the player's own control, as on desktop: nothing of ours sits over the video.
test('the playing video offers its own fullscreen control', () => {
  renderVideo()
  const poster = mockPressables.findLast(p => !!p.onLongPress)!
  // only what the playing video renders
  mockPressables = []
  act(() => {
    poster.onPress?.()
  })

  expect(mockMountedVideoViews).toBe(1)
  expect(mockVideoViewProps?.fullscreenOptions?.enable).not.toBe(false)
  expect(mockPressables).toEqual([])
})

// The native player drops its fullscreen button when it is too short and its play button when it is
// too narrow, so such a video is letterboxed into a bigger box; one already big enough keeps its shape.
test('a wide or thin video plays letterboxed in a box big enough for the player controls', () => {
  renderVideo({...message, previewHeight: 1080, previewWidth: 2560})
  pressPoster()
  expect(mockVideoViewProps?.contentFit).toBe('contain')
  expect(mockVideoViewProps?.style?.height).toBe(180)
  cleanup()

  renderVideo({...message, previewHeight: 2602, previewWidth: 1000})
  pressPoster()
  expect(mockVideoViewProps?.contentFit).toBe('contain')
  expect(mockVideoViewProps?.style?.width).toBe(130)
  expect(mockVideoViewProps?.style?.height).toBe(320)
  cleanup()

  renderVideo({...message, previewHeight: 1080, previewWidth: 1920})
  pressPoster()
  expect(mockVideoViewProps?.contentFit).toBe('cover')
  expect(mockVideoViewProps?.style?.height).toBe(187)
})

// The poster sits where the player will: centered when the title makes the attachment wider.
test('a letterboxed poster is centered like the player that replaces it', () => {
  renderVideo({...message, previewHeight: 2602, previewWidth: 1000})
  const flat = (style: unknown): Record<string, unknown> =>
    Array.isArray(style) ? Object.assign({}, ...style.map(flat)) : ((style as Record<string, unknown> | null) ?? {})
  const posterBox = mockViews.map(v => flat(v.style)).findLast(s => s['width'] === 130 && s['height'] === 320)
  expect(posterBox?.['alignSelf']).toBe('center')

  pressPoster()
  expect(mockVideoViewProps?.style).toMatchObject({alignSelf: 'center'})
})

test('a player released under a frozen screen does not throw from its setup', () => {
  mockPlayerReleased = true
  renderVideo()
  expect(() => pressPoster()).not.toThrow()
})

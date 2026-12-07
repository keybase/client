/** @jest-environment jsdom */
/// <reference types="jest" />
import * as T from '@/constants/types'
import {cleanup, render} from '@testing-library/react'
import EmojiPicker from './index'

afterEach(cleanup)

// a team's custom emoji: their matches are not capped like the stock ones
const customEmojiGroups: Array<T.RPCChat.EmojiGroup> = [
  {
    emojis: Array.from({length: 200}, (_, i) => ({
      alias: `custom${i}`,
      creationInfo: undefined,
      isAlias: false,
      isBig: false,
      isCrossTeam: false,
      isReacji: false,
      noAnimSource: {str: '', typ: T.RPCChat.EmojiLoadSourceTyp.str},
      remoteSource: {
        stockalias: {text: ':smile:', time: 0, username: 'testuser'},
        typ: T.RPCChat.EmojiRemoteSourceTyp.stockalias,
      },
      source: {str: ':smile:', typ: T.RPCChat.EmojiLoadSourceTyp.str},
      teamname: 'testteam',
    })),
    name: 'testteam',
  },
]

test('search results that outgrow the picker scroll', () => {
  const {container} = render(
    <EmojiPicker
      addEmoji={() => {}}
      topReacjis={[]}
      filter="custom"
      hideFrequentEmoji={false}
      onChoose={() => {}}
      customEmojiGroups={customEmojiGroups}
      width={336}
    />
  )
  const results = container.querySelectorAll('.emoji-picker-emoji-box')
  expect(results.length).toBeGreaterThan(200)
  const scroller = results[0]?.closest<HTMLElement>('[style*="overflow: auto"]')
  expect(scroller).toBeTruthy()
  expect(scroller?.contains(results[results.length - 1] ?? null)).toBe(true)
})

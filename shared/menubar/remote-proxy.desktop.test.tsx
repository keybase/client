/** @jest-environment jsdom */
/// <reference types="jest" />
import * as Meta from '@/constants/chat/meta'
import * as T from '@/constants/types'
import {act, cleanup, render, screen} from '@testing-library/react'
import {resetAllStores} from '@/util/zustand'
import {useCurrentUserState} from '@/stores/current-user'
import {useConfigState} from '@/stores/config'
import {useDarkModeState} from '@/stores/darkmode'
import {metasReceived, participantInfoReceived} from '@/chat/inbox/metadata'
import {syncInboxBadgeState} from '@/chat/inbox/badge-state'
import {updateInboxTyping} from '@/chat/inbox/typing-state'
import {useInboxLayoutState} from '@/chat/inbox/layout-state'
import {getInboxRowSmall} from '@/chat/inbox/rows-state'
import {SmallTeamRow} from '@/chat/inbox/row/small-team/row'
import {formatTimeForConversationList} from '@/util/timestamp'
import {getWidgetConversationSnapshot} from './remote-proxy.desktop'

const smallID = T.Chat.conversationIDToKey(new Uint8Array([1, 1, 1, 1]))
const bigID = T.Chat.conversationIDToKey(new Uint8Array([2, 2, 2, 2]))
const noMetaID = T.Chat.conversationIDToKey(new Uint8Array([3, 3, 3, 3]))

beforeEach(() => {
  useCurrentUserState.getState().dispatch.setBootstrap({
    deviceID: 'device-id',
    deviceName: 'device-name',
    uid: 'uid',
    username: 'testuser',
  })
})

afterEach(() => {
  cleanup()
  resetAllStores()
})

const loadStores = () => {
  act(() => {
    updateInboxTyping([
      {
        convID: T.Chat.keyToConversationID(smallID),
        typers: [{deviceID: 'device-id', uid: 'uid', username: 'testuser-mac'}],
      },
    ] as ReadonlyArray<T.RPCChat.ConvTypingUpdate>)
    syncInboxBadgeState({
      conversations: [{badgeCount: 1, convID: T.Chat.keyToConversationID(smallID), unreadMessages: 1}],
    } as unknown as T.RPCGen.BadgeState)
    metasReceived([
      {
        ...Meta.makeConversationMeta(),
        conversationIDKey: smallID,
        snippetDecorated: 'hi there',
        teamType: 'adhoc',
        timestamp: 1000,
        tlfname: 'testuser,testuser-mac,testuser-two',
        trustedState: 'trusted',
      },
      {
        ...Meta.makeConversationMeta(),
        channelname: 'random',
        conversationIDKey: bigID,
        snippetDecorated: 'channel news',
        teamType: 'big',
        teamname: 'bigteam',
        timestamp: 2000,
        tlfname: 'bigteam',
        trustedState: 'trusted',
      },
    ])
    participantInfoReceived(bigID, {
      all: ['testuser', 'testuser-mac', 'testuser-two'],
      contactName: new Map(),
      name: ['testuser', 'testuser-mac', 'testuser-two'],
    })
    participantInfoReceived(smallID, {
      all: ['testuser', 'testuser-mac', 'testuser-two'],
      contactName: new Map(),
      name: ['testuser', 'testuser-mac', 'testuser-two'],
    })
    useInboxLayoutState.getState().dispatch.updateLayout(
      JSON.stringify({
        bigTeams: null,
        smallTeams: [
          {
            convID: T.Chat.conversationIDKeyToString(smallID),
            draft: '',
            isMuted: false,
            isPinned: true,
            isTeam: false,
            lastSendTime: 0,
            name: 'testuser-mac,testuser-two',
            snippet: 'hi there',
            snippetDecoration: T.RPCChat.SnippetDecoration.none,
            time: 1000,
          },
        ],
        totalSmallTeams: 1,
      })
    )
  })
}

test("the widget's rows are the inbox's small rows; a big team channel keeps its channel", () => {
  loadStores()
  const rows = getWidgetConversationSnapshot([{convID: smallID}, {convID: bigID}, {convID: noMetaID}])

  const {badgeCount: _sb, trustedState: _st, unreadCount: _su, ...smallRow} = getInboxRowSmall(smallID)
  const {badgeCount: _bb, trustedState: _bt, unreadCount: _bu, ...bigRow} = getInboxRowSmall(bigID)
  expect(rows).toEqual([
    {conversationIDKey: smallID, isPinned: true, row: smallRow},
    // a team row draws no participants, so none are sent
    {channelname: 'random', conversationIDKey: bigID, isPinned: false, row: {...bigRow, participants: []}},
  ])
  // the widget doesn't show typing
  expect(smallRow).toMatchObject({
    hasBadge: true,
    hasUnread: true,
    participants: ['testuser-mac', 'testuser-two'],
    typingSnippet: '',
  })
  expect(bigRow.teamDisplayName).toBe('bigteam')
  expect(bigRow.participants.length).toBeGreaterThan(0)
})

test('a widget row draws team#channel, keeps its timestamp on hover and its text takes no clicks', () => {
  loadStores()
  const [, big] = getWidgetConversationSnapshot([{convID: smallID}, {convID: bigID}])
  const {container} = render(
    <SmallTeamRow row={big!.row} channelname={big!.channelname} isPinned={false} isSelected={false} textClickThrough={true} />
  )

  expect(screen.getByText('bigteam#random')).toBeTruthy()
  expect(screen.getByText(formatTimeForConversationList(2000))).toBeTruthy()
  expect(container.querySelector('.conversation-timestamp')).toBeNull()
  expect(container.querySelector('.conversation-gear')).toBeNull()
  // Box2 draws pointerEvents="none" as this class (box.css)
  const clickThrough = screen.getByText('channel news').closest('.box2_pointerEvents_none')
  expect(clickThrough?.contains(screen.getByText('bigteam#random'))).toBe(true)
})

test("a widget row's avatars take the theme the main window sends, not the widget window's own", () => {
  loadStores()
  act(() => {
    useConfigState.getState().dispatch.setHTTPSrvInfo('127.0.0.1:1234', 'token')
    useDarkModeState.getState().dispatch.setSystemDarkMode(true)
  })
  const [, big] = getWidgetConversationSnapshot([{convID: smallID}, {convID: bigID}])
  const {container} = render(<SmallTeamRow row={big!.row} isPinned={false} isSelected={false} />)

  expect(container.innerHTML).toContain('typ=team&amp;name=bigteam')
  expect(container.innerHTML).toContain('mode=dark')
})

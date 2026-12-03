/** @jest-environment jsdom */
/// <reference types="jest" />
import * as Meta from '@/constants/chat/meta'
import * as T from '@/constants/types'
import {act, cleanup, render, screen} from '@testing-library/react'
import {resetAllStores} from '@/util/zustand'
import {useCurrentUserState} from '@/stores/current-user'
import {metasReceived, participantInfoReceived} from '@/chat/inbox/metadata'
import {syncInboxBadgeState} from '@/chat/inbox/badge-state'
import {useInboxLayoutState} from '@/chat/inbox/layout-state'
import {getInboxRowSmall} from '@/chat/inbox/rows-state'
import {SmallTeamRow} from '@/chat/inbox/row/small-team/row'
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
    {channelname: 'random', conversationIDKey: bigID, isPinned: false, row: bigRow},
  ])
  expect(smallRow).toMatchObject({hasBadge: true, hasUnread: true, participants: ['testuser-mac', 'testuser-two']})
  expect(bigRow.teamDisplayName).toBe('bigteam')
})

test('a row with no gear draws team#channel and keeps its timestamp on hover', () => {
  loadStores()
  const [, big] = getWidgetConversationSnapshot([{convID: smallID}, {convID: bigID}])
  const {container} = render(<SmallTeamRow row={big!.row} channelname={big!.channelname} isPinned={false} isSelected={false} />)

  expect(screen.getByText('bigteam#random')).toBeTruthy()
  expect(container.querySelector('.conversation-timestamp')).toBeNull()
  expect(container.querySelector('.conversation-gear')).toBeNull()
})

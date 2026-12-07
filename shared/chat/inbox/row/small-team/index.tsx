import * as C from '@/constants'
import * as Chat from '@/constants/chat'
import * as Kb from '@/common-adapters'
import * as T from '@/constants/types'
import * as TestIDs from '@/tests/e2e/shared/test-ids'
import SwipeConvActions from './swipe-conv-actions'
import {BottomLineDisplay, SmallTeamRow} from './row'
import {useOpenedRowState} from '../opened-row-state'
import {useInboxRowIsPinned, useInboxRowSmall} from '@/chat/inbox/rows-state'
import TeamMenu from '@/chat/conversation/info-panel/menu'
export type Props = {
  conversationIDKey: string
  isSelected: boolean
  onSelectConversation?: () => void
}

const SmallTeam = (p: Props) => {
  const {conversationIDKey, isSelected} = p

  const row = useInboxRowSmall(conversationIDKey)
  const isPinned = useInboxRowIsPinned(conversationIDKey)
  const setOpenedRow = useOpenedRowState(s => s.dispatch.setOpenRow)

  const makePopup = (mp: Kb.Popup2Parms) => {
    const {attachTo, hidePopup} = mp
    return (
      <TeamMenu
        visible={true}
        attachTo={attachTo}
        conversationIDKey={conversationIDKey}
        onHidden={hidePopup}
        hasHeader={true}
        isSmallTeam={true}
        showPinItems={true}
      />
    )
  }
  const {showingPopup, showPopup, popup, popupAnchor} = Kb.usePopup2(makePopup)

  const onSelectConversation = isSelected
    ? undefined
    : (p.onSelectConversation ??
        (() => {
          setOpenedRow(Chat.noConversationIDKey)
          C.Router2.navigateToThread(conversationIDKey, 'inboxSmall')
        }))
  const onLongPress = isMobile
    ? () => {
        setOpenedRow(Chat.noConversationIDKey)
        showPopup()
      }
    : undefined

  return (
    <>
      {showingPopup && popup}
      <SwipeConvActions conversationIDKey={conversationIDKey} onPress={onSelectConversation} onLongPress={onLongPress}>
        <SmallTeamRow
          row={row}
          isPinned={isPinned}
          isSelected={isSelected}
          onClick={onSelectConversation}
          gear={isMobile ? undefined : {popupAnchor, showPopup}}
          testID={TestIDs.CHAT_INBOX_ROW}
        />
      </SwipeConvActions>
    </>
  )
}

// Connected BottomLine that uses ChatContext (for external consumers like selectable-small-team)
type BottomLineProps = {
  conversationIDKey: T.Chat.ConversationIDKey
  snippet?: string
  snippetDecoration?: T.RPCChat.SnippetDecoration
  backgroundColor?: string
  isSelected?: boolean
  allowBold?: boolean
}

const BottomLine = (p: BottomLineProps) => {
  const {allowBold = true, conversationIDKey, isSelected, backgroundColor} = p
  const snippet = p.snippet ?? ''
  const snippetDecoration = p.snippetDecoration ?? T.RPCChat.SnippetDecoration.none

  const row = useInboxRowSmall(conversationIDKey)
  const {hasUnread, draft: rawDraft, hasResetUsers, participantNeedToRekey, youAreReset, youNeedToRekey} = row
  const isDecryptingSnippet = !snippet && row.isDecryptingSnippet
  const draft = (!isSelected && !hasUnread && rawDraft) || ''

  return (
    <BottomLineDisplay
      snippet={snippet}
      snippetDecoration={snippetDecoration}
      backgroundColor={backgroundColor}
      isSelected={isSelected}
      allowBold={allowBold}
      hasUnread={hasUnread}
      draft={draft}
      hasResetUsers={hasResetUsers}
      youNeedToRekey={youNeedToRekey}
      youAreReset={youAreReset}
      participantNeedToRekey={participantNeedToRekey}
      isDecryptingSnippet={isDecryptingSnippet}
    />
  )
}

export {SmallTeam, BottomLine}

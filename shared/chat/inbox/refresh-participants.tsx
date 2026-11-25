import * as T from '@/constants/types'
import {useTeamChanged} from '@/teams/use-team-changed'
import logger from '@/logger'
import {getChatRpc} from '@/chat/conversation/chat-rpc'

// A membership push patches a conversation's participant list only where the service
// has one cached (CachingParticipantSource), and an unbox of an already-trusted conv is
// dropped client-side. So every action that changes who is in a conversation also asks
// for the recompute that notifies the store, as a backstop for lists the push missed.
export const refreshConversationParticipants = async (
  conversationIDKeys: ReadonlyArray<T.Chat.ConversationIDKey>
) => {
  const ids = [...new Set(conversationIDKeys)].filter(id => T.Chat.isValidConversationIDKey(id))
  await Promise.all(
    ids.map(async id => {
      try {
        await getChatRpc().refreshParticipants(id)
      } catch {
        // the mutation itself already landed; a stale list self-heals on the next refresh
        logger.info(`refreshConversationParticipants: failed for ${id}`)
      }
    })
  )
}

// Membership can also change from outside this client (someone else adds you, an admin
// kicks a member, a reset user is let back in).
export const useRefreshParticipantsOnTeamMembershipChange = (
  teamID: T.Teams.TeamID,
  conversationIDKey: T.Chat.ConversationIDKey,
  enabled = true
) => {
  useTeamChanged(
    teamID,
    kinds => {
      if (kinds.membership) {
        void refreshConversationParticipants([conversationIDKey])
      }
    },
    enabled && teamID !== T.Teams.noTeamID
  )
}

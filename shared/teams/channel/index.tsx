import * as C from '@/constants'
import * as Chat from '@/constants/chat'
import {getBotsAndParticipants} from '@/constants/chat/helpers'
import * as React from 'react'
import * as Teams from '@/constants/teams'
import * as Kb from '@/common-adapters'
import * as TestIDs from '@/tests/e2e/shared/test-ids'
import type * as T from '@/constants/types'
import {useNavigation} from '@react-navigation/native'
import {useEngineActionListener} from '@/engine/action-listener'
import {
  useAttachmentSections,
  type Item as AttachmentItem,
} from '../../chat/conversation/info-panel/attachments'
import {SelectionPopup, useAllChannelMetas, useChannelParticipants, ActivityLevelsProvider} from '../common'
import {ChannelSelectionProvider} from '../common/selection-state'
import ChannelTabs, {type TabKey} from './tabs'
import ChannelHeader from './header'
import ChannelMemberRow from './rows'
import BotRow from '../team/rows/bot-row/bot'
import SettingsList from '../../chat/conversation/info-panel/settings'
import EmptyRow from '../team/rows/empty-row'
import {LoadedTeamChannelsProvider} from '../common/use-loaded-team-channels'
import {useUsersState} from '@/stores/users'
import {LoadedTeamProvider, useLoadedTeam} from '../team/use-loaded-team'
import {unboxRows, useInboxMetadataState} from '@/chat/inbox/metadata'
import {useRefreshParticipantsOnTeamMembershipChange} from '@/chat/inbox/refresh-participants'
import {registerExternalResetter} from '@/util/zustand'
import {useBackMenuTitle} from '@/router-v2/back-menu-title'

export type OwnProps = {
  teamID: T.Teams.TeamID
  conversationIDKey: T.Chat.ConversationIDKey
  selectedTab?: TabKey
  selectedMembers?: Array<string>
}

const emptyParticipantInfo: T.Chat.ParticipantInfo = {all: [], contactName: new Map(), name: []}

const useLoadDataForChannelPage = (
  conversationIDKey: T.Chat.ConversationIDKey,
  selectedTab: TabKey,
  meta: T.Chat.ConversationMeta,
  participants: ReadonlyArray<string>
) => {
  const prevSelectedTabRef = React.useRef(selectedTab)
  const prevParticipantsRef = React.useRef(participants)
  const loadedBlockStateForConvRef = React.useRef(false)
  const getBlockState = useUsersState(s => s.dispatch.getBlockState)
  React.useEffect(() => {
    loadedBlockStateForConvRef.current = false
  }, [conversationIDKey])
  React.useEffect(() => {
    const participantsChanged =
      participants.length !== prevParticipantsRef.current.length ||
      participants.some((participant, index) => participant !== prevParticipantsRef.current[index])
    if (
      selectedTab === 'members' &&
      (!loadedBlockStateForConvRef.current || selectedTab !== prevSelectedTabRef.current || participantsChanged)
    ) {
      if (meta.conversationIDKey === 'EMPTY') {
        unboxRows([conversationIDKey])
      }
      getBlockState(participants)
      loadedBlockStateForConvRef.current = true
    }
    prevParticipantsRef.current = participants
  }, [
    getBlockState,
    selectedTab,
    conversationIDKey,
    meta.conversationIDKey,
    participants,
  ])

  React.useEffect(() => {
    prevSelectedTabRef.current = selectedTab
  }, [selectedTab])
}

// keep track during session
const lastSelectedTabs = new Map<T.Chat.ConversationIDKey, TabKey>()
const defaultTab: TabKey = 'members'

// module scope outlives sign-out; keyed by conversation, so the next user would
// inherit the previous user's tab choices
registerExternalResetter('teams-channel-index', () => {
  lastSelectedTabs.clear()
})

const useTabsState = (
  conversationIDKey: T.Chat.ConversationIDKey,
  providedTab?: TabKey
): [TabKey, (t: TabKey) => void] => {
  const defaultSelectedTab = lastSelectedTabs.get(conversationIDKey) ?? providedTab ?? defaultTab
  const [selectedTab, setSelectedTab] = React.useState<TabKey>(defaultSelectedTab)

  React.useEffect(() => {
    lastSelectedTabs.set(conversationIDKey, selectedTab)
  }, [conversationIDKey, selectedTab])

  const prevConvIDRef = React.useRef(conversationIDKey)

  React.useEffect(() => {
    if (conversationIDKey !== prevConvIDRef.current) {
      prevConvIDRef.current = conversationIDKey
      setSelectedTab(defaultSelectedTab)
    }
  }, [conversationIDKey, defaultSelectedTab])
  return [selectedTab, setSelectedTab]
}

type Item =
  | {type: 'doc'}
  | {type: 'link'}
  | {type: 'thumb'}
  | {type: 'avselector'}
  | {type: 'no-attachments'}
  | {type: 'load-more'}
  | {type: 'header-section'}
  | {type: 'headerSection'}
  | {type: 'membersLoading'}
  | {type: 'membersSection'; username: string}
  | {type: 'membersEmpty'}
  | {type: 'membersFew'}
  | {type: 'botsInThisConv'; username: string}
  | {type: 'botsInThisTeam'; username: string}
  | {type: 'settings'}
  | {type: 'headerHeader'}
  | {type: 'headerTabs'}
  | AttachmentItem

type Section = Kb.SectionType<Item>

const useNavigateAwayOnDeletedTeam = (teamID: T.Teams.TeamID) => {
  const navUpToScreen = C.Router2.navUpToScreen
  useEngineActionListener('keybase.1.NotifyTeam.teamDeleted', action => {
    if (action.payload.params.teamID === teamID) {
      navUpToScreen('teamsRoot')
    }
  })
  useEngineActionListener('keybase.1.NotifyTeam.teamExit', action => {
    if (action.payload.params.teamID === teamID) {
      navUpToScreen('teamsRoot')
    }
  })
}

const ChannelBody = (props: OwnProps) => {
  const styles = useStyles()
  const teamID = props.teamID
  const conversationIDKey = props.conversationIDKey
  const providedTab = props.selectedTab
  const navigation = useNavigation()

  const {channelMetas, channelParticipants: channelParticipantsByConv} = useAllChannelMetas(teamID)
  const meta = channelMetas.get(conversationIDKey) ?? Chat.makeConversationMeta()
  useBackMenuTitle(meta.channelname ? `#${meta.channelname}` : '')
  const {loading: loadingTeam, teamDetails, yourOperations} = useLoadedTeam(teamID)
  const teamMembers = teamDetails.members
  // Participants arrive async via ChatParticipantsInfo in useInboxMetadataState.
  const inboxParticipants = useInboxMetadataState(s => s.participants.get(conversationIDKey))
  const participantInfo = inboxParticipants ?? channelParticipantsByConv.get(conversationIDKey) ?? emptyParticipantInfo
  const {bots, participants: _participants} = getBotsAndParticipants(
    meta,
    participantInfo,
    teamMembers,
    true /* sort */
  )
  const isPreview =
    meta.membershipType === 'youArePreviewing' ||
    meta.membershipType === 'youLeft' ||
    meta.membershipType === 'notMember'
  const [selectedTab, setSelectedTab] = useTabsState(conversationIDKey, providedTab)
  const channelParticipants = useChannelParticipants(teamID, conversationIDKey, inboxParticipants)
  const generalMembersLoading = meta.channelname === 'general' && loadingTeam && teamMembers.size === 0
  const participants: ReadonlyArray<string> =
    meta.channelname === 'general' && teamMembers.size > 0 ? _participants : channelParticipants
  useLoadDataForChannelPage(conversationIDKey, selectedTab, meta, participants)
  // a kick, an add-to-team or a reset user let back in changes this channel's members
  // too, including when another client does it
  useRefreshParticipantsOnTeamMembershipChange(teamID, conversationIDKey, selectedTab === 'members')

  React.useEffect(() => {
    if (!props.selectedMembers?.length) {
      return
    }
    if (meta.channelname === 'general' && teamMembers.size === 0) {
      return
    }
    const channelParticipantsSet = new Set(participants)
    const nextSelectedMembers = props.selectedMembers.filter(username => channelParticipantsSet.has(username))
    if (nextSelectedMembers.length !== props.selectedMembers.length) {
      navigation.setParams({selectedMembers: nextSelectedMembers.length ? nextSelectedMembers : undefined})
    }
  }, [meta.channelname, navigation, participants, props.selectedMembers, teamMembers.size])

  // Make the actual sections (consider farming this out into another function or file)
  const headerSection: Section = {
    data: [{type: 'headerHeader'}, {type: 'headerTabs'}],
    renderItem: ({item}: {item: Item}) =>
      item.type === 'headerHeader' ? (
        <ChannelHeader teamID={teamID} conversationIDKey={conversationIDKey} />
      ) : item.type === 'headerTabs' ? (
        <ChannelTabs
          admin={yourOperations.manageMembers}
          selectedTab={selectedTab}
          setSelectedTab={setSelectedTab}
        />
      ) : null,
  }

  const {sections: attachmentSections} = useAttachmentSections(
    {commonSections: [], conversationIDKey},
    selectedTab === 'attachments', // load data immediately
    true // variable width
  )

  const sections: Array<Section> = [headerSection]
  switch (selectedTab) {
    case 'members': {
      sections.push({
        data: generalMembersLoading
          ? [{type: 'membersLoading'}]
          : participants.map(p => ({type: 'membersSection', username: p})),
        renderItem: ({index, item}: {index: number; item: Item}) =>
          item.type === 'membersSection' ? (
            <ChannelMemberRow
              conversationIDKey={conversationIDKey}
              teamID={teamID}
              username={item.username}
              participantInfo={participantInfo}
              firstItem={index === 0}
              isGeneral={meta.channelname === 'general'}
            />
          ) : item.type === 'membersLoading' ? (
            <Kb.ProgressIndicator type="Large" />
          ) : null,
        title: generalMembersLoading ? 'Members' : `Members (${participants.length})`,
      } as const)

      if (!generalMembersLoading && participants.length === 0) {
        sections.push({
          data: [{type: 'membersEmpty'}],
          renderItem: () => (
            <EmptyRow
              teamID={teamID}
              type="members"
              conversationIDKey={conversationIDKey}
              notChannelMember={true}
            />
          ),
        } as const)
      } else if (
        participants.length === 1 &&
        meta.membershipType !== 'notMember' &&
        meta.membershipType !== 'youLeft' &&
        meta.membershipType !== 'youArePreviewing'
      ) {
        sections.push({
          data: [{type: 'membersFew'}],
          renderItem: () => <EmptyRow teamID={teamID} type="members" conversationIDKey={conversationIDKey} />,
        } as const)
      }
      break
    }
    case 'bots': {
      const botsInTeamNotInConv = [...teamMembers.values()]
        .map(p => p.username)
        .filter(
          p =>
            Teams.userIsRoleInTeamWithInfo(teamMembers, p, 'restrictedbot') ||
            Teams.userIsRoleInTeamWithInfo(teamMembers, p, 'bot')
        )
        .filter(p => !bots.includes(p))
        .sort((l, r) => l.localeCompare(r))

      sections.push({
        data: bots.map(b => ({type: 'botsInThisConv', username: b})),
        renderItem: ({item}: {item: Item}) =>
          item.type === 'botsInThisConv' ? <BotRow teamID={teamID} username={item.username} /> : null,
        title: 'In this conversation:',
      } as const)

      sections.push({
        data: botsInTeamNotInConv.map(b => ({
          type: 'botsInThisTeam',
          username: b,
        })),
        renderItem: ({item}: {item: Item}) =>
          item.type === 'botsInThisTeam' ? <BotRow teamID={teamID} username={item.username} /> : null,
        title: 'In this team:',
      } as const)
      // TODO: consider adding featured bots here, pending getting an actual design for this tab
      break
    }
    case 'attachments':
      sections.push(...(attachmentSections as Array<Section>))
      break
    case 'settings': {
      sections.push({
        data: [{type: 'settings'}],
        renderItem: () => (
          <SettingsList isPreview={isPreview} commonSections={[]} conversationIDKey={conversationIDKey} />
        ),
      } as const)
      break
    }
    default:
  }

  return (
    <LoadedTeamChannelsProvider teamID={teamID} teamname={meta.teamname}>
      <ChannelSelectionProvider
        selectedMembers={props.selectedMembers}
        onSelectedMembersChange={selectedMembers => navigation.setParams({selectedMembers})}
      >
        <Kb.Box2 direction="vertical" fullWidth={true} fullHeight={true} flex={1} relative={true} testID={TestIDs.TEAMS_CHANNEL_PAGE}>
          <Kb.SectionList
            renderSectionHeader={({section}) =>
              section.title ? <Kb.SectionDivider label={section.title} /> : null
            }
            stickySectionHeadersEnabled={isMobile}
            sections={sections}
            contentContainerStyle={styles.listContentContainer}
          />
          <SelectionPopup
            selectedTab={selectedTab === 'members' ? 'channelMembers' : ''}
            teamID={teamID}
            conversationIDKey={conversationIDKey}
          />
        </Kb.Box2>
      </ChannelSelectionProvider>
    </LoadedTeamChannelsProvider>
  )
}

const Channel = (props: OwnProps) => {
  useNavigateAwayOnDeletedTeam(props.teamID)
  return (
    <LoadedTeamProvider teamID={props.teamID}>
      <ActivityLevelsProvider>
        <ChannelBody {...props} />
      </ActivityLevelsProvider>
    </LoadedTeamProvider>
  )
}

const useStyles = Kb.Styles.createStyleHook(
  () =>
    ({
      listContentContainer: Kb.Styles.platformStyles({
        isElectron: {
          ...Kb.Styles.globalStyles.fillAbsolute,
          ...Kb.Styles.globalStyles.flexBoxColumn,
          alignItems: 'stretch',
        },
        isMobile: {
          display: 'flex',
          flexGrow: 1,
        },
      }),
    }) as const
)

export default Channel

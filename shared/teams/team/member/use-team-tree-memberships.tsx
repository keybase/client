import * as C from '@/constants'
import * as Teams from '@/constants/teams'
import * as T from '@/constants/types'
import * as React from 'react'
import logger from '@/logger'
import {useCurrentUserState} from '@/stores/current-user'
import {forgetLoad, refreshLoad, useLoadData} from '@/query'
import {teamGone, useTeamChanged} from '@/teams/use-team-changed'

export type TeamTreeRowNotIn = {
  teamID: T.Teams.TeamID
  teamname: string
  memberCount?: number
  joinTime?: number
}
export type TeamTreeRowIn = {
  lastActivity?: number
  role: T.Teams.TeamRoleType
} & TeamTreeRowNotIn

type TeamTree = {
  errors: Array<T.RPCGen.TeamTreeMembership>
  nodesIn: Array<Omit<TeamTreeRowIn, 'lastActivity'>>
  nodesNotIn: Array<TeamTreeRowNotIn>
  teamIDs: ReadonlySet<T.Teams.TeamID>
}

type Membership = T.RPCGen.TeamTreeMembership
// the results the newest load has sent so far, shown while no load has answered
type Streamed = {key: string; rows: ReadonlyArray<Membership>; run?: object}

const emptyTree: TeamTree = {errors: [], nodesIn: [], nodesNotIn: [], teamIDs: new Set()}
const noActivity: ReadonlyMap<T.Teams.TeamID, number> = new Map()
const teamTreeLoad = 'teams.loadTeamTreeMemberships'
const byTeamName = (a: Membership, b: Membership) => (a.teamName < b.teamName ? -1 : a.teamName > b.teamName ? 1 : 0)

const toTeamTree = (memberships: ReadonlyArray<Membership> | null | undefined) => {
  const teamIDs = new Set<T.Teams.TeamID>()
  const tree: TeamTree = {errors: [], nodesIn: [], nodesNotIn: [], teamIDs}
  for (const membership of memberships ?? []) {
    if (membership.result.s === T.RPCGen.TeamTreeMembershipStatus.ok) {
      const {joinTime, memberCount, role, teamID} = membership.result.ok
      teamIDs.add(teamID)
      const row = {
        joinTime: joinTime ?? undefined,
        memberCount: memberCount ?? undefined,
        teamID,
        teamname: membership.teamName,
      }
      const type = Teams.teamRoleByEnum[role]
      if (type !== 'none') {
        tree.nodesIn.push({role: type, ...row})
      } else {
        tree.nodesNotIn.push(row)
      }
    } else if (membership.result.s === T.RPCGen.TeamTreeMembershipStatus.error) {
      tree.errors.push(membership)
    }
  }
  return tree
}

// memberCount is left out: the service sends its notices with no teamID, so they never name a team
// of the tree. A subteam made or deleted under a team of the tree comes as that team's settings.
const changesTree = (kinds: T.RPCGen.TeamChangedKinds) =>
  kinds.deleted || kinds.exited || kinds.membership || kinds.renamed || kinds.roles || kinds.settings
// A tree load polls the server for every team in it, so changes reload at most once per window,
// long enough that a team changing steadily cannot keep the page polling the whole tree
const refreshWindowMs = 10_000

export const useTeamTreeMemberships = (targetTeamID: T.Teams.TeamID, username: string) => {
  const currentUsername = useCurrentUserState(s => s.username)
  const key = `${currentUsername};${targetTeamID};${username}`
  const [activity, setActivity] = React.useState({byTeam: noActivity, key})
  const [streamed, setStreamed] = React.useState<Streamed>({key, rows: []})

  const recordActivity = React.useEffectEvent(
    (forKey: string, activityMap: {[teamID: string]: number} | null | undefined) => {
      if (forKey !== key) {
        return
      }
      setActivity(prev => {
        const byTeam = new Map(prev.key === forKey ? prev.byTeam : undefined)
        Object.entries(activityMap ?? {}).forEach(([teamID, lastActivity]) => {
          byTeam.set(teamID, lastActivity)
        })
        return {byTeam, key: forKey}
      })
    }
  )

  // each row's activity is asked for once per load: as its result streams in, or else when the
  // load answers
  const requested = React.useRef<{run?: object; teamIDs: Set<T.Teams.TeamID>}>({teamIDs: new Set()})
  // one call per team, so a team whose activity fails to load costs only that team's row
  const loadActivity = React.useEffectEvent((run: object | undefined, tree: TeamTree) => {
    if (requested.current.run !== run) {
      requested.current = {run, teamIDs: new Set()}
    }
    const forKey = key
    for (const {teamID} of tree.nodesIn) {
      if (requested.current.teamIDs.has(teamID)) {
        continue
      }
      requested.current.teamIDs.add(teamID)
      C.ignorePromise(
        T.RPCChat.localGetLastActiveAtMultiLocalRpcPromise(
          {teamIDs: [teamID], username},
          C.waitingKeyTeamsLoadTeamTreeActivity(teamID, username)
        )
          .then(activityMap => {
            recordActivity(forKey, activityMap)
            return undefined
          })
          .catch((error: unknown) => {
            logger.info(`loadTeamTreeActivity: unable to get activity for ${teamID}:${username}`, error)
          })
      )
    }
  })

  const params = {teamID: targetTeamID, username}
  const load = async (signal: AbortSignal) => {
    const run = {}
    setStreamed({key, rows: [], run})
    return T.RPCGen.teamsLoadTeamTreeMembershipsRpcListener({
      incomingCallMap: {
        'keybase.1.teamsUi.teamTreeMembershipsPartial': ({membership}) => {
          setStreamed(prev => (prev.run === run ? {...prev, rows: [...prev.rows, membership]} : prev))
        },
      },
      onSessionCreated: cancel => {
        signal.addEventListener('abort', () => cancel(), {once: true})
      },
      params,
    })
  }
  const {data, error, loadCount, loading, reload} = useLoadData(teamTreeLoad, params, load, {
    onError: error => {
      logger.warn(`Failed to load team tree memberships for ${targetTeamID}:${username}`, error)
    },
    // rows that changed while the page was hidden (its team-change listener is off then)
    reloadOnFocus: true,
    select: toTeamTree,
  })
  const streamedTree = React.useMemo(
    () => (streamed.key === key && streamed.run ? toTeamTree([...streamed.rows].sort(byTeamName)) : undefined),
    [key, streamed]
  )
  // the newest load failed: its error replaces the rows of an older one
  const tree = (error ? undefined : (data ?? streamedTree)) ?? emptyTree

  React.useEffect(() => {
    if (streamedTree) {
      loadActivity(streamed.run, streamedTree)
    }
  }, [streamed.run, streamedTree])

  const lastLoadCount = React.useRef(loadCount)
  React.useEffect(() => {
    if (lastLoadCount.current === loadCount) {
      return
    }
    lastLoadCount.current = loadCount
    if (data && !error) {
      loadActivity(streamed.run, data)
    }
  }, [data, error, loadCount, streamed.run])

  // The cache throttles these (debounce and max wait are both the window): a lone change (an edit
  // made on this page) shows at once, and the rest wait for the window to end
  const refreshSoon = () => refreshLoad(teamTreeLoad, params, refreshWindowMs, refreshWindowMs)

  const [focused, setFocused] = React.useState(true)
  const [onFocus] = React.useState(() => () => {
    setFocused(true)
    return () => setFocused(false)
  })
  C.Router2.useSafeFocusEffect(onFocus)

  const watchedTeamIDs = React.useMemo(() => new Set([targetTeamID, ...tree.teamIDs]), [targetTeamID, tree])
  useTeamChanged(
    watchedTeamIDs,
    (kinds, changedTeamID) => {
      if (changedTeamID === targetTeamID && teamGone(kinds)) {
        // the tree hangs off this team, so its rows are gone; the load says why
        forgetLoad(teamTreeLoad, params)
        reload()
      } else if (changesTree(kinds)) {
        refreshSoon()
      }
    },
    focused
  )

  const lastActivity = activity.key === key ? activity.byTeam : noActivity
  const nodesIn = React.useMemo(
    () => tree.nodesIn.map(node => ({...node, lastActivity: lastActivity.get(node.teamID)})),
    [tree, lastActivity]
  )
  return {
    errors: tree.errors,
    loadError: error ? ((error as {desc?: string}).desc ?? error.message) : undefined,
    loading,
    nodesIn,
    nodesNotIn: tree.nodesNotIn,
    reload,
  }
}

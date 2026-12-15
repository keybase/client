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
// the results the newest load has sent so far, shown while nothing has loaded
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
  // the newest load, and whether its results would show (they are hidden once anything has loaded)
  const currentRun = React.useRef<object | undefined>(undefined)
  const showStreamed = React.useRef(true)
  const load = async (signal: AbortSignal) => {
    const run = {}
    currentRun.current = run
    const rows: Array<Membership> = []
    if (showStreamed.current) {
      setStreamed({key, rows: [], run})
    }
    return T.RPCGen.teamsLoadTeamTreeMembershipsRpcListener({
      incomingCallMap: {
        'keybase.1.teamsUi.teamTreeMembershipsPartial': ({membership}) => {
          rows.push(membership)
          if (currentRun.current === run && showStreamed.current) {
            setStreamed({key, rows: [...rows], run})
          }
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
    select: toTeamTree,
  })
  const streamedTree = React.useMemo(
    () => (streamed.key === key && streamed.run ? toTeamTree([...streamed.rows].sort(byTeamName)) : undefined),
    [key, streamed]
  )
  // The newest load failed: its error replaces the rows of an older one. A retry shows no streamed
  // rows either, until it answers.
  const tree = (error ? undefined : (data ?? streamedTree)) ?? emptyTree
  React.useEffect(() => {
    showStreamed.current = !data && !error
  }, [data, error])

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
      loadActivity(currentRun.current, data)
    }
  }, [data, error, loadCount])

  // The cache throttles these (debounce and max wait are both the window): a lone change (an edit
  // made on this page) shows at once, and the rest wait for the window to end
  const refreshSoon = () => refreshLoad(teamTreeLoad, params, refreshWindowMs, refreshWindowMs)

  // While the page is hidden a change only marks the tree changed: showing it again refreshes it,
  // within the same throttle. Chat activity sends no teamChanged, so it is asked for again too. Not
  // on the focus that comes with the mount: the mount's load brings both.
  const hidden = React.useRef(false)
  const changedWhileHidden = React.useRef(false)
  const focusedBefore = React.useRef(false)
  const onShown = React.useEffectEvent(() => {
    hidden.current = false
    if (!focusedBefore.current) {
      focusedBefore.current = true
    } else if (changedWhileHidden.current) {
      changedWhileHidden.current = false
      refreshSoon()
    } else if (data && !error) {
      loadActivity({}, data)
    }
  })
  const [onFocus] = React.useState(() => () => {
    onShown()
    return () => {
      hidden.current = true
    }
  })
  C.Router2.useSafeFocusEffect(onFocus)

  const watchedTeamIDs = React.useMemo(() => new Set([targetTeamID, ...tree.teamIDs]), [targetTeamID, tree])
  useTeamChanged(watchedTeamIDs, (kinds, changedTeamID) => {
    if (changedTeamID === targetTeamID && teamGone(kinds)) {
      // the tree hangs off this team, so its rows are gone; the load says why
      forgetLoad(teamTreeLoad, params)
      reload()
    } else if (changesTree(kinds)) {
      if (hidden.current) {
        changedWhileHidden.current = true
      } else {
        refreshSoon()
      }
    }
  })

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

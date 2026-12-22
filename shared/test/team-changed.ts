// The service's keybase.1.NotifyTeam.teamChanged, for tests on the fake engine. Install the engine
// with onEngineIncoming: _onEngineIncoming so the push reaches the app's listeners.
import type * as T from '@/constants/types'
import type {FakeEngine} from './fake-engine'
import {flush} from './flush'

const noTeamChanges: T.RPCGen.TeamChangedKinds = {
  channels: false,
  deleted: false,
  exited: false,
  memberCount: false,
  memberShowcase: false,
  membership: false,
  renamed: false,
  roleMap: false,
  roles: false,
  settings: false,
}

export const pushTeamChanged = async (
  fake: FakeEngine,
  // empty for the kinds not about one team (roleMap, memberShowcase, memberCount)
  teamID: T.Teams.TeamID,
  kinds: Partial<T.RPCGen.TeamChangedKinds>
) => {
  await fake.push(
    'keybase.1.NotifyTeam.teamChanged',
    {kinds: {...noTeamChanges, ...kinds}, teamID},
    {oneway: true}
  )
  await flush()
}

/** @jest-environment jsdom */
/// <reference types="jest" />
import {afterEach, beforeEach, expect, test} from '@jest/globals'
import {act, cleanup, renderHook} from '@testing-library/react'
import * as T from '@/constants/types'
import {_onEngineIncoming} from '@/constants/init/shared'
import {useConfigState} from '@/stores/config'
import {useCurrentUserState} from '@/stores/current-user'
import {resetAllStores} from '@/util/zustand'
import {installFakeEngine, type FakeEngine} from '@/test/fake-engine'
import {flush} from '@/test/flush'
import {pushTeamChanged} from '@/test/team-changed'
import {invalidateTeamChannels, useLoadedTeamChannels} from './use-loaded-team-channels'

const teamID = 'tid1' as T.Teams.TeamID
const otherTeamID = 'tid2' as T.Teams.TeamID
const getChannels = 'chat.1.local.getTLFConversationsLocal'

let fake: FakeEngine
let channelnames: Array<string>
let teamname: string

const channelsCalls = () => fake.calls.filter(c => c.method === getChannels).length
const channelsCallNames = () =>
  fake.calls.filter(c => c.method === getChannels).map(c => (c.params as {tlfName: string}).tlfName)

beforeEach(() => {
  channelnames = ['general']
  teamname = 'testteam'
  fake = installFakeEngine({onEngineIncoming: _onEngineIncoming})
  fake.answer('keybase.1.teams.getAnnotatedTeam', () => ({
    invites: [],
    joinRequests: [],
    members: [],
    name: teamname,
    settings: {joinAs: T.RPCGen.TeamRole.reader, open: false},
    showcase: {anyMemberShowcase: false, description: '', isShowcased: false},
    tarsDisabled: false,
    transitiveSubteamsUnverified: {entries: []},
  }))
  fake.answer(getChannels, () => ({
    convs: channelnames.map((channel, i) => ({
      channel,
      convID: `0${i}`,
      headline: '',
      participants: [],
    })),
    offline: false,
  }))
  useCurrentUserState.setState({username: 'testuser'})
  useConfigState.setState({loggedIn: true})
})

afterEach(() => {
  cleanup()
  resetAllStores()
  jest.useRealTimers()
})

const channelNames = (channels: ReturnType<typeof useLoadedTeamChannels>['channels']) =>
  [...channels.values()].map(c => c.channelname).sort()

const mountChannels = async () => {
  const r = renderHook(() => useLoadedTeamChannels(teamID, 'testteam'))
  await act(async () => {
    await flush()
  })
  return r
}

// the service sends teamChanged (channels) when this device creates, deletes or renames
// a channel; a mounted list reloads on it
test('a mounted channel list reloads on a change to its team', async () => {
  const {result} = await mountChannels()
  expect(channelNames(result.current.channels)).toEqual(['general'])

  channelnames = ['general', 'new']
  await pushTeamChanged(fake, teamID, {channels: true})
  expect(channelNames(result.current.channels)).toEqual(['general', 'new'])

  const calls = channelsCalls()
  await pushTeamChanged(fake, otherTeamID, {channels: true})
  expect(channelsCalls()).toBe(calls)
})

// the create and delete screens close as the change lands, often unmounting the
// only list; the next mount must not serve the pre-change channels from the
// shared cache's stale window
test('a change while no list is mounted is picked up by the next mount', async () => {
  const first = await mountChannels()
  first.unmount()

  channelnames = ['general', 'new']
  await pushTeamChanged(fake, teamID, {channels: true})

  const {result} = await mountChannels()
  expect(channelNames(result.current.channels)).toEqual(['general', 'new'])
})

// a bulk create or delete sends a notice per channel, and the delete screen adds
// its own: the burst reloads once at its start and once after it, not per notice
test('a burst of changes to a team costs a load at its start and one after it', async () => {
  jest.useFakeTimers({doNotFake: ['nextTick', 'queueMicrotask', 'setImmediate']})
  const {result} = await mountChannels()
  const calls = channelsCalls()

  channelnames = ['general', 'a']
  await pushTeamChanged(fake, teamID, {channels: true})
  expect(channelsCalls()).toBe(calls + 1)

  for (const name of ['b', 'c', 'd']) {
    channelnames = [...channelnames, name]
    await pushTeamChanged(fake, teamID, {channels: true})
  }
  await act(async () => {
    invalidateTeamChannels(teamID)
    await flush()
  })
  expect(channelsCalls()).toBe(calls + 1)

  await act(async () => {
    jest.advanceTimersByTime(1000)
    await flush()
  })
  expect(channelsCalls()).toBe(calls + 2)
  expect(channelNames(result.current.channels)).toEqual(['a', 'b', 'c', 'd', 'general'])

  await act(async () => {
    jest.advanceTimersByTime(10_000)
    await flush()
  })
  expect(channelsCalls()).toBe(calls + 2)
})

// a member joining or leaving changes each channel's participants
test('a membership change reloads the list; other team changes do not', async () => {
  await mountChannels()
  const calls = channelsCalls()

  await pushTeamChanged(fake, teamID, {keyRotated: true, memberCount: true, renamed: true, settings: true})
  expect(channelsCalls()).toBe(calls)

  await pushTeamChanged(fake, teamID, {membership: true})
  expect(channelsCalls()).toBe(calls + 1)
})

// the list is fetched by teamname and each meta carries it
test('a rename while no list is mounted is picked up by the next mount', async () => {
  const first = await mountChannels()
  first.unmount()

  teamname = 'renamedteam'
  await pushTeamChanged(fake, teamID, {renamed: true})
  const calls = channelsCalls()

  renderHook(() => useLoadedTeamChannels(teamID, 'renamedteam'))
  await act(async () => {
    await flush()
  })
  expect(channelsCallNames().slice(calls)).toEqual(['renamedteam'])
})

// a mounted list follows its team's new name and refetches under it, not the old one
test('a mounted list refetches under the new name after a rename', async () => {
  renderHook(() => useLoadedTeamChannels(teamID))
  await act(async () => {
    await flush()
  })
  const calls = channelsCalls()
  expect(channelsCallNames()).toEqual(['testteam'])

  teamname = 'renamedteam'
  await pushTeamChanged(fake, teamID, {renamed: true})
  await act(async () => {
    await flush()
  })
  expect(channelsCallNames().slice(calls)).toEqual(['renamedteam'])
})

// a different team has a different name; that is not a rename, so its fresh list is not refetched
test('switching a mounted list to another team does not refetch that team', async () => {
  const {rerender} = renderHook(({id, name}) => useLoadedTeamChannels(id, name), {
    initialProps: {id: teamID, name: 'testteam'},
  })
  renderHook(() => useLoadedTeamChannels(otherTeamID, 'otherteam'))
  await act(async () => {
    await flush()
  })
  const calls = channelsCalls()

  rerender({id: otherTeamID, name: 'otherteam'})
  await act(async () => {
    await flush()
  })
  expect(channelsCalls()).toBe(calls)
})

test('leaving the team while no list is mounted drops the cached list', async () => {
  const first = await mountChannels()
  first.unmount()

  await pushTeamChanged(fake, teamID, {exited: true})
  const calls = channelsCalls()
  await mountChannels()
  expect(channelsCalls()).toBe(calls + 1)
})

test('leaving the team drops its channel list', async () => {
  const {result} = await mountChannels()
  expect(channelNames(result.current.channels)).toEqual(['general'])

  await pushTeamChanged(fake, otherTeamID, {exited: true})
  expect(channelNames(result.current.channels)).toEqual(['general'])

  await pushTeamChanged(fake, teamID, {exited: true})
  expect(channelNames(result.current.channels)).toEqual([])
})

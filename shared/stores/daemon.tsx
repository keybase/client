import logger from '@/logger'
import isEqual from 'lodash/isEqual'
import {ignorePromise, timeoutPromise} from '@/constants/utils'
import * as T from '@/constants/types'
import * as Z from '@/util/zustand'
import {maxHandshakeTries} from '@/constants/values'

// A bootstrap step gates the handshake: the app stays on the splash screen until every step
// resolves. Throwing fails the whole attempt (FatalHandshakeError skips the remaining retries).
// Steps are injected by initSharedSubscriptions since stores can't import the init layer.
export type BootstrapStep = () => Promise<void>

export class FatalHandshakeError extends Error {}

type Store = T.Immutable<{
  bootstrapStatus?: T.RPCGen.BootstrapStatus
  error?: Error
  handshakeFailedReason: string
  /** counts handshakes, so consumers can tell one reconnect from the next */
  handshakeGeneration: number
  handshakeRetriesLeft: number
  handshakeState: T.Config.DaemonHandshakeState
}>

const initialStore: Store = {
  bootstrapStatus: undefined,
  error: undefined,
  handshakeFailedReason: '',
  handshakeGeneration: 0,
  handshakeRetriesLeft: maxHandshakeTries,
  handshakeState: 'loading',
}

export type State = Store & {
  dispatch: {
    initBootstrapSteps: (steps: Array<BootstrapStep>) => void
    /** reads the session afresh, superseding any read in flight; for hints that it changed */
    refreshSessionFromDaemon: (reason: string) => void
    // refreshSessionFromDaemon for a caller that waits: settles once the read has applied, or failed,
    // or without applying it when a newer handshake took over meanwhile
    readSessionFromDaemon: (reason: string) => Promise<void>
    resetState: () => void
    setBootstrapStatus: (bs: T.RPCGen.BootstrapStatus) => void
    setError: (e?: Error) => void
    startHandshake: () => void
    updateUserReacjis: (userReacjis: T.RPCGen.UserReacjis) => void
    // settles once the current connection's handshake has subscribed to notifications
    whenSubscribed: () => Promise<void>
  }
}

const retryDelayMs = 1000

const subscribeNotifications = async () =>
  // prettier-ignore
  T.RPCGen.notifyCtlSetNotificationsRpcPromise({
    channels: {
      allowChatNotifySkips: true, app: true, audit: true, badges: true, chat: true, chatarchive: true,
      chatattachments: true, chatdev: false, chatemoji: false, chatemojicross: false, chatkbfsedits: false,
      deviceclone: false, ephemeral: false, favorites: false, featuredBots: false, kbfs: true, kbfsdesktop: !isMobile,
      devicehistory: true, kbfslegacy: false, kbfsrequest: false, kbfssubscription: true, keyfamily: false, notifysimplefs: true,
      paperkeys: false, pgp: true, reachability: false, runtimestats: false, saltpack: true, service: true, session: true,
      team: true, teamChanged: true, teambot: false, tracking: true, users: true, wallet: false,
    },
  })

export const useDaemonState = Z.createZustand<State>('daemon', (set, get) => {
  let bootstrapSteps: Array<BootstrapStep> = []
  // whenSubscribed's promise, and its resolve until a subscribe settles it. Only a handshake after
  // that makes a new one, so a retry or Reload keeps the one already waited on.
  let subscribed = Promise.resolve()
  let resolveSubscribed: (() => void) | undefined
  // bumped on every startHandshake (engine reconnect, splash Reload) so a stale in-flight
  // run can't write results over a newer one
  let generation = 0
  // The latest read in flight. Only the latest read's reply is applied: a read asked for later
  // reflects every session change the service had made by then.
  let inflightBootstrapStatus: Promise<void> | undefined
  let readSeq = 0

  const readBootstrapStatus = async () => {
    const gen = generation
    const seq = ++readSeq
    const f = async (): Promise<void> => {
      const bs = await T.RPCGen.configGetBootstrapStatusRpcPromise()
      logger.info(
        `[Bootstrap] loggedIn: ${bs.loggedIn ? 1 : 0} http: ${bs.httpSrvInfo ? bs.httpSrvInfo.address : 'none'}`
      )
      // a newer handshake owns the store now; don't write a potentially older status over its load
      if (gen !== generation) {
        return
      }
      if (seq !== readSeq) {
        // superseded: settle with the newer read, so a caller awaiting this one sees its status
        return inflightBootstrapStatus
      }
      if (isEqual(bs, get().bootstrapStatus)) {
        return
      }
      set(s => {
        s.bootstrapStatus = T.castDraft(bs)
      })
    }
    const p = f().finally(() => {
      if (inflightBootstrapStatus === p) {
        inflightBootstrapStatus = undefined
      }
    })
    inflightBootstrapStatus = p
    return p
  }

  const dispatch: State['dispatch'] = {
    initBootstrapSteps: steps => {
      bootstrapSteps = steps
    },
    readSessionFromDaemon: async reason => {
      logger.info(`[Bootstrap] reading the session: ${reason}`)
      try {
        await readBootstrapStatus()
      } catch (error) {
        logger.warn('[Bootstrap] reading the session failed:', error)
      }
    },
    refreshSessionFromDaemon: reason => {
      ignorePromise(get().dispatch.readSessionFromDaemon(reason))
    },
    resetState: () => {
      set(s => ({
        ...s,
        ...initialStore,
        dispatch: s.dispatch,
        // Both track the connection, not the account, and the closure counter behind the
        // generation keeps climbing across a reset: zeroing the copy here would make the live
        // connection's own in-flight work look superseded by a logout that happened under it.
        handshakeGeneration: s.handshakeGeneration,
        handshakeState: s.handshakeState,
      }))
    },
    setBootstrapStatus: bs => {
      set(s => {
        s.bootstrapStatus = T.castDraft(bs)
      })
    },
    setError: e => {
      if (e) {
        logger.error('Error (daemon):', e)
      }
      set(s => {
        s.error = e
      })
    },
    startHandshake: () => {
      const gen = ++generation
      if (!resolveSubscribed) {
        subscribed = new Promise(resolve => {
          resolveSubscribed = resolve
        })
      }
      set(s => {
        s.error = undefined
        s.handshakeFailedReason = ''
        s.handshakeGeneration = gen
        s.handshakeRetriesLeft = maxHandshakeTries
        s.handshakeState = 'loading'
      })
      const run = async () => {
        while (gen === generation) {
          try {
            // The service sends a notification only to a connection subscribed to its channel, so a
            // change between a read and the subscription would never reach us. Subscribe first, and
            // then read afresh rather than join a read already in flight.
            await subscribeNotifications()
            if (gen !== generation) {
              return
            }
            resolveSubscribed?.()
            resolveSubscribed = undefined
            await readBootstrapStatus()
            await Promise.all(bootstrapSteps.map(async step => step()))
            if (gen !== generation) {
              return
            }
            set(s => {
              s.handshakeFailedReason = ''
              s.handshakeState = 'done'
            })
            logger.info('[Bootstrap] handshake done')
            return
          } catch (error) {
            if (gen !== generation) {
              return
            }
            const fatal = error instanceof FatalHandshakeError
            logger.warn('[Bootstrap] handshake attempt failed:', error)
            set(s => {
              s.handshakeFailedReason = error instanceof Error ? error.message : String(error)
              s.handshakeRetriesLeft = fatal ? 0 : Math.max(0, s.handshakeRetriesLeft - 1)
            })
            if (get().handshakeRetriesLeft === 0) {
              set(s => {
                s.handshakeState = 'failed'
              })
              return
            }
            await timeoutPromise(retryDelayMs)
          }
        }
      }
      ignorePromise(run())
    },
    updateUserReacjis: userReacjis => {
      set(s => {
        if (s.bootstrapStatus) {
          s.bootstrapStatus.userReacjis = T.castDraft(userReacjis)
        }
      })
    },
    whenSubscribed: async () => subscribed,
  }
  return {
    ...initialStore,
    dispatch,
  }
})

import * as C from '@/constants'
import * as Constants from '@/constants/fs'
import * as React from 'react'
import * as NavTree from '@/constants/nav-tree'
import * as T from '@/constants/types'
import {useEngineActionListener} from '@/engine/action-listener'
import {useConfigState} from '@/stores/config'
import {useDaemonState} from '@/stores/daemon'
import {useRouterState} from '@/stores/router'
import {afterKbfsDaemonRpcStatusChanged, fsUserIn, fsUserOut} from './lifecycle'

type FsDaemonActions = {
  checkKbfsDaemonRpcStatus: () => void
  onlineStatusChanged: (onlineStatus: T.RPCGen.KbfsOnlineStatus) => void
}

const fsRouteNames: ReadonlyArray<string> = ['fsRoot', 'fsBrowse', 'fsFilePreview']

const emptyFsDaemonActions: FsDaemonActions = {
  checkKbfsDaemonRpcStatus: () => {},
  onlineStatusChanged: () => {},
}

const FsDaemonStatusContext = React.createContext<T.FS.KbfsDaemonStatus | undefined>(undefined)
const FsDaemonActionsContext = React.createContext<FsDaemonActions | undefined>(undefined)
const FsSubscriptionGenerationContext = React.createContext(0)

const waitForKbfsDaemon = async (
  generation: number,
  isCurrentAsyncGeneration: (generation: number) => boolean,
  kbfsDaemonStatusRef: {current: T.FS.KbfsDaemonStatus},
  kbfsDaemonRpcStatusChanged: (rpcStatus: T.FS.KbfsDaemonRpcStatus) => void,
  waitForKbfsDaemonInProgressRef: {current: boolean},
  asyncGenerationRef: {current: number}
) => {
  // Only loops while kbfs is absent. Once connected we stop; a dying kbfs is noticed by the
  // FS RPCs that start failing, which call back into checkKbfsDaemonRpcStatus.
  waitForKbfsDaemonInProgressRef.current = true
  try {
    while (isCurrentAsyncGeneration(generation)) {
      try {
        const connected = await T.RPCGen.configWaitForClientRpcPromise({
          clientType: T.RPCGen.ClientType.kbfs,
          timeout: 0, // Don't wait; just check if it's there.
        })
        if (!isCurrentAsyncGeneration(generation)) {
          return
        }
        const newStatus = connected ? T.FS.KbfsDaemonRpcStatus.Connected : T.FS.KbfsDaemonRpcStatus.Waiting
        if (kbfsDaemonStatusRef.current.rpcStatus !== newStatus) {
          kbfsDaemonRpcStatusChanged(newStatus)
        }
        if (newStatus === T.FS.KbfsDaemonRpcStatus.Connected) {
          return
        }
        try {
          await T.RPCGen.configWaitForClientRpcPromise({
            clientType: T.RPCGen.ClientType.kbfs,
            timeout: 60, // 1min. This is arbitrary since we're gonna check again anyway if we're not connected.
          })
        } catch {}
      } catch {
        return
      }
    }
  } finally {
    if (generation === asyncGenerationRef.current) {
      waitForKbfsDaemonInProgressRef.current = false
    }
  }
}

export const FsDaemonProvider = ({children}: {children: React.ReactNode}) => {
  const {installerRanCount, loggedIn, userSwitching} = useConfigState(
    C.useShallow(s => ({
      installerRanCount: s.installerRanCount,
      loggedIn: s.loggedIn,
      userSwitching: s.userSwitching,
    }))
  )
  // Re-kick the watcher when the daemon handshake (re)completes: the watch loop exits
  // if the service dies, and a new handshake means RPCs work again.
  const handshakeDone = useDaemonState(s => s.handshakeState === 'done')
  const navState = useRouterState(s => s.navState)
  const [kbfsDaemonStatus, setKbfsDaemonStatus] = React.useState<T.FS.KbfsDaemonStatus>(
    Constants.unknownKbfsDaemonStatus
  )
  const kbfsDaemonStatusRef = React.useRef(kbfsDaemonStatus)
  const previousNavStateRef = React.useRef(navState)
  const waitForKbfsDaemonInProgressRef = React.useRef(false)
  const asyncGenerationRef = React.useRef(0)
  const shouldRunBackgroundFSRPC = loggedIn && !userSwitching
  const visibleKbfsDaemonStatus = shouldRunBackgroundFSRPC
    ? kbfsDaemonStatus
    : Constants.unknownKbfsDaemonStatus
  const connected = visibleKbfsDaemonStatus.rpcStatus === T.FS.KbfsDaemonRpcStatus.Connected
  const [subscriptionGeneration, setSubscriptionGeneration] = React.useState(0)
  const [prevConnected, setPrevConnected] = React.useState(connected)
  if (connected !== prevConnected) {
    setPrevConnected(connected)
    if (!connected) setSubscriptionGeneration(g => g + 1)
  }

  React.useEffect(() => {
    kbfsDaemonStatusRef.current = kbfsDaemonStatus
  }, [kbfsDaemonStatus])

  const isCurrentAsyncGeneration = React.useEffectEvent(
    (generation: number) => generation === asyncGenerationRef.current && loggedIn && !userSwitching
  )

  const kbfsDaemonRpcStatusChanged = React.useEffectEvent((rpcStatus: T.FS.KbfsDaemonRpcStatus) => {
    setKbfsDaemonStatus(s => {
      const nextStatus = C.produce(s, draft => {
        if (rpcStatus !== T.FS.KbfsDaemonRpcStatus.Connected) {
          draft.onlineStatus = T.FS.KbfsDaemonOnlineStatus.Offline
        }
        draft.rpcStatus = rpcStatus
      })
      kbfsDaemonStatusRef.current = nextStatus
      return nextStatus
    })
    afterKbfsDaemonRpcStatusChanged()
  })

  const checkKbfsDaemonRpcStatus = React.useEffectEvent(() => {
    if (waitForKbfsDaemonInProgressRef.current || !loggedIn || userSwitching) {
      return
    }
    C.ignorePromise(
      waitForKbfsDaemon(
        asyncGenerationRef.current,
        isCurrentAsyncGeneration,
        kbfsDaemonStatusRef,
        kbfsDaemonRpcStatusChanged,
        waitForKbfsDaemonInProgressRef,
        asyncGenerationRef
      )
    )
  })

  const onlineStatusChanged = React.useEffectEvent((onlineStatus: T.RPCGen.KbfsOnlineStatus) => {
    setKbfsDaemonStatus(s => {
      const nextStatus = C.produce(s, draft => {
        switch (onlineStatus) {
          case T.RPCGen.KbfsOnlineStatus.offline:
            draft.onlineStatus = T.FS.KbfsDaemonOnlineStatus.Offline
            break
          case T.RPCGen.KbfsOnlineStatus.trying:
            draft.onlineStatus = T.FS.KbfsDaemonOnlineStatus.Trying
            break
          case T.RPCGen.KbfsOnlineStatus.online:
            draft.onlineStatus = T.FS.KbfsDaemonOnlineStatus.Online
            break
          default:
            draft.onlineStatus = T.FS.KbfsDaemonOnlineStatus.Unknown
        }
      })
      kbfsDaemonStatusRef.current = nextStatus
      return nextStatus
    })
  })

  const [actions] = React.useState<FsDaemonActions>(() => ({
    checkKbfsDaemonRpcStatus: () => checkKbfsDaemonRpcStatus(),
    onlineStatusChanged: onlineStatus => onlineStatusChanged(onlineStatus),
  }))

  // A new KBFS process has no subscriptions, even if the service saw a
  // connected client at every check. Keep the current screen mounted.
  useEngineActionListener(
    'keybase.1.NotifyFS.FSActivity',
    action => {
      const {notification} = action.payload.params
      if (
        notification.notificationType !== T.RPCGen.FSNotificationType.initialized ||
        notification.statusCode !== T.RPCGen.FSStatusCode.finish
      ) {
        return
      }
      setSubscriptionGeneration(g => g + 1)
      if (fsRouteNames.includes(NavTree.visibleScreen(navState)?.name ?? '')) {
        fsUserIn(checkKbfsDaemonRpcStatus)
      } else {
        checkKbfsDaemonRpcStatus()
      }
    },
    shouldRunBackgroundFSRPC
  )

  React.useEffect(() => {
    if (!shouldRunBackgroundFSRPC) {
      asyncGenerationRef.current++
      waitForKbfsDaemonInProgressRef.current = false
      kbfsDaemonStatusRef.current = Constants.unknownKbfsDaemonStatus
      return
    }
    checkKbfsDaemonRpcStatus()
  }, [installerRanCount, shouldRunBackgroundFSRPC, handshakeDone])

  React.useEffect(() => {
    const previousNavState = previousNavStateRef.current
    previousNavStateRef.current = navState
    if (previousNavState === navState) {
      return
    }

    const wasScreen = fsRouteNames.includes(NavTree.visibleScreen(previousNavState)?.name ?? '')
    const isScreen = fsRouteNames.includes(NavTree.visibleScreen(navState)?.name ?? '')
    if (wasScreen === isScreen) {
      return
    }
    if (wasScreen) {
      fsUserOut()
    } else {
      fsUserIn(checkKbfsDaemonRpcStatus)
    }
  }, [navState])

  return (
    <FsDaemonStatusContext value={visibleKbfsDaemonStatus}>
      <FsDaemonActionsContext value={actions}>
        <FsSubscriptionGenerationContext value={subscriptionGeneration}>
          {children}
        </FsSubscriptionGenerationContext>
      </FsDaemonActionsContext>
    </FsDaemonStatusContext>
  )
}

export const useKbfsDaemonStatus = () =>
  React.useContext(FsDaemonStatusContext) ?? Constants.unknownKbfsDaemonStatus

export const useFsDaemonActions = () => React.useContext(FsDaemonActionsContext) ?? emptyFsDaemonActions

export const useFsSubscriptionGeneration = () => React.useContext(FsSubscriptionGenerationContext)

// The connection's handshake generation once its handshake is done, else undefined. Every
// connection subscribes again and rereads: notifications sent while the link was down are lost,
// a restarted service holds no subscriptions at all, and KBFS's own status need not change.
export const useFsConnectionGeneration = () =>
  useDaemonState(s => (s.handshakeState === 'done' ? s.handshakeGeneration : undefined))

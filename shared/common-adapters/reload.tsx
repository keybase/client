import * as C from '@/constants'
// A screen we show when we have a problem loading a screen
import * as React from 'react'
import * as Styles from '@/styles'
import {Box2} from './box'
import BackButton from './back-button'
import ScrollView from './scroll-view'
import Text from './text'
import Button from './button'
import ImageIcon from './image-icon'
import type {RPCError} from '@/util/errors'
import {settingsFeedbackTab} from '@/constants/settings'
import {useConfigState} from '@/stores/config'
import {useDaemonState} from '@/stores/daemon'
import {useShellState} from '@/stores/shell'
import {NavigationContext} from '@react-navigation/core'
import type * as T from '@/constants/types'

const Kb = {
  BackButton,
  Box2,
  Button,
  ImageIcon,
  ScrollView,
  Text,
}

const autoReloadedNavigations = new WeakSet<object>()
const pendingAutoReloadNavigations = new WeakSet<object>()

// Times the OS network went from offline to online. Counted outside any screen, so one that was
// paused when it happened (covered in a stack, a hidden desktop tab) still sees it once shown.
let reconnects = 0
let watchingReconnects = false
const reconnectListeners = new Set<() => void>()
const getReconnects = () => reconnects
const subscribeReconnects = (listener: () => void) => {
  if (!watchingReconnects) {
    watchingReconnects = true
    useShellState.subscribe((s, prev) => {
      if (s.networkStatus?.online && prev.networkStatus?.online === false) {
        reconnects++
        reconnectListeners.forEach(l => l())
      }
    })
  }
  reconnectListeners.add(listener)
  return () => {
    reconnectListeners.delete(listener)
  }
}

type ReloadProps = {
  onBack?: () => void
  onFeedback: () => void
  onReload: (isRetry?: boolean) => void
  reason: string
  style?: Styles.StylesCrossPlatform
  title?: string
}

function Reload(props: ReloadProps) {
  const styles = useStyles()
  const [expanded, setExpanded] = React.useState(false)
  const {onReload, onFeedback} = props
  const toggle = () => setExpanded(e => !e)
  return (
    <Kb.Box2 direction="vertical" fullWidth={true} fullHeight={true} style={props.style}>
      {isMobile && props.onBack && (
        <Kb.Box2 direction="horizontal" fullWidth={true} alignItems="center" style={styles.header}>
          <Kb.BackButton onClick={props.onBack} />
          <Kb.Box2 direction="horizontal" centerChildren={true} flex={1}>
            {props.title && <Kb.Text type="BodyBig">{props.title}</Kb.Text>}
          </Kb.Box2>
          <Kb.Box2 direction="horizontal" style={styles.headerSide} />
        </Kb.Box2>
      )}
      <Kb.ScrollView style={styles.container}>
        <Kb.Box2 alignSelf="center"
          direction="vertical"
          centerChildren={true}
          flex={1}
          style={styles.reload}
          gap="small"
          padding="small"
        >
          <Kb.ImageIcon type="icon-illustration-zen-240-180" />
          <Kb.Text center={true} type="Header">
            {"We're having a hard time loading this page."}
          </Kb.Text>
          {expanded && (
            <Kb.Box2 direction="vertical" style={styles.detailContainer}>
              <Kb.Text type="Terminal" style={styles.details}>
                {props.reason}
              </Kb.Text>
            </Kb.Box2>
          )}
          <Kb.Text type="BodySecondaryLink" onClick={toggle}>
            {expanded ? 'Hide details' : 'Show details'}
          </Kb.Text>
          <Kb.Box2 direction="horizontal" gap="tiny">
            <Kb.Button label="Retry" mode="Secondary" onClick={() => onReload(true)} />
            <Kb.Button label="Feedback" mode="Primary" onClick={onFeedback} />
          </Kb.Box2>
        </Kb.Box2>
      </Kb.ScrollView>
    </Kb.Box2>
  )
}

export type Props = {
  children: React.ReactNode
  isWaiting: boolean
  needsReload: boolean
  onBack?: () => void
  onFeedback: () => void
  onReload: (isRetry?: boolean) => void
  reason: string
  reloadOnMount?: boolean
  style?: Styles.StylesCrossPlatform
  title?: string
}

const Reloadable = (props: Props) => {
  const {reloadOnMount, onReload, isWaiting, needsReload} = props
  const navigation = React.useContext(NavigationContext)
  // The network coming back while an error shows (e.g. a load at boot before DNS was up) retries,
  // rather than leaving the error up until the user presses Retry. The retry waits until nothing is
  // loading (that load may still fail), the screen is focused (screens sharing a waiting key all
  // show its error), and the service is usable (not mid-handshake or mid account switch).
  const reconnectCount = React.useSyncExternalStore(subscribeReconnects, getReconnects)
  const handledReconnectsRef = React.useRef(reconnectCount)
  const online = useShellState(s => s.networkStatus?.online !== false)
  const serviceReady = useDaemonState(s => s.handshakeState === 'done')
  const loggedIn = useConfigState(s => s.loggedIn)
  const userSwitching = useConfigState(s => s.userSwitching)
  const retryIfPending = React.useEffectEvent(() => {
    if (handledReconnectsRef.current === reconnectCount || isWaiting) {
      return false
    }
    if (!needsReload) {
      handledReconnectsRef.current = reconnectCount
      return false
    }
    if (!online || !serviceReady || !loggedIn || userSwitching) {
      return false
    }
    if (navigation && !navigation.isFocused()) {
      return false
    }
    handledReconnectsRef.current = reconnectCount
    // this reload also stands for this focus's auto reload
    if (navigation && reloadOnMount) {
      autoReloadedNavigations.add(navigation)
      pendingAutoReloadNavigations.delete(navigation)
    }
    onReload(true)
    return true
  })
  React.useEffect(() => {
    retryIfPending()
  }, [reconnectCount, isWaiting, needsReload, online, serviceReady, loggedIn, userSwitching])
  // pressing Retry also stands for any reconnect retry still owed
  const onRetry = (isRetry?: boolean) => {
    handledReconnectsRef.current = getReconnects()
    onReload(isRetry)
  }
  React.useEffect(() => {
    if (!navigation) {
      return
    }
    return navigation.addListener('blur', () => {
      autoReloadedNavigations.delete(navigation)
      pendingAutoReloadNavigations.delete(navigation)
    })
  }, [navigation])
  const maybeAutoReload = React.useEffectEvent(() => {
    if (!navigation || !reloadOnMount || autoReloadedNavigations.has(navigation)) {
      return
    }
    if (isWaiting) {
      pendingAutoReloadNavigations.add(navigation)
      return
    }
    autoReloadedNavigations.add(navigation)
    pendingAutoReloadNavigations.delete(navigation)
    // this reload also stands for any reconnect retry still owed
    handledReconnectsRef.current = getReconnects()
    onReload()
  })
  const [stableReload] = React.useState(() => () => {
    if (!retryIfPending()) {
      maybeAutoReload()
    }
  })
  C.Router2.useSafeFocusEffect(stableReload)
  React.useEffect(() => {
    if (!navigation || isWaiting || !pendingAutoReloadNavigations.has(navigation)) {
      return
    }
    maybeAutoReload()
  }, [isWaiting, navigation])
  if (!needsReload) {
    return <>{props.children}</>
  }
  return (
    <Reload
      onBack={props.onBack}
      onFeedback={props.onFeedback}
      onReload={onRetry}
      reason={props.reason}
      style={props.style}
    />
  )
}

const useStyles = Styles.createStyleHook(
  theme =>
    ({
      container: {
        height: '100%',
        width: '100%',
      },
      detailContainer: Styles.platformStyles({
        common: {
          backgroundColor: theme.blueDarker2,
          borderRadius: Styles.borderRadius,
        },
        isElectron: {
          padding: Styles.globalMargins.large,
          width: '75%',
        },
        isMobile: {
          padding: Styles.globalMargins.small,
          width: '100%',
        },
      }),
      details: Styles.platformStyles({
        common: {flexGrow: 1},
        isElectron: {wordBreak: 'break-all'},
      }),
      header: Styles.platformStyles({
        common: {
          ...Styles.bottomDivider(theme),
        },
        isAndroid: {height: 56},
        isIOS: {height: 44},
      }),
      headerSide: {width: 44},
      reload: {
        maxHeight: '100%',
        maxWidth: '100%',
      },
    }) as const
)

export type OwnProps = {
  children: React.ReactNode
  onBack?: () => void
  onReload: (isRetry?: boolean) => void
  reloadOnMount?: boolean
  style?: Styles.StylesCrossPlatform
  title?: string
  waitingKeys: T.Waiting.WaitingKeys
  errorFilter?: (rPCError: RPCError) => boolean
}

const ReloadContainer = (ownProps: OwnProps) => {
  let error = C.Waiting.useAnyErrors(ownProps.waitingKeys)
  const isWaiting = C.Waiting.useAnyWaiting(ownProps.waitingKeys)

  // make sure reloadable only responds to network-related errors
  error = error && C.isNetworkErr(error.code) ? error : undefined

  if (error && ownProps.errorFilter) {
    error = ownProps.errorFilter(error) ? error : undefined
  }

  const _loggedIn = useConfigState(s => s.loggedIn)

  const stateProps = {
    _loggedIn,
    needsReload: !!error,
    reason: error?.message || '',
  }

  const navigateAppend = C.Router2.navigateAppend
  const switchTab = C.Router2.switchTab
  const _onFeedback = (loggedIn: boolean) => {
    if (loggedIn) {
      switchTab(C.Tabs.settingsTab)
      navigateAppend({name: settingsFeedbackTab, params: {}})
    } else {
      navigateAppend({name: 'feedback', params: {}})
    }
  }

  const props = {
    children: ownProps.children,
    isWaiting,
    needsReload: stateProps.needsReload,
    onBack: ownProps.onBack,
    onFeedback: () => _onFeedback(_loggedIn),
    onReload: ownProps.onReload,
    reason: stateProps.reason,
    reloadOnMount: ownProps.reloadOnMount,
    style: ownProps.style,
    title: ownProps.title,
  }

  return <Reloadable {...props} />
}

export default ReloadContainer

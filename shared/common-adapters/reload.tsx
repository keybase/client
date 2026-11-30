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
  // The load state now, from the store, for checks that must not use a stale render
  readLoad: () => {isWaiting: boolean; needsReload: boolean}
  reason: string
  reloadOnMount?: boolean
  style?: Styles.StylesCrossPlatform
  title?: string
}

const Reloadable = (props: Props) => {
  const {reloadOnMount, onReload, isWaiting, needsReload, readLoad} = props
  const navigation = React.useContext(NavigationContext)
  // An error screen retries, rather than waiting for the user to press Retry, when it is shown and
  // when the network comes back while it shows (e.g. a load at boot before DNS was up). A retry owed
  // waits until nothing is loading (that load may still fail), the screen is focused (screens sharing
  // a waiting key all show its error), and the network and service are usable. These selectors only
  // trigger the checks; the checks read the stores.
  const online = useShellState(s => s.networkStatus?.online !== false)
  const serviceReady = useDaemonState(s => s.handshakeState === 'done')
  const loggedIn = useConfigState(s => s.loggedIn)
  const userSwitching = useConfigState(s => s.userSwitching)
  const retryOwedRef = React.useRef(false)
  const wasOnlineRef = React.useRef(online)
  // Reads the stores rather than this render: a screen hidden under Activity does not re-render
  // while hidden, so when it is shown again its focus runs before it catches up
  const retryIfOwed = React.useEffectEvent(() => {
    const load = readLoad()
    if (!retryOwedRef.current || load.isWaiting) {
      return
    }
    if (!load.needsReload) {
      retryOwedRef.current = false
      return
    }
    const config = useConfigState.getState()
    const isOnline = useShellState.getState().networkStatus?.online !== false
    const handshakeDone = useDaemonState.getState().handshakeState === 'done'
    if (!isOnline || !handshakeDone || !config.loggedIn || config.userSwitching) {
      return
    }
    if (navigation && !navigation.isFocused()) {
      return
    }
    retryOwedRef.current = false
    onReload(true)
  })
  React.useEffect(() => {
    const wasOnline = wasOnlineRef.current
    wasOnlineRef.current = online
    if (online && !wasOnline) {
      retryOwedRef.current = true
    }
    retryIfOwed()
  }, [online, isWaiting, needsReload, serviceReady, loggedIn, userSwitching])
  // Shown with the error up: retry instead of this focus's auto reload, never as well as it
  const retryOnFocus = React.useEffectEvent(() => {
    // the network as of now: a hidden screen catching up on it is no reconnect
    wasOnlineRef.current = useShellState.getState().networkStatus?.online !== false
    if (!readLoad().needsReload) {
      return false
    }
    retryOwedRef.current = true
    retryIfOwed()
    return true
  })
  const onRetry = (isRetry?: boolean) => {
    retryOwedRef.current = false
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
    retryOwedRef.current = false
    onReload()
  })
  const [stableReload] = React.useState(() => () => {
    if (!retryOnFocus()) {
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

// Reloadable only responds to network-related errors
const reloadError = (error: RPCError | undefined, errorFilter?: (e: RPCError) => boolean) =>
  error && C.isNetworkErr(error.code) && (!errorFilter || errorFilter(error)) ? error : undefined

const ReloadContainer = (ownProps: OwnProps) => {
  const {errorFilter, waitingKeys} = ownProps
  const error = reloadError(C.Waiting.useAnyErrors(waitingKeys), errorFilter)
  const isWaiting = C.Waiting.useAnyWaiting(waitingKeys)
  const readLoad = () => {
    const s = C.useWaitingState.getState()
    return {
      isWaiting: C.Waiting.anyWaiting(s, waitingKeys),
      needsReload: !!reloadError(C.Waiting.anyError(s, waitingKeys), errorFilter),
    }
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
    readLoad,
    reason: stateProps.reason,
    reloadOnMount: ownProps.reloadOnMount,
    style: ownProps.style,
    title: ownProps.title,
  }

  return <Reloadable {...props} />
}

export default ReloadContainer

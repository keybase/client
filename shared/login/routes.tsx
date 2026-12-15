import * as React from 'react'
import * as Kb from '@/common-adapters'
import * as C from '@/constants'
import {InfoIcon} from '@/signup/common'
import {newRoutes as provisionRoutes} from '../provision/routes-sub'
import {sharedNewRoutes as settingsRoutes} from '../settings/routes'
import {newRoutes as signupRoutes} from './signup/routes'
import {settingsFeedbackTab} from '@/constants/settings'
import {defineRouteMap} from '@/constants/types/router'
import {useConfigState} from '@/stores/config'
import {useDaemonState} from '@/stores/daemon'
import useRequestAutoInvite from '@/signup/use-request-auto-invite'
import {useRoute} from '@react-navigation/native'
import {cancelRecoverPassword, startRecoverPassword} from './recover-password/flow'

// The login route is a state multiplexer (loading / relogin / join). Only the relogin mode wants a
// header title + "Create account" action, so the desktop header reads the same state to decide.
const useShowRelogin = () => {
  const userSwitching = useConfigState(s => s.userSwitching)
  const isLoggedIn = useConfigState(s => s.loggedIn)
  const hasAccounts = useConfigState(s => s.configuredAccounts.length > 0)
  const handshakeDone = useDaemonState(s => s.handshakeState === 'done')
  const showLoading = !handshakeDone || userSwitching
  return !isLoggedIn && !showLoading && hasAccounts
}

const LoginHeaderTitle = () => (useShowRelogin() ? <Kb.Text type="Header">Log in</Kb.Text> : null)

const LoginHeaderRight = () => {
  const showRelogin = useShowRelogin()
  const requestAutoInvite = useRequestAutoInvite()
  if (!showRelogin) return null
  return (
    <Kb.Box2 alignSelf="center" direction="horizontal" style={styles.createAccount}>
      <Kb.Text type="BodyBigLink" onClick={() => requestAutoInvite('')}>
        Create account
      </Kb.Text>
    </Kb.Box2>
  )
}

// Recover-password back affordances must run the flow's back/cancel logic (not a plain pop), so they
// are wired as the React Navigation headerLeft. They read the current route's params via useRoute.
const RecoverCancelLeft = () => (
  <Kb.HeaderLeftButton autoDetectCanGoBack={true} onPress={cancelRecoverPassword} />
)
const RecoverPopLeft = () => (
  <Kb.HeaderLeftButton autoDetectCanGoBack={true} onPress={C.Router2.popStack} />
)
const RecoverRestartLeft = () => {
  const route = useRoute()
  const username =
    route.name === 'recoverPasswordExplainDevice' || route.name === 'recoverPasswordPromptResetPassword'
      ? route.params.username
      : ''
  return (
    <Kb.HeaderLeftButton
      autoDetectCanGoBack={true}
      onPress={() => startRecoverPassword({replaceRoute: true, username})}
    />
  )
}
const PromptResetAccountLeft = () => {
  const {params} = useRoute('recoverPasswordPromptResetAccount')
  const {skipPassword, username} = params
  return (
    <Kb.HeaderLeftButton
      autoDetectCanGoBack={true}
      onPress={() =>
        skipPassword
          ? startRecoverPassword({replaceRoute: true, username})
          : C.Router2.navigateUp()
      }
    />
  )
}

// iOS: the flow-aware back action as a native bar button item so its glass container
// stays stable across pushes.
const recoverBackItems = (onPress: () => void) => ({
  unstable_headerLeftItems: ({canGoBack}: {canGoBack?: boolean}) =>
    canGoBack ? [Kb.nativeBackHeaderItem(onPress)] : [],
})

// No colors here, so these don't need the theme -- which matters because
// headerRightActions is called by react-navigation as a plain function, not rendered as a
// component, so it can't reach a hook.
const styles = {
  createAccount: Kb.Styles.platformStyles({
    isElectron: {paddingRight: Kb.Styles.globalMargins.small},
  }),
  questionBox: Kb.Styles.padding(Kb.Styles.globalMargins.tiny, Kb.Styles.globalMargins.tiny, 0),
} as const

const headerRightActions = () => (
  <Kb.Box2 alignSelf="center" direction="horizontal" style={styles.questionBox}>
    <InfoIcon />
  </Kb.Box2>
)

const recoverPasswordGetOptions = {
  headerBottomStyle: {height: undefined},
  headerRightActions,
  title: 'Recover password',
}

export const newRoutes = defineRouteMap({
  feedback: settingsRoutes[settingsFeedbackTab],
  login: {
    // iOS keeps an empty bar visible instead of hiding the header. Unhiding a hidden bar during a
    // push makes iOS slide the whole UINavigationBar in from the right as its own animated
    // plane, desynced from the screen slide (RNS issue #3773) — pushing "Create account" from
    // here juddered and flashed the target screen. A visible bar on both sides turns it into a
    // coordinated bar-content transition. Android has no such slide, so it shows no empty bar.
    getOptions: isIOS
      ? {headerShown: true, title: ''}
      : isAndroid
        ? {headerShown: false}
        : {
            headerLeft: () => null,
            headerRightActions: () => <LoginHeaderRight />,
            headerTitle: () => <LoginHeaderTitle />,
          },
    screen: React.lazy(async () => import('.')),
  },
  recoverPasswordDeviceSelector: {
    getOptions: {
      // a native swipe cannot be turned into the flow's answer (useCancelRecoverPasswordOnLeave)
      gestureEnabled: false,
      ...(isIOS ? recoverBackItems(cancelRecoverPassword) : {headerLeft: () => <RecoverCancelLeft />}),
      title: 'Recover password',
    },
    screen: React.lazy(async () => import('./recover-password/device-selector')),
  },
  recoverPasswordError: {
    getOptions: {
      gestureEnabled: false,
      ...(isIOS ? recoverBackItems(C.Router2.popStack) : {headerLeft: () => <RecoverPopLeft />}),
      headerRightActions,
      title: 'Recover password',
    },
    screen: React.lazy(async () => import('./recover-password/error')),
  },
  recoverPasswordExplainDevice: {
    getOptions: (p: {route: {params: {username: string}}}) => ({
      ...recoverPasswordGetOptions,
      ...(isIOS
        ? recoverBackItems(() =>
            startRecoverPassword({replaceRoute: true, username: p.route.params.username})
          )
        : {headerLeft: () => <RecoverRestartLeft />}),
    }),
    screen: React.lazy(async () => import('./recover-password/explain-device')),
  },
  recoverPasswordPaperKey: {
    getOptions: {
      ...recoverPasswordGetOptions,
      // a native swipe cannot be turned into the flow's answer (useCancelRecoverPasswordOnLeave)
      gestureEnabled: false,
      ...(isIOS ? recoverBackItems(cancelRecoverPassword) : {headerLeft: () => <RecoverCancelLeft />}),
    },
    screen: React.lazy(async () => import('./recover-password/paper-key')),
  },
  // Go asks these once the paper key has logged it in; the run keeps them in the logged-out screens.
  // Taking the PGP warning away declines it; taking set-password away cancels it, an input-canceled
  // error (use-cancel-on-leave).
  recoverPasswordPgpWarning: {
    getOptions: {...recoverPasswordGetOptions, gestureEnabled: false},
    screen: React.lazy(async () => import('./recover-password/pgp-warning')),
  },
  recoverPasswordPromptResetAccount: {
    getOptions: (p: {route: {params: {skipPassword: boolean; username: string}}}) => ({
      ...recoverPasswordGetOptions,
      ...(isIOS
        ? recoverBackItems(() =>
            p.route.params.skipPassword
              ? startRecoverPassword({replaceRoute: true, username: p.route.params.username})
              : C.Router2.navigateUp()
          )
        : {headerLeft: () => <PromptResetAccountLeft />}),
    }),
    screen: React.lazy(async () => import('./recover-password/prompt-reset-account')),
  },
  recoverPasswordPromptResetPassword: {
    getOptions: (p: {route: {params: {username: string}}}) => ({
      ...recoverPasswordGetOptions,
      gestureEnabled: false,
      ...(isIOS
        ? recoverBackItems(() =>
            startRecoverPassword({replaceRoute: true, username: p.route.params.username})
          )
        : {headerLeft: () => <RecoverRestartLeft />}),
    }),
    screen: React.lazy(async () => import('./recover-password/prompt-reset-password')),
  },
  recoverPasswordSetPassword: {
    getOptions: {...recoverPasswordGetOptions, gestureEnabled: false, title: 'Set password'},
    screen: React.lazy(async () => import('./recover-password/password')),
  },
  resetConfirm: {
    getOptions: {gestureEnabled: false, title: 'Account reset'},
    screen: React.lazy(async () => import('./reset/confirm')),
  },
  resetEnterPassword: {
    getOptions: {title: 'Account reset'},
    screen: React.lazy(async () => import('./reset/password-enter')),
  },
  resetKnowPassword: {
    getOptions: {title: 'Account reset'},
    screen: React.lazy(async () => import('./reset/password-known')),
  },
  resetWaiting: C.makeScreen(React.lazy(async () => import('./reset/waiting')), {
    getOptions: {headerLeft: () => null, title: 'Account reset'},
  }),
  ...provisionRoutes,
  ...signupRoutes,
})
export const newModalRoutes = defineRouteMap({
  proxySettingsModal: {
    getOptions: {title: 'Proxy settings'},
    screen: React.lazy(async () => import('../settings/proxy')),
  },
  recoverPasswordErrorModal: {
    getOptions: {gestureEnabled: false, title: 'Error'},
    screen: React.lazy(async () => import('./recover-password/error-modal')),
  },
})

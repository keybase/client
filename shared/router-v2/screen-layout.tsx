import * as Kb from '@/common-adapters'
import * as React from 'react'
import {isTablet} from '@/constants/platform'
import {ModalWrapper} from './screen-layout-modal'
import {SafeAreaProvider, initialWindowMetrics, useSafeAreaInsets} from 'react-native-safe-area-context'
import {HeaderHeightContext} from '@react-navigation/elements'
import {useKeyboardState} from 'react-native-keyboard-controller'
import type {GetOptions, GetOptionsParams, GetOptionsRet} from '@/constants/types/router'
import {SafeAreaView as RNScreensSafeAreaView} from 'react-native-screens/experimental'
import {useWindowDimensions, type LayoutChangeEvent} from 'react-native'
import * as TestIDs from '@/tests/e2e/shared/test-ids'
import {previousRouteIsModal} from '@/constants/nav-tree'
import {ScreenSidePaddingContext} from './screen-side-padding'

type LayoutProps = {
  children: React.ReactNode
  // the live options React Navigation resolved for this route: getOptions, the navigator's
  // screenOptions and anything the screen set with navigation.setOptions
  options?: GetOptionsRet
  route: GetOptionsParams['route']
  navigation: GetOptionsParams['navigation']
}

// Native-only wrapper components

// Wraps both tab-root and pushed stack screens. Android targets SDK 35+ which enforces
// edge-to-edge, so content draws under the system nav bar unless we apply the bottom
// inset ourselves.
// iOS reserves side strips on the iPhone Duo (its status column, and in Split View the column of
// header buttons). The screen is padded clear of them, so nothing inside has to know about them;
// a route whose safeAreaEdges leaves out the sides (full-bleed media) runs under them instead.
// Only the screen's own safe area includes the header column (the root provider's window insets
// report 0 for it), so an invisible RNScreens SafeAreaView is measured for them. Every screen keeps
// both strips: a screen pushed above the tabs still has Split View's left column, drawn over it with
// its back button.
const androidEdges = {bottom: true} as const
const probeEdges = {left: true, right: true} as const
type LayoutEvent = {nativeEvent: {layout: {width: number; x: number}}}
const ScreenWrapper = ({children, padSides}: {children: React.ReactNode; padSides: boolean}) => {
  const styles = useStyles()
  // the two measurements live in refs: a screen re-renders only when its strips change, which on a
  // screen with none is never
  const screenWidth = React.useRef(0)
  const probe = React.useRef({width: 0, x: 0})
  const [sideInsets, setSideInsets] = React.useState({paddingLeft: 0, paddingRight: 0})
  if (isAndroid) {
    return (
      <RNScreensSafeAreaView edges={androidEdges} style={styles.tabScreen}>
        {children}
      </RNScreensSafeAreaView>
    )
  }
  if (!padSides) {
    return (
      <Kb.Box2 direction="vertical" fullWidth={true} style={styles.tabScreen}>
        {children}
      </Kb.Box2>
    )
  }
  const update = () => {
    const {width, x} = probe.current
    if (screenWidth.current <= 0 || width <= 0) return
    const paddingLeft = x
    const paddingRight = Math.max(0, screenWidth.current - x - width)
    setSideInsets(was =>
      was.paddingLeft === paddingLeft && was.paddingRight === paddingRight ? was : {paddingLeft, paddingRight}
    )
  }
  const onScreenLayout = (e: LayoutEvent) => {
    screenWidth.current = e.nativeEvent.layout.width
    update()
  }
  const onProbeLayout = (e: LayoutEvent) => {
    const {width, x} = e.nativeEvent.layout
    probe.current = {width, x}
    update()
  }
  return (
    <Kb.Box2
      direction="vertical"
      fullWidth={true}
      style={Kb.Styles.collapseStyles([styles.tabScreen, sideInsets])}
      onLayout={onScreenLayout}
    >
      {/* absolute with left/right 0, so it spans the box's padding too: the padding never feeds back
          into what it measures */}
      <RNScreensSafeAreaView
        edges={probeEdges}
        pointerEvents="none"
        style={styles.insetProbe}
        onLayout={onProbeLayout}
      />
      <ScreenSidePaddingContext value={sideInsets}>{children}</ScreenSidePaddingContext>
    </Kb.Box2>
  )
}

// Logged-out stack screens (login/provision/signup) own a React Navigation native header,
// so the header handles the top inset and supplies KeyboardAvoidingView2's vertical offset.
// We only need the bottom inset (keep buttons clear of the home indicator) plus keyboard
// avoidance. Do NOT route these through the modal layout below: its modalOffset and full-edge
// SafeAreaView are modal-only and leave a white gap above the keyboard here.
//
// Apply safe-area insets as padding, reading them from the ROOT SafeAreaProvider. Do NOT nest a new
// SafeAreaProvider here (or use the experimental RNScreensSafeAreaView): inside a react-native-screens
// scene a nested provider re-measures insets to ~0, so no padding lands and bottom buttons fall under
// the home indicator / off screen. When the screen has a native header it already owns the top inset
// (headerHeight > 0); when it doesn't (e.g. login, headerShown:false) we apply the top inset ourselves
// so content clears the status bar / notch. While the keyboard is up it covers the home indicator and
// KeyboardAvoidingView2 lifts content above it, so the bottom inset must collapse to 0 or it stacks as
// a dead gap between the content and the keyboard.
const LoggedOutScreenWrapper = ({children}: {children: React.ReactNode}) => {
  const styles = useStyles()
  const insets = useSafeAreaInsets()
  const headerHeight = React.useContext(HeaderHeightContext) ?? 0
  const keyboardVisible = useKeyboardState(s => s.isVisible)
  return (
    <Kb.KeyboardAvoidingView2>
      <Kb.Box2
        direction="vertical"
        fullWidth={true}
        style={Kb.Styles.collapseStyles([
          styles.tabScreen,
          styles.loggedOutBackground,
          {
            paddingBottom: keyboardVisible ? 0 : insets.bottom,
            paddingLeft: insets.left,
            paddingRight: insets.right,
            paddingTop: headerHeight > 0 ? 0 : insets.top,
          },
        ])}
      >
        {children}
      </Kb.Box2>
    </Kb.KeyboardAvoidingView2>
  )
}

export const desktopMakeLayout = (
  isModal: boolean,
  _isLoggedOut: boolean,
  _getOptions?: GetOptions
) => {
  return ({children, options: navigationOptions, route, navigation}: LayoutProps) => {
    let body = children

    if (isModal) {
      body = (
        <ModalWrapper
          canGoBack={previousRouteIsModal(navigation.getState(), route.key)}
          navigation={navigation}
          navigationOptions={navigationOptions}
        >
          {body}
        </ModalWrapper>
      )
    }

    body = <React.Suspense>{body}</React.Suspense>
    body = <React.StrictMode>{body}</React.StrictMode>

    return body
  }
}

const allEdges = ['top', 'right', 'bottom', 'left'] as const

// Modal screens: their own SafeAreaProvider plus keyboard avoidance. Kept as a component
// (not inlined into Layout below) because Layout runs inside the navigator's render and may
// not call hooks.
const ModalScreenWrapper = ({
  children,
  navigationOptions,
}: {
  children: React.ReactNode
  navigationOptions: GetOptionsRet
}) => {
  const styles = useStyles()
  const modalSize = navigationOptions?.modalSize ?? 'small'
  const modalBox = {size: modalSize}
  // Sides come from the window's insets, not the sheet's own safe area: in an iPhone Duo's Split
  // View the sheet's safe area also holds the column iOS keeps for header buttons, which a sheet
  // leaves empty. The window insets still clear the Duo's status column, but only where the sheet
  // reaches it: iOS centers a sheet narrower than its window (an unfolded Duo), clear of the strips.
  const windowInsets = useSafeAreaInsets()
  const {width: windowWidth} = useWindowDimensions()
  const [sheetWidth, setSheetWidth] = React.useState<number | undefined>(undefined)
  const onLayout = (e: LayoutChangeEvent) => setSheetWidth(e.nativeEvent.layout.width)
  const sheetGap = Math.max(0, (windowWidth - (sheetWidth ?? windowWidth)) / 2)
  const edges = navigationOptions?.safeAreaEdges ?? allEdges
  const verticalEdges = edges.filter(e => e === 'top' || e === 'bottom')
  const sidePadding = {
    paddingLeft: edges.includes('left') ? Math.max(0, windowInsets.left - sheetGap) : 0,
    paddingRight: edges.includes('right') ? Math.max(0, windowInsets.right - sheetGap) : 0,
  }
  return (
    <SafeAreaProvider initialMetrics={initialWindowMetrics} pointerEvents="box-none" onLayout={onLayout}>
      {/* Android's default 'height' behavior is a no-op here: it animates height plus flex:0
          onto a view whose static style is flexGrow:1 and whose child SafeAreaView forces
          flex:1, so the shrink never reaches layout and the keyboard covers the content.
          'padding' composes with those and is what iOS already uses. */}
      <Kb.KeyboardAvoidingView2
        behavior="padding"
        testID={TestIDs.MODAL_SCREEN}
        extraOffset={isIOS ? 40 : 0}
        compensateNotBeingOnBottom={isTablet}
      >
        <Kb.SafeAreaView
          edges={verticalEdges}
          style={Kb.Styles.collapseStyles([styles.keyboard, sidePadding, navigationOptions?.safeAreaStyle])}
        >
          <Kb.ModalBoxContext value={modalBox}>{children}</Kb.ModalBoxContext>
        </Kb.SafeAreaView>
      </Kb.KeyboardAvoidingView2>
    </SafeAreaProvider>
  )
}

// react-navigation calls `layout` as a plain function from inside the navigator's render
// (useDescriptors builds every descriptor eagerly), so anything here runs in
// NativeStackNavigator's hook slot. Calling a hook makes the navigator's hook count depend
// on which routes are on the stack, and pushing a screen then trips React's hook-order
// check. Render components; never call hooks.
export const nativeMakeLayout = (
  isModal: boolean,
  isLoggedOut: boolean,
  getOptions?: GetOptions
) => {
  return function Layout({children, route, navigation}: LayoutProps) {
    const navigationOptions = typeof getOptions === 'function' ? getOptions({navigation, route}) : getOptions

    const wrappedContent = <React.Suspense>{children}</React.Suspense>

    if (!isModal && !isLoggedOut) {
      const edges = navigationOptions?.safeAreaEdges
      const padSides = !edges || edges.includes('left') || edges.includes('right')
      return <ScreenWrapper padSides={padSides}>{wrappedContent}</ScreenWrapper>
    }
    if (!isModal && isLoggedOut) {
      return <LoggedOutScreenWrapper>{wrappedContent}</LoggedOutScreenWrapper>
    }

    return <ModalScreenWrapper navigationOptions={navigationOptions}>{wrappedContent}</ModalScreenWrapper>
  }
}

export const makeLayout = isMobile ? nativeMakeLayout : desktopMakeLayout

const useStyles = Kb.Styles.createStyleHook(theme => ({
  keyboard: {
    flexGrow: 1,
    maxHeight: '100%',
    position: 'relative',
  },
  loggedOutBackground: {
    backgroundColor: theme.blueGrey,
  },
  insetProbe: {
    height: 1,
    left: 0,
    position: 'absolute',
    right: 0,
    top: 0,
  },
  tabScreen: {
    flex: 1,
  },
}))

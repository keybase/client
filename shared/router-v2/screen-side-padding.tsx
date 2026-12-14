import * as React from 'react'

// The side padding ScreenWrapper gives its screen. For views drawn outside the screen (portals) that
// line up with it: the window's insets leave out an iPhone Duo's Split View header column.
export const ScreenSidePaddingContext = React.createContext({paddingLeft: 0, paddingRight: 0})

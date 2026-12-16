import * as React from 'react'
import {NavigationContext} from '@react-navigation/core'
import {cancelRecoverPassword, hasRecoverPasswordCancel} from './flow'

// Go waits on the prompt a screen shows, so the user taking it away must answer it. Only a back press,
// Android back or a native dismissal (DISMISS, from native-stack's onDismissed) is the user's: the
// flow's next screen replacing this one, or the logged-in root taking over, is not an answer.
//
// With block (the paper key and device screens, whose answer is the flow's own navigation: back to
// the device choice, or up), a back press while the flow holds a cancel is blocked and turned into
// that answer instead; with no cancel held, the back goes through as usual. Swipe-back is off on
// those screens, since a native swipe cannot be blocked.
export const useCancelRecoverPasswordOnLeave = ({block = false} = {}) => {
  // Absent outside a navigator (storybook).
  const navigation = React.useContext(NavigationContext)
  React.useEffect(() => {
    if (!navigation) return
    return navigation.addListener('beforeRemove', e => {
      const {type} = e.data.action
      const back = type === 'POP' || type === 'GO_BACK'
      if (!block) {
        if (back || type === 'DISMISS') {
          cancelRecoverPassword()
        }
      } else if (back && hasRecoverPasswordCancel()) {
        e.preventDefault()
        // Runs whichever cancel is current one tick later, once the blocked removal has settled;
        // if a new prompt replaced the handle meanwhile, that prompt is the one declined, as intended.
        setTimeout(cancelRecoverPassword, 0)
      }
    })
  }, [navigation, block])
}

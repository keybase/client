import * as React from 'react'
import {useSystemFileManagerIntegration} from './sfmi'

const RefreshDriverStatusOnMount = () => {
  const {refreshDriverStatusDesktop} = useSystemFileManagerIntegration()
  const refresh = React.useEffectEvent(refreshDriverStatusDesktop)

  React.useEffect(() => {
    refresh()
  }, [])

  return null
}

export default RefreshDriverStatusOnMount

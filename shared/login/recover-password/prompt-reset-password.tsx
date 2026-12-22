import PromptReset from './prompt-reset-shared'
import {useCancelRecoverPasswordOnLeave} from './use-cancel-on-leave'

type Props = {route: {params: {username: string}}}

const PromptResetPassword = ({route}: Props) => {
  useCancelRecoverPasswordOnLeave()
  return <PromptReset resetPassword={true} skipPassword={true} username={route.params.username} />
}

export default PromptResetPassword

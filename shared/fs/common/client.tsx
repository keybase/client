import * as T from '@/constants/types'
import {ignorePromise} from '@/constants/utils'
import {makeUUID} from '@/util/uuid'

export {makeUUID} from '@/util/uuid'

export const clientID = makeUUID()

export const makeEditID = (): T.FS.EditID => T.FS.stringToEditID(makeUUID())

export const subscribeToStatus = (
  topic: T.RPCGen.SubscriptionTopic,
  load: () => void,
  onError: (error: unknown) => void
) => {
  const params = {clientID, identifyBehavior: T.RPCGen.TLFIdentifyBehavior.fsGui, subscriptionID: makeUUID()}
  let released = false
  const subscription = T.RPCGen.SimpleFSSimpleFSSubscribeNonPathRpcPromise({
    ...params,
    deduplicateIntervalSecond: 1,
    topic,
  })
  // Read after registration so a copy started during setup cannot slip past
  // both the initial read and the first notification.
  ignorePromise(
    subscription
      .catch(error => {
        if (!released) onError(error)
      })
      .finally(() => {
        if (!released) load()
      })
  )
  return () => {
    released = true
    // Cleanup may run before KBFS has accepted the subscription.
    ignorePromise(
      subscription.then(async () => T.RPCGen.SimpleFSSimpleFSUnsubscribeRpcPromise(params)).catch(() => {})
    )
  }
}

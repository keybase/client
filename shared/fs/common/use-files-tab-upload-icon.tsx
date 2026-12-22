import * as C from '@/constants'
import * as React from 'react'
import * as T from '@/constants/types'
import {useEngineActionListener} from '@/engine/action-listener'
import {clientID as fsClientID, subscribeToStatus} from './client'
import {useFsConnectionGeneration, useFsSubscriptionGeneration, useKbfsDaemonStatus} from './daemon'
import {useFsErrorActionOrThrow} from './error-state'

export const filesTabBadgeToUploadIcon = (badge: T.RPCGen.FilesTabBadge): T.FS.UploadIcon | undefined => {
  switch (badge) {
    case T.RPCGen.FilesTabBadge.awaitingUpload:
      return T.FS.UploadIcon.AwaitingToUpload
    case T.RPCGen.FilesTabBadge.uploadingStuck:
      return T.FS.UploadIcon.UploadingStuck
    case T.RPCGen.FilesTabBadge.uploading:
      return T.FS.UploadIcon.Uploading
    case T.RPCGen.FilesTabBadge.none:
      return undefined
  }
}

const fetchUploadIcon = async (
  generation: number,
  generationRef: React.RefObject<number>,
  connectedRef: React.RefObject<boolean>,
  setUploadIcon: (icon: T.FS.UploadIcon | undefined) => void
) => {
  try {
    const badge = await T.RPCGen.SimpleFSSimpleFSGetFilesTabBadgeRpcPromise()
    if (generation === generationRef.current && connectedRef.current) {
      setUploadIcon(filesTabBadgeToUploadIcon(badge))
    }
  } catch {
    // Retry once; see HOTPOT-1226.
    try {
      const badge = await T.RPCGen.SimpleFSSimpleFSGetFilesTabBadgeRpcPromise()
      if (generation === generationRef.current && connectedRef.current) {
        setUploadIcon(filesTabBadgeToUploadIcon(badge))
      }
    } catch {}
  }
}

export const useFilesTabUploadIcon = () => {
  const connected = useKbfsDaemonStatus().rpcStatus === T.FS.KbfsDaemonRpcStatus.Connected
  const subscriptionGeneration = useFsSubscriptionGeneration()
  const connectionGeneration = useFsConnectionGeneration()
  const connectedRef = React.useRef(connected)
  const generationRef = React.useRef(0)
  const errorToActionOrThrow = useFsErrorActionOrThrow()
  const [uploadIcon, setUploadIcon] = React.useState<T.FS.UploadIcon | undefined>(undefined)
  React.useLayoutEffect(() => {
    connectedRef.current = connected
    generationRef.current++
  }, [connected, subscriptionGeneration])
  const onError = React.useEffectEvent((error: unknown) => {
    errorToActionOrThrow(error)
  })
  const loadUploadIcon = React.useEffectEvent(() => {
    if (!connectedRef.current) {
      return
    }
    const generation = ++generationRef.current
    C.ignorePromise(fetchUploadIcon(generation, generationRef, connectedRef, setUploadIcon))
  })
  const [stableLoadUploadIcon] = React.useState(() => () => {
    loadUploadIcon()
  })

  C.Router2.useSafeFocusEffect(stableLoadUploadIcon)

  React.useEffect(() => {
    if (!connected || connectionGeneration === undefined) {
      return
    }
    return subscribeToStatus(T.RPCGen.SubscriptionTopic.filesTabBadge, loadUploadIcon, onError)
  }, [connected, connectionGeneration, subscriptionGeneration])

  useEngineActionListener(
    'keybase.1.NotifyFS.FSSubscriptionNotify',
    action => {
      const {clientID, topic} = action.payload.params
      if (clientID === fsClientID && topic === T.RPCGen.SubscriptionTopic.filesTabBadge) {
        loadUploadIcon()
      }
    },
    connected
  )

  return connected ? uploadIcon : undefined
}

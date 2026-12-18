import * as C from '@/constants'
import * as React from 'react'
import * as T from '@/constants/types'
import {useEngineActionListener} from '@/engine/action-listener'
import {clientID as fsClientID} from '@/fs/common/client'
import {produce} from 'immer'
import {iosSetFilesAppEnabled} from 'react-native-kb'

export const allowedNotificationThresholds = [100 * 1024 ** 2, 1024 ** 3, 3 * 1024 ** 3, 10 * 1024 ** 3]
export const defaultNotificationThreshold = 100 * 1024 ** 2

type FilesSettings = {
  isLoading: boolean
  spaceAvailableNotificationThreshold: number
  syncOnCellular: boolean
}

const useFiles = () => {
  const [settings, setSettings] = React.useState<FilesSettings>(() => ({
    isLoading: true,
    spaceAvailableNotificationThreshold: 0,
    syncOnCellular: false,
  }))
  const readSettings = React.useCallback(async () => T.RPCGen.SimpleFSSimpleFSSettingsRpcPromise(), [])
  const loadSettings = React.useEffectEvent(async (showLoading: boolean) => {
    if (showLoading) {
      setSettings(
        produce(draft => {
          draft.isLoading = true
        })
      )
    }
    try {
      const next = await readSettings()
      setSettings({
        isLoading: false,
        spaceAvailableNotificationThreshold: next.spaceAvailableNotificationThreshold,
        syncOnCellular: next.syncOnCellular,
      })
    } catch {
      setSettings(
        produce(draft => {
          draft.isLoading = false
        })
      )
    }
  })
  React.useEffect(() => {
    let canceled = false
    const f = async () => {
      try {
        const next = await readSettings()
        if (!canceled) {
          setSettings({
            isLoading: false,
            spaceAvailableNotificationThreshold: next.spaceAvailableNotificationThreshold,
            syncOnCellular: next.syncOnCellular,
          })
        }
      } catch {
        if (!canceled) {
          setSettings(
            produce(draft => {
              draft.isLoading = false
            })
          )
        }
      }
    }
    C.ignorePromise(f())
    return () => {
      canceled = true
    }
  }, [readSettings])

  useEngineActionListener('keybase.1.NotifyFS.FSSubscriptionNotify', action => {
    const {clientID, topic} = action.payload.params
    if (clientID === fsClientID && topic === T.RPCGen.SubscriptionTopic.settings) {
      C.ignorePromise(loadSettings(true))
    }
  })

  const setSpaceAvailableNotificationThreshold = (threshold: number) => {
    const f = async () => {
      setSettings(
        produce(draft => {
          draft.isLoading = true
        })
      )
      try {
        await T.RPCGen.SimpleFSSimpleFSSetNotificationThresholdRpcPromise({threshold})
        await loadSettings(true)
      } catch {
        setSettings(
          produce(draft => {
            draft.isLoading = false
          })
        )
      }
    }
    C.ignorePromise(f())
  }
  const setSyncOnCellular = (syncOnCellular: boolean) => {
    const f = async () => {
      try {
        await T.RPCGen.SimpleFSSimpleFSSetSyncOnCellularRpcPromise(
          {syncOnCellular},
          C.waitingKeyFSSetSyncOnCellular
        )
        await loadSettings(true)
      } catch {}
    }
    C.ignorePromise(f())
  }

  const onDisableSyncNotifications = () => {
    setSpaceAvailableNotificationThreshold(0)
  }
  return {
    areSettingsLoading: settings.isLoading,
    onDisableSyncNotifications,
    onEnableSyncNotifications: () => setSpaceAvailableNotificationThreshold(defaultNotificationThreshold),
    setSpaceAvailableNotificationThreshold,
    setSyncOnCellular,
    spaceAvailableNotificationThreshold: settings.spaceAvailableNotificationThreshold,
    syncOnCellular: settings.syncOnCellular,
  }
}

// iOS: whether Keybase shows as a location in the Files app. On unless the user turned it off; native
// saves the choice and applies it. undefined until it has loaded.
export const useFilesAppSetting = () => {
  const [enabled, setEnabled] = React.useState<boolean | undefined>(undefined)
  const [saving, setSaving] = React.useState(false)
  const loadEnabled = C.useRPC(T.RPCGen.configGuiGetValueRpcPromise)

  C.useOnMountOnce(() => {
    loadEnabled(
      [{path: 'ui.iosFilesApp'}],
      result => setEnabled(result.isNull || result.b !== false),
      () => setEnabled(true)
    )
  })

  const toggle = () => {
    if (enabled === undefined || saving) return
    const next = !enabled
    const f = async () => {
      setEnabled(next)
      setSaving(true)
      try {
        await iosSetFilesAppEnabled(next)
      } catch {
        setEnabled(!next)
      }
      setSaving(false)
    }
    C.ignorePromise(f())
  }
  return {enabled, saving, toggle}
}

export default useFiles

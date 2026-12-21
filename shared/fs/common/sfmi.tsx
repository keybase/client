import * as C from '@/constants'
import * as Constants from '@/constants/fs'
import * as React from 'react'
import * as T from '@/constants/types'
import logger from '@/logger'
import {
  afterDriverDisableDesktop as afterDriverDisableInPlatform,
  afterDriverDisablingDesktop as afterDriverDisablingInPlatform,
  afterDriverEnabledDesktop as afterDriverEnabledInPlatform,
  openPathInSystemFileManagerDesktop as openPathInSystemFileManagerInPlatform,
  refreshDriverStatusDesktop as refreshDriverStatusInPlatform,
  refreshMountDirsDesktop as refreshMountDirsInPlatform,
  setSfmiBannerDismissedDesktop as setSfmiBannerDismissedInPlatform,
} from '@/util/fs-platform'
import {clientID as fsClientID} from './client'
import {useFsErrorActionOrThrow} from './error-state'
import {useFsSubscriptionGeneration, useKbfsDaemonStatus} from './daemon'
import {useEngineActionListener} from '@/engine/action-listener'
import {useShellState} from '@/stores/shell'

type SfmiState = T.FS.SystemFileManagerIntegration & {
  settingsLoaded: boolean
  sfmiBannerDismissed: boolean
}

type SfmiContextType = SfmiState & {
  driverDisable: () => void
  driverEnable: (isRetry?: boolean) => void
  refreshDriverStatusDesktop: () => void
  setSfmiBannerDismissed: (dismissed: boolean) => void
}

const makeInitialSfmiState = (): SfmiState => ({
  directMountDir: '',
  driverStatus: Constants.defaultDriverStatus,
  preferredMountDirs: [],
  settingsLoaded: false,
  sfmiBannerDismissed: false,
})

const SfmiContext = React.createContext<SfmiContextType | null>(null)
const sfmiReloadListeners = new Set<() => void>()

const notifySfmiReload = () => {
  sfmiReloadListeners.forEach(listener => {
    listener()
  })
}

const makeInitialSfmiStateWithPermissionError = (initialKextPermissionError: boolean): SfmiState => {
  const initialState = makeInitialSfmiState()
  return initialKextPermissionError && !C.isFSKitMac
    ? {
        ...initialState,
        driverStatus: {
          ...Constants.emptyDriverStatusDisabled,
          kextPermissionError: true,
        },
      }
    : initialState
}

const isConnecting = (status: T.FS.DriverStatus) =>
  status.type === T.FS.DriverStatusType.Disabled && status.isEnabling

// React Compiler can't optimize optional chaining inside the provider's try block.
const isAborted = (signal?: AbortSignal) => signal?.aborted === true

const refreshDriverStatusImpl = async (
  previousDriverStatus: T.FS.DriverStatus,
  setDriverStatus: (driverStatus: T.FS.DriverStatus) => void,
  refreshMountDirs: (driverStatus: T.FS.DriverStatus, signal?: AbortSignal) => Promise<{directMountDir: string}>,
  errorToActionOrThrow: (error: unknown, path?: T.FS.Path) => void,
  initial: boolean,
  signal?: AbortSignal
) => {
  try {
    const refreshedDriverStatus = await refreshDriverStatusInPlatform(initial ? 'initialStatus' : 'status')
    if (signal?.aborted) return
    const driverStatus =
      previousDriverStatus.type === T.FS.DriverStatusType.Disabled &&
      previousDriverStatus.kextPermissionError &&
      refreshedDriverStatus.type === T.FS.DriverStatusType.Disabled
        ? {
            ...refreshedDriverStatus,
            kextPermissionError: true,
          }
        : refreshedDriverStatus
    setDriverStatus(driverStatus)
    const {directMountDir} = await refreshMountDirs(driverStatus, signal)
    if (signal?.aborted) return
    if (
      driverStatus.type === T.FS.DriverStatusType.Enabled &&
      previousDriverStatus.type === T.FS.DriverStatusType.Disabled &&
      (!C.isFSKitMac || previousDriverStatus.isEnabling)
    ) {
      const path = T.FS.stringToPath('/keybase')
      try {
        await openPathInSystemFileManagerInPlatform(path, driverStatus, directMountDir)
      } catch (error) {
        errorToActionOrThrow(error, path)
      }
    }
  } catch (error) {
    errorToActionOrThrow(error)
  }
}

const driverEnableImpl = async (
  isRetry: boolean,
  driverKextPermissionError: () => void,
  onFSKitSettings: () => void,
  refreshDriverStatus: () => Promise<void>,
  errorToActionOrThrow: (error: unknown) => void
) => {
  try {
    const result = await afterDriverEnabledInPlatform(isRetry)
    if (result === 'fsKitSettings') {
      onFSKitSettings()
      return
    }
    if (result === 'kextPermissionError' || result === 'kextPermissionErrorRetry') {
      driverKextPermissionError()
      if (result === 'kextPermissionError') {
        C.Router2.navigateAppend({name: 'kextPermission', params: {}})
      }
      return
    }
    await refreshDriverStatus()
    if (!C.isFSKitMac) notifySfmiReload()
  } catch (error) {
    errorToActionOrThrow(error)
  }
}

export const SystemFileManagerIntegrationProvider = ({
  children,
  initialKextPermissionError = false,
}: {
  children: React.ReactNode
  initialKextPermissionError?: boolean
}) => {
  const connected = useKbfsDaemonStatus().rpcStatus === T.FS.KbfsDaemonRpcStatus.Connected
  const generation = useFsSubscriptionGeneration()
  const fsKitGeneration = C.isFSKitMac ? generation : 0
  const defaultErrorToActionOrThrow = useFsErrorActionOrThrow()
  const appFocused = useShellState(s => s.appFocused)
  const [sfmiState, setSfmiState] = React.useState(() =>
    makeInitialSfmiStateWithPermissionError(initialKextPermissionError)
  )
  const appFocusedRef = React.useRef(appFocused)
  const waitingForFSKit = React.useRef(false)
  const fsKitCheck = React.useRef<AbortController | undefined>(undefined)
  const sfmiStateRef = React.useRef(sfmiState)
  const [connection, setConnection] = React.useState({connected, fsKitGeneration})
  const [prevKextError, setPrevKextError] = React.useState(initialKextPermissionError)

  if (connected !== connection.connected || fsKitGeneration !== connection.fsKitGeneration) {
    setConnection({connected, fsKitGeneration})
    if (!connected) {
      setSfmiState(makeInitialSfmiStateWithPermissionError(initialKextPermissionError))
    } else if (C.isFSKitMac && !isConnecting(sfmiState.driverStatus)) {
      setSfmiState({...sfmiState, driverStatus: Constants.defaultDriverStatus})
    }
  }
  if (!connected && initialKextPermissionError !== prevKextError) {
    setPrevKextError(initialKextPermissionError)
    setSfmiState(makeInitialSfmiStateWithPermissionError(initialKextPermissionError))
  }

  React.useEffect(() => {
    sfmiStateRef.current = sfmiState
  }, [sfmiState])

  const loadSettings = React.useEffectEvent(() => {
    const f = async () => {
      try {
        const settings = await T.RPCGen.SimpleFSSimpleFSSettingsRpcPromise()
        setSfmiState(s =>
          C.produce(s, draft => {
            draft.settingsLoaded = true
            draft.sfmiBannerDismissed = settings.sfmiBannerDismissed
          })
        )
      } catch {}
    }
    C.ignorePromise(f())
  })

  const setDriverStatus = (driverStatus: T.FS.DriverStatus) => {
    setSfmiState(s =>
      C.produce(s, draft => {
        draft.driverStatus = T.castDraft(driverStatus)
      })
    )
  }

  const setMountDirs = (directMountDir: string, preferredMountDirs: ReadonlyArray<string>) => {
    setSfmiState(s =>
      C.produce(s, draft => {
        draft.directMountDir = directMountDir
        draft.preferredMountDirs = T.castDraft(preferredMountDirs)
      })
    )
  }

  const refreshMountDirsDesktop = React.useEffectEvent(async (driverStatus: T.FS.DriverStatus, signal?: AbortSignal) => {
    if (driverStatus.type !== T.FS.DriverStatusType.Enabled) {
      return {
        directMountDir: sfmiStateRef.current.directMountDir,
        preferredMountDirs: sfmiStateRef.current.preferredMountDirs,
      }
    }
    try {
      const {directMountDir, preferredMountDirs} = await refreshMountDirsInPlatform()
      if (!isAborted(signal)) setMountDirs(directMountDir, preferredMountDirs)
      return {directMountDir, preferredMountDirs}
    } catch (error) {
      if (!isAborted(signal)) defaultErrorToActionOrThrow(error)
      return {
        directMountDir: sfmiStateRef.current.directMountDir,
        preferredMountDirs: sfmiStateRef.current.preferredMountDirs,
      }
    }
  })

  const refreshDriverStatus = React.useEffectEvent(async (initial = false) => {
    const {driverStatus} = sfmiStateRef.current
    if (C.isFSKitMac) {
      // Setup restarts KBFS itself and checks the new mount on completion.
      if (initial && isConnecting(driverStatus)) return
      fsKitCheck.current?.abort()
      fsKitCheck.current = new AbortController()
    }
    await refreshDriverStatusImpl(
      driverStatus,
      setDriverStatus,
      refreshMountDirsDesktop,
      defaultErrorToActionOrThrow,
      initial,
      fsKitCheck.current?.signal
    )
  })

  const refreshDriverStatusDesktop = React.useEffectEvent(() => {
    // A focus check must not re-enable the button during setup.
    const {driverStatus} = sfmiStateRef.current
    if (C.isFSKitMac && (driverStatus.type === T.FS.DriverStatusType.Unknown || isConnecting(driverStatus))) return
    C.ignorePromise(refreshDriverStatus())
  })

  const reloadSfmi = React.useEffectEvent(() => {
    if (!connected) {
      return
    }
    loadSettings()
    refreshDriverStatusDesktop()
  })

  const setSfmiBannerDismissed = React.useEffectEvent((dismissed: boolean) => {
    const f = async () => {
      try {
        await setSfmiBannerDismissedInPlatform(dismissed)
        setSfmiState(s =>
          C.produce(s, draft => {
            draft.settingsLoaded = true
            draft.sfmiBannerDismissed = dismissed
          })
        )
        if (!C.isFSKitMac) notifySfmiReload()
      } catch (error) {
        defaultErrorToActionOrThrow(error)
      }
    }
    C.ignorePromise(f())
  })

  const driverDisabling = React.useEffectEvent(() => {
    setSfmiState(s =>
      C.produce(s, draft => {
        if (draft.driverStatus.type === T.FS.DriverStatusType.Enabled) {
          draft.driverStatus.isDisabling = true
        }
      })
    )
    const f = async () => {
      await afterDriverDisablingInPlatform(sfmiStateRef.current.driverStatus)
      await refreshDriverStatus()
      notifySfmiReload()
    }
    C.ignorePromise(f())
  })

  const driverKextPermissionError = React.useEffectEvent(() => {
    setSfmiState(s =>
      C.produce(s, draft => {
        if (draft.driverStatus.type === T.FS.DriverStatusType.Disabled) {
          draft.driverStatus.kextPermissionError = true
          draft.driverStatus.isEnabling = false
        }
      })
    )
  })

  const driverDisable = React.useEffectEvent(() => {
    const f = async () => {
      if (!C.isFSKitMac) setSfmiBannerDismissed(false)
      const result = await afterDriverDisableInPlatform(sfmiStateRef.current.driverStatus)
      if (result === 'disabling') {
        driverDisabling()
      } else if (result === 'refresh') {
        await refreshDriverStatus()
        notifySfmiReload()
      }
    }
    C.ignorePromise(f())
  })

  const driverEnable = React.useEffectEvent((isRetry?: boolean) => {
    const {driverStatus, sfmiBannerDismissed} = sfmiStateRef.current
    if (C.isFSKitMac && isConnecting(driverStatus)) return
    fsKitCheck.current?.abort()
    const f = async () => {
      setSfmiState(s =>
        C.produce(s, draft => {
          if (draft.driverStatus.type === T.FS.DriverStatusType.Disabled) {
            draft.driverStatus.isEnabling = true
          }
        })
      )
      if (!C.isFSKitMac || sfmiBannerDismissed) setSfmiBannerDismissed(false)
      await driverEnableImpl(
        !!isRetry,
        driverKextPermissionError,
        () => {
          waitingForFSKit.current = true
          setDriverStatus({...Constants.emptyDriverStatusDisabled, fsKit: T.RPCGen.FSKitStatus.disabled})
        },
        refreshDriverStatus,
        error => {
          if (!C.isFSKitMac) return defaultErrorToActionOrThrow(error)
          logger.warn('Failed to set up KeybaseFS', error)
          setSfmiState(s =>
            C.produce(s, draft => {
              if (draft.driverStatus.type === T.FS.DriverStatusType.Disabled) {
                draft.driverStatus.isEnabling = false
                draft.driverStatus.fsKit = 'error'
              }
            })
          )
        }
      )
    }
    C.ignorePromise(f())
  })

  React.useEffect(() => {
    if (!connected) {
      waitingForFSKit.current = false
      return
    }
    loadSettings()
    C.ignorePromise(refreshDriverStatus(C.isFSKitMac))
  }, [connected, fsKitGeneration])

  React.useEffect(() => () => fsKitCheck.current?.abort(), [connected])

  React.useEffect(() => {
    const wasFocused = appFocusedRef.current
    appFocusedRef.current = appFocused
    if (wasFocused || !appFocused) {
      return
    }
    const {driverStatus} = sfmiStateRef.current
    if (C.isFSKitMac) {
      if (!connected) return
      if (waitingForFSKit.current) {
        waitingForFSKit.current = false
        driverEnable(true)
      } else {
        refreshDriverStatusDesktop()
      }
      return
    }
    if (
      driverStatus.type === T.FS.DriverStatusType.Disabled &&
      driverStatus.kextPermissionError
    ) {
      driverEnable(true)
    }
  }, [appFocused, connected])

  React.useEffect(() => {
    const listener = () => {
      reloadSfmi()
    }
    sfmiReloadListeners.add(listener)
    return () => {
      sfmiReloadListeners.delete(listener)
    }
  }, [])

  useEngineActionListener(
    'keybase.1.NotifyFS.FSSubscriptionNotify',
    action => {
      const {clientID, topic} = action.payload.params
      if (clientID === fsClientID && topic === T.RPCGen.SubscriptionTopic.settings) {
        loadSettings()
      }
    },
    connected
  )

  return (
    <SfmiContext
      value={{
        ...sfmiState,
        driverDisable,
        driverEnable,
        refreshDriverStatusDesktop,
        setSfmiBannerDismissed,
      }}
    >
      {children}
    </SfmiContext>
  )
}

export const useSystemFileManagerIntegration = () => {
  const sfmi = React.useContext(SfmiContext)
  if (!sfmi) {
    throw new Error('useSystemFileManagerIntegration must be used inside SystemFileManagerIntegrationProvider')
  }
  return sfmi
}

export const useOpenPathInSystemFileManagerDesktop = () => {
  const {directMountDir, driverStatus} = useSystemFileManagerIntegration()
  const defaultErrorToActionOrThrow = useFsErrorActionOrThrow()
  return (
    path: T.FS.Path,
    onErrorOrThrow: (error: unknown, path?: T.FS.Path) => void = defaultErrorToActionOrThrow
  ) => {
    const f = async () => {
      try {
        await openPathInSystemFileManagerInPlatform(path, driverStatus, directMountDir)
      } catch (error) {
        onErrorOrThrow(error, path)
      }
    }
    C.ignorePromise(f())
  }
}

import * as C from '@/constants'
import {useConfigState} from '@/stores/config'
import * as Kb from '@/common-adapters'
import * as React from 'react'
import * as T from '@/constants/types'
import {settingsDevicesTab} from '@/constants/settings'
import {useCurrentUserState} from '@/stores/current-user'
import {rpcDeviceDetailToDevice} from './common'
import {getDeviceRevokeIconType} from './device-icon'
import {useRpcData} from '@/query'

type DeviceRevokeProps = {device?: T.Devices.Device; deviceID?: T.Devices.DeviceID}

const renderTLFEntry = (index: number, tlf: string, styles: ReturnType<typeof useStyles>) => (
  <Kb.Box2 direction="horizontal" key={index} gap="tiny" fullWidth={true} style={styles.row}>
    <Kb.Text type="BodySemibold">•</Kb.Text>
    <Kb.Text type="BodySemibold" selectable={true} style={styles.tlf}>
      {tlf}
    </Kb.Text>
  </Kb.Box2>
)
const EndangeredTLFList = (props: {endangeredTLFs?: ReadonlyArray<string>}) => {
  const styles = useStyles()
  if (!props.endangeredTLFs?.length) return null
  return (
    <>
      <Kb.Text center={true} type="Body">
        You may lose access to these folders forever:
      </Kb.Text>
      <Kb.ScrollView style={styles.listContainer}>
        {props.endangeredTLFs.map((tlf, index) => renderTLFEntry(index, tlf, styles))}
      </Kb.ScrollView>
    </>
  )
}

const revokeDevice = async (
  username: string,
  wasCurrentDevice: boolean,
  deviceID: T.Devices.DeviceID,
  deviceName: string
) => {
  if (wasCurrentDevice) {
    try {
      await T.RPCGen.loginDeprovisionRpcPromise({doRevoke: true, username}, C.waitingKeyDevices)
      useConfigState.getState().dispatch.revoke(deviceName, wasCurrentDevice)
    } catch {}
  } else {
    try {
      await T.RPCGen.revokeRevokeDeviceRpcPromise(
        {deviceID, forceLast: false, forceSelf: false},
        C.waitingKeyDevices
      )
      useConfigState.getState().dispatch.revoke(deviceName, wasCurrentDevice)
      C.Router2.clearModals()
      C.Router2.navUpToScreen(isMobile ? settingsDevicesTab : 'devicesRoot')
    } catch {}
  }
}

const useRevoke = (device: T.Devices.Device) => {
  const username = useCurrentUserState(s => s.username)
  const wasCurrentDevice = device.currentDevice
  const deviceID = device.deviceID
  const deviceName = device.name
  return () => {
    C.ignorePromise(revokeDevice(username, wasCurrentDevice, deviceID, deviceName))
  }
}

const DeviceRevoke = (ownProps: DeviceRevokeProps) => {
  const styles = useStyles()
  const navigateUp = C.Router2.navigateUp
  const selectedDeviceID = ownProps.device?.deviceID ?? ownProps.deviceID ?? T.Devices.stringToDeviceID('')
  // the list screen's load: opened from the list, the devices are already in the cache
  const byID = !ownProps.device && !!selectedDeviceID
  const {
    data: details,
    error: loadError,
    loadCount,
    reload,
  } = useRpcData(T.RPCGen.deviceDeviceHistoryListRpcPromise, undefined, {
    enabled: byID,
    waitingKey: C.waitingKeyDevices,
  })
  // The cached list may predate the device (one added elsewhere is known only once its
  // deviceHistoryChanged arrives, which can be after this opens), and so may a load already on the
  // wire: this screen's own load, which drops that one, is the only one whose answer says the device
  // is not there.
  const [atOpen] = React.useState({error: loadError, loadCount})
  React.useEffect(() => {
    if (byID) {
      reload()
    }
  }, [byID, reload])
  const loaded = loadCount !== atOpen.loadCount || (!!loadError && loadError !== atOpen.error)
  const loadedDevice = details?.map(rpcDeviceDetailToDevice).find(c => c.deviceID === selectedDeviceID)
  const device = ownProps.device ?? loadedDevice
  const waiting = C.Waiting.useAnyWaiting(C.waitingKeyDevices)
  const onCancel = navigateUp

  // nothing to revoke: no id given, load failed, or device no longer exists
  const missing = !device && (!selectedDeviceID || (loaded && !loadedDevice))
  React.useEffect(() => {
    if (missing) {
      navigateUp()
    }
  }, [missing, navigateUp])

  const onSubmit = useRevoke(
    device ?? {
      created: 0,
      currentDevice: false,
      deviceID: selectedDeviceID,
      deviceNumberOfType: 0,
      lastUsed: 0,
      name: '',
      type: 'desktop',
    }
  )

  const actingDevice = useCurrentUserState(s => s.deviceID)
  const {data: revokeWarning} = useRpcData(
    T.RPCGen.rekeyGetRevokeWarningRpcPromise,
    {actingDevice, targetDevice: selectedDeviceID},
    {enabled: !!actingDevice && !!selectedDeviceID, waitingKey: C.waitingKeyDevices}
  )
  const endangeredTLFs = revokeWarning?.endangeredTLFs?.map(t => t.name)

  if (!device) {
    return <Kb.LoadingScreen />
  }

  const type = device.type
  const iconNumber = T.Devices.deviceNumberToIconNumber(device.deviceNumberOfType)

  return (
    <Kb.ModalScreen
      footer={
        <Kb.ConfirmButtons
          split={true}
          waitingKey={C.waitingKeyDevices}
          onCancel={onCancel}
          onConfirm={onSubmit}
          confirmLabel="Yes, delete it"
          confirmType="Danger"
        />
      }
    >
      <Kb.Box2 direction="vertical" fullWidth={true} gap="small">
        <Kb.NameWithIcon
          icon={getDeviceRevokeIconType(type, iconNumber)}
          title={device.name}
          titleStyle={styles.headerName}
          size="small"
        />
        <Kb.Text center={true} type="BodyBig">
          Are you sure you want to revoke{' '}
          {device.currentDevice ? (
            'your current device'
          ) : (
            <Kb.Text type="BodyBig" style={styles.italicName}>
              {device.name}
            </Kb.Text>
          )}
          ?
        </Kb.Text>
        <Kb.Box2 direction="vertical" fullWidth={true}>
          {!waiting && <EndangeredTLFList endangeredTLFs={endangeredTLFs} />}
        </Kb.Box2>
        {waiting && (
          <Kb.Text center={true} type="BodySmallItalic">
            Calculating any side effects...
          </Kb.Text>
        )}
      </Kb.Box2>
    </Kb.ModalScreen>
  )
}

const useStyles = Kb.Styles.createStyleHook(
  theme =>
    ({
      headerName: {
        color: theme.redDark,
        textDecorationLine: 'line-through',
      },
      italicName: {...Kb.Styles.globalStyles.italic},
      listContainer: Kb.Styles.platformStyles({
        common: {
          ...Kb.Styles.border(theme.black_10, 1, Kb.Styles.borderRadius),
          flexGrow: 1,
          ...Kb.Styles.marginV(Kb.Styles.globalMargins.small),
        },
        isElectron: {height: 162},
      }),
      row: {
        ...Kb.Styles.paddingV(Kb.Styles.globalMargins.xxtiny),
        paddingLeft: Kb.Styles.globalMargins.xtiny,
      },
      tlf: Kb.Styles.platformStyles({
        isElectron: {wordBreak: 'break-word'} as const,
      }),
    }) as const
)

export default DeviceRevoke

import './avatar.css'
import {useState} from 'react'
import * as Styles from '@/styles'
import {useConfigState} from '@/stores/config'
import {useUsersState} from '@/stores/users'
import {useDarkModeState} from '@/stores/darkmode'
import * as AvatarZus from './store'
import {Pressable, View, useColorScheme} from 'react-native'
import {navToProfile} from '@/constants/router'
import {normalizeFilePathURL} from '@/util/file-url'
import {Image} from 'expo-image'
import {iconMeta, type IconType} from '../icon.constants-gen'
import ImageIcon from '../image-icon'
import {getAssetPath} from '@/constants/platform'
import {asSyntheticEvent} from '../press-event'
import type * as React from 'react'
import type * as T from '@/constants/types'

type Props = {
  children?: React.ReactNode
  crop?: T.Teams.AvatarCrop
  imageOverrideUrl?: string
  isTeam?: boolean
  onClick?: ((e?: React.BaseSyntheticEvent) => void) | 'profile'
  testID?: string
  size: 128 | 96 | 64 | 48 | 32 | 24 | 16
  // for callsites that will never have a name (e.g. the 'create a team' button); without it
  // a nameless team avatar holds a blank box forever waiting for a teamname that never comes
  showPlaceholder?: boolean
  style?: Styles.CustomStyles<'borderStyle'>
  teamname?: string
  username?: string
}

const avatarPlaceHolders: {[key: string]: IconType} = {
  '192': 'icon-placeholder-avatar-192',
  '256': 'icon-placeholder-avatar-256',
  '960': 'icon-placeholder-avatar-960',
}
const teamPlaceHolders: {[key: string]: IconType} = {
  '192': 'icon-team-placeholder-avatar-192',
  '256': 'icon-team-placeholder-avatar-256',
  '960': 'icon-team-placeholder-avatar-960',
}

// ── Placeholder img-set resolution ───────────────────────────────────────────

type MultMap = {
  [1]?: number
  [2]?: number
  [3]?: number
}

const multiKeys = [1, 2, 3] as const

const idealSizeMultMap: {[key: string]: MultMap} = {
  '128': {'1': 256, '2': 256, '3': 960},
  '16': {'1': 192, '2': 192, '3': 192},
  '32': {'1': 192, '2': 192, '3': 192},
  '48': {'1': 192, '2': 192, '3': 192},
  '64': {'1': 192, '2': 256, '3': 192},
  '96': {'1': 192, '2': 192, '3': 960},
}

const _getMultsMapCache: {[key: string]: MultMap} = {}
function getMultsMap(imgMap: {[size: string]: unknown}, targetSize: number): MultMap {
  const ssizes = Object.keys(imgMap)
  if (!ssizes.length) return {}

  const sizeKey = `${targetSize}]${ssizes.join(':')}`
  if (_getMultsMapCache[sizeKey]) return _getMultsMapCache[sizeKey]

  const sizes = ssizes.map(s => parseInt(s, 10)).sort((a: number, b: number) => a - b)
  const multsMap: MultMap = {1: undefined, 2: undefined, 3: undefined}

  for (const mult of multiKeys) {
    const level1 = idealSizeMultMap[String(targetSize)]
    if (level1) {
      const level2 = level1[mult]
      if (level2) {
        multsMap[mult] = level2
        continue
      }
    }
    const ideal = mult * targetSize
    const size = sizes.find(size => size >= ideal)
    multsMap[mult] = size || sizes.at(-1)
  }

  _getMultsMapCache[sizeKey] = multsMap
  return multsMap
}

function iconTypeToImgSetDesktop(imgMap: {[key: string]: IconType}, targetSize: number) {
  const multsMap = getMultsMap(imgMap, targetSize)
  const keys = Object.keys(multsMap) as unknown as Array<keyof typeof multsMap>
  const sets = keys
    .map(mult => {
      const m = multsMap[mult]
      if (!m) return null
      const img: string = imgMap[m] as string
      if (!img) return null
      const url = getAssetPath('images', 'icons', img)
      return `url('${url}.png') ${mult}x`
    })
    .filter(Boolean)
    .join(', ')
  return sets ? `image-set(${sets})` : ''
}

function iconTypeToImgSetNative(imgMap: {[key: string]: IconType}, targetSize: number) {
  const multsMap = getMultsMap(imgMap, targetSize)
  const idealMults = [2, 3, 1] as const
  for (const mult of idealMults) {
    if (multsMap[mult]) {
      const size = multsMap[mult]
      if (!size) return null
      const icon = imgMap[size]
      if (!icon) return null
      return iconMeta[icon].require
    }
  }
  return null
}

const iconTypeToImgSet: (imgMap: {[key: string]: IconType}, targetSize: number) => string = (
  isMobile ? iconTypeToImgSetNative : iconTypeToImgSetDesktop
) as any

const blockedImageStyle = {opacity: 0.1} as const

// ── Native-only ──────────────────────────────────────────────────────────────

const sizeToTeamBorderRadius: Record<number, number> = {
  128: 12, 16: 4, 24: 4, 32: 5, 48: 6, 64: 8, 96: 10,
}

type SizeStyle = {container: {height: number; width: number}; image: {borderRadius: number; height: number; overflow: 'hidden'; width: number}}
const allSizes = [16, 24, 32, 48, 64, 96, 128] as const
const styleCache = new Map<string, SizeStyle>()
for (const size of allSizes) {
  for (const isTeam of [true, false]) {
    const br = isTeam ? (sizeToTeamBorderRadius[size] ?? size / 2) : size / 2
    styleCache.set(`${size}-${isTeam}`, {
      container: {height: size, width: size},
      image: {borderRadius: br, height: size, overflow: 'hidden', width: size},
    })
  }
}

const poopUnderlay = {position: 'absolute'} as const

const useNativeBgStyles = Styles.createThemedHook(theme => ({
  blankBg: {backgroundColor: theme.greyLight} as const,
  errorUnderlay: {backgroundColor: theme.greyLight, position: 'absolute'} as const,
}))

// ── Desktop-only ─────────────────────────────────────────────────────────────

const sizeToPoopIconType: Partial<Record<Props['size'], IconType>> = {
  128: 'icon-poop-96',
  32: 'icon-poop-32',
  48: 'icon-poop-32',
  64: 'icon-poop-48',
  96: 'icon-poop-64',
}

const poopContainerStyle = {
  alignItems: 'center',
  display: 'flex',
  justifyContent: 'center',
  zIndex: 1,
} as const

const AVATAR_CONTAINER_SIZE = 175
const AVATAR_BORDER_SIZE = 4
const AVATAR_SIZE = AVATAR_CONTAINER_SIZE - AVATAR_BORDER_SIZE * 2

const clickableStyle = {cursor: 'pointer'} as const
const useBorderTeamStyle = Styles.createThemedHook(
  theme =>
    ({
      boxShadow: `0px 0px 0px 1px ${theme.black_10} inset`,
    }) satisfies React.CSSProperties
)

// ── Component ────────────────────────────────────────────────────────────────

function Avatar(p: Props) {
  const {
    size,
    teamname,
    username,
    isTeam: _isTeam,
    onClick: _onClick,
    style,
    children,
    testID,
  } = p
  const {showPlaceholder} = p
  const {imageOverrideUrl, crop} = p
  const isTeam = _isTeam || !!teamname
  const name = isTeam ? teamname : username
  const counter = AvatarZus.useAvatarState(s => s.counts.get(name || '') ?? 0)
  const blocked = useUsersState(s =>
    !isTeam && username ? !!s.blockMap.get(username)?.chatBlocked : false
  )
  const httpSrv = useConfigState(s => s.httpSrv)
  const colorScheme = useColorScheme()
  // on desktop, the store: a remote window (the menubar widget) gets its theme from the main window,
  // and its own color scheme can miss changes while it sits hidden
  const desktopDark = useDarkModeState(s => s.isDarkMode())
  const mode = (isMobile ? colorScheme === 'dark' : desktopDark) ? 'dark' : 'light'
  const {blankBg, errorUnderlay} = useNativeBgStyles()
  const borderTeamStyle = useBorderTeamStyle()
  const {address, token} = httpSrv
  const [errorUri, setErrorUri] = useState<string>()

  const onClick =
    _onClick === 'profile' ? (username ? () => navToProfile(username) : undefined) : _onClick

  if (!isMobile) {
    const avatarSizeClassName = `avatar-${isTeam ? 'team' : 'user'}-size-${size}`

    let bgImage: string | undefined
    if (imageOverrideUrl) {
      bgImage = `url("${normalizeFilePathURL(imageOverrideUrl)}")`
    } else if (address && name) {
      const typ = isTeam ? 'team' : 'user'
      const imgSize = size <= 64 ? 192 : size <= 96 ? 256 : 960
      bgImage = `url(http://${address}/av?typ=${typ}&name=${name}&format=square_${imgSize}&mode=${mode}&token=${token}&count=${counter})`
    }

    const placeholderBg = iconTypeToImgSet(isTeam ? teamPlaceHolders : avatarPlaceHolders, size)
    const hasCrop = crop?.offsetLeft !== undefined && crop.offsetTop !== undefined
    const scaledAvatarRatio = size / AVATAR_SIZE
    const avatarScaledWidth = crop?.scaledWidth ? crop.scaledWidth * scaledAvatarRatio : null
    const showBg = bgImage || placeholderBg
    const poopIcon = blocked ? sizeToPoopIconType[size] : undefined

    return (
      <div
        className={Styles.classNames('avatar', avatarSizeClassName)}
        data-testid={testID}
        onClick={onClick}
        style={Styles.collapseStyles([onClick && clickableStyle, style]) as React.CSSProperties}
      >
        <div className={Styles.classNames('avatar-inner', avatarSizeClassName)}>
          <div className="avatar-background" />
          {!!poopIcon && (
            <div className="avatar-user-image" style={poopContainerStyle}>
              <ImageIcon type={poopIcon} allowLazy={false} />
            </div>
          )}
          {!!showBg && (
            <div
              className="avatar-user-image"
              style={{backgroundImage: showBg, ...(blocked ? blockedImageStyle : undefined)}}
            />
          )}
          {!!bgImage && hasCrop && (
            <div
              className="avatar-user-image"
              style={{
                backgroundImage: bgImage,
                backgroundPositionX: (crop.offsetLeft ?? 0) * scaledAvatarRatio,
                backgroundPositionY: (crop.offsetTop ?? 0) * scaledAvatarRatio,
                backgroundSize: `${avatarScaledWidth}px auto`,
                ...(blocked ? blockedImageStyle : undefined),
              }}
            />
          )}
          {isTeam && (
            <div
              style={borderTeamStyle}
              className={Styles.classNames('avatar-border-team', avatarSizeClassName)}
            />
          )}
        </div>
        {children}
      </div>
    )
  }

  const cached = styleCache.get(`${size}-${isTeam}`)!

  let source: {uri: string; cacheKey?: string} | null = null
  if (imageOverrideUrl) {
    source = {uri: imageOverrideUrl}
  } else if (address && name) {
    const typ = isTeam ? 'team' : 'user'
    const imgSize = size <= 64 ? 192 : size <= 96 ? 256 : 960
    // cacheKey must not include address/token: the local http srv restarts with a new
    // token on every iOS foreground, and keying the cache on the uri would refetch every
    // avatar each cycle. counter bumps only on the server's avatar-changed notification,
    // which is what evicts this cache.
    source = {
      cacheKey: `av-${typ}-${name}-${imgSize}-${mode}-${counter}`,
      uri: `http://${address}/av?typ=${typ}&name=${name}&format=square_${imgSize}&mode=${mode}&token=${token}&count=${counter}`,
    }
  }

  const placeholderSource = iconTypeToImgSet(isTeam ? teamPlaceHolders : avatarPlaceHolders, size) as unknown as number
  const imgError = !!source && errorUri === source.uri
  const containerStyle = style ? Styles.collapseStyles([cached.container, style]) : cached.container

  const content = (
    <>
      {blocked && <ImageIcon type="icon-poop-96" style={Styles.collapseStyles([cached.image, poopUnderlay])} />}
      {source ? (
        <>
          {imgError && (
            <Image
              source={placeholderSource}
              style={[cached.image, errorUnderlay, blocked && blockedImageStyle]}
            />
          )}
          {/* recyclingKey must be the identity (name), not the uri: changing it blanks the view,
              and the uri churns when the local http srv hands out a new address/token on foreground.
              Keep this mounted on error: onError can fire for a stale load after the uri changes,
              so unmounting would hide a load that succeeds; the placeholder underlays real
              failures and onLoad clears the error. */}
          <Image
            source={source}
            style={blocked ? [cached.image, blockedImageStyle] : cached.image}
            recyclingKey={name}
            cachePolicy="memory-disk"
            onError={() => setErrorUri(source.uri)}
            onLoad={() => setErrorUri(undefined)}
          />
        </>
      ) : name || !isTeam || showPlaceholder ? (
        // with a name the placeholder type is known correct; with no name at all, team
        // callsites pass isTeam so anything else is a user (e.g. signup's empty avatar)
        <Image source={placeholderSource} style={blocked ? [cached.image, blockedImageStyle] : cached.image} />
      ) : (
        // team with meta still loading: a user placeholder would be the wrong type, so
        // hold the shape with a blank background until the teamname arrives
        <View style={[cached.image, blankBg]} />
      )}
      {children}
    </>
  )

  if (onClick) {
    return <Pressable onPress={e => onClick(asSyntheticEvent(e))} style={containerStyle} testID={testID}>{content}</Pressable>
  }

  return <View style={containerStyle} testID={testID}>{content}</View>
}

export default Avatar

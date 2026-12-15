import * as Kb from '@/common-adapters'
import * as React from 'react'
import type * as T from '@/constants/types'
import {getAttachmentPreviewSize, ShowToastAfterSaving, maxHeight, maxWidth} from '../shared'

type Props = {
  showPopup?: () => void
  allowPlay: boolean
  message: T.Chat.MessageAttachment
}

const usePosterState = (url: string) => {
  const [showPoster, setShowPoster] = React.useState(true)
  const [lastUrl, setLastUrl] = React.useState(url)
  if (lastUrl !== url) {
    setLastUrl(url)
    setShowPoster(true)
  }
  return {reveal: () => setShowPoster(false), showPoster}
}

const useSharedStyles = Kb.Styles.createStyleHook(
  theme =>
    ({
      durationContainer: {
        alignSelf: 'flex-end',
        backgroundColor: theme.black_50,
        borderRadius: 2,
        bottom: Kb.Styles.globalMargins.tiny,
        padding: 1,
        position: 'absolute',
        right: Kb.Styles.globalMargins.tiny,
      },
      durationText: {
        color: theme.white,
        paddingLeft: 3,
        paddingRight: 3,
      },
      playButton: {
        left: '50%',
        marginLeft: -32,
        marginTop: -32,
        position: 'absolute',
        top: '50%',
      },
    }) as const
)
import {useVideoPlayer, VideoView} from 'expo-video'
import {Pressable} from 'react-native'

const DesktopVideoImpl = (p: Props) => {
  const desktopStyles = useDesktopStyles()
  const sharedStyles = useSharedStyles()
  const {allowPlay, message} = p
  const {fileURL: url, videoDuration} = message
  const {previewURL, height, width} = getAttachmentPreviewSize(message)
  const {reveal, showPoster} = usePosterState(url)

  return showPoster ? (
    <div onClick={reveal} style={desktopStyles.posterContainer}>
      <Kb.Image src={previewURL} style={{height, width}} />
      {allowPlay ? <Kb.ImageIcon type="icon-play-64" style={sharedStyles.playButton} /> : null}
      <Kb.Box2 direction="vertical" overflow="hidden" style={sharedStyles.durationContainer}>
        <Kb.Text type="BodyTinyBold" style={sharedStyles.durationText}>
          {videoDuration}
        </Kb.Text>
      </Kb.Box2>
    </div>
  ) : (
    <Kb.Box2 alignSelf="center" direction="vertical">
      <video
        autoPlay={true}
        height={height}
        width={width}
        poster={previewURL}
        preload="none"
        controls={true}
        playsInline={true}
        controlsList="nodownload noremoteplayback"
        style={Kb.Styles.castStyleDesktop(desktopStyles.video)}
      >
        <source src={url} />
      </video>
    </Kb.Box2>
  )
}

// Separated into its own component so useVideoPlayer is only called when the
// user actually taps play. Calling useVideoPlayer unconditionally for every
// video message in the list caused CoreMedia to initialize a player per
// message, spawning dozens of network threads and exhausting VM memory.
type NativeActiveVideoProps = {
  sourceUri: string
  boxHeight: number
  height: number
  width: number
}

const NativeActiveVideo = (p: NativeActiveVideoProps) => {
  const nativeStyles = useNativeStyles()
  const {sourceUri, boxHeight, height, width} = p
  const player = useVideoPlayer(sourceUri, pl => {
    // a player released while its screen was frozen throws from every call
    try {
      pl.loop = false
      pl.play()
    } catch {}
  })
  return (
    <Kb.Box2 direction="vertical" style={nativeStyles.video}>
      <VideoView
        player={player}
        nativeControls={true}
        contentFit={boxHeight > height ? 'contain' : 'cover'}
        style={{height: boxHeight, width}}
      />
    </Kb.Box2>
  )
}

// The native player drops its fullscreen button below 178pt tall (measured on iOS 26), so a wide
// video is letterboxed into a box at least this tall.
const minPlayerHeight = 180

const NativeVideoImpl = (p: Props) => {
  const nativeStyles = useNativeStyles()
  const sharedStyles = useSharedStyles()
  const {allowPlay, message, showPopup} = p
  const {fileURL: url, transferState, videoDuration} = message
  const {previewURL, height, width} = getAttachmentPreviewSize(message)
  const [playerActive, setPlayerActive] = React.useState(false)
  const [lastUrl, setLastUrl] = React.useState(url)
  if (lastUrl !== url) {
    setLastUrl(url)
    setPlayerActive(false)
  }
  const sourceUri = `${url}&contentforce=true`
  const boxHeight = Math.max(height, minPlayerHeight)

  return (
    <>
      <ShowToastAfterSaving transferState={transferState} />
      {playerActive && url ? (
        <NativeActiveVideo sourceUri={sourceUri} boxHeight={boxHeight} height={height} width={width} />
      ) : (
        <Pressable
          onPress={() => {
            if (allowPlay) setPlayerActive(true)
          }}
          style={nativeStyles.pressable}
          onLongPress={showPopup}
        >
          <Kb.Box2
            direction="vertical"
            justifyContent="center"
            style={Kb.Styles.collapseStyles([
              nativeStyles.posterContainer,
              boxHeight > height && nativeStyles.letterbox,
              {height: boxHeight, width},
            ])}
          >
            <Kb.Image src={previewURL} style={Kb.Styles.collapseStyles([nativeStyles.poster, {height, width}])} />
            {allowPlay ? <Kb.ImageIcon type="icon-play-64" style={sharedStyles.playButton} /> : null}
            <Kb.Box2 direction="vertical" overflow="hidden" style={sharedStyles.durationContainer}>
              <Kb.Text type="BodyTinyBold" style={sharedStyles.durationText}>
                {videoDuration}
              </Kb.Text>
            </Kb.Box2>
          </Kb.Box2>
        </Pressable>
      )}
    </>
  )
}

const useDesktopStyles = Kb.Styles.createStyleHook(
  () =>
    ({
      posterContainer: {
        display: 'flex',
        flexShrink: 1,
        position: 'relative',
      },
      video: Kb.Styles.platformStyles({
        isElectron: {
          ...Kb.Styles.globalStyles.rounded,
          maxHeight,
          maxWidth,
          objectFit: 'contain',
        },
      }),
    }) as const
)

const useNativeStyles = Kb.Styles.createStyleHook(
  theme =>
    ({
      poster: {
        backgroundColor: theme.black_05_on_white,
        opacity: 1,
      },
      letterbox: {backgroundColor: theme.blackOrBlack},
      posterContainer: {
        position: 'relative',
      },
      pressable: {
        position: 'relative',
        width: '100%',
      },
      video: {
        alignSelf: 'center',
      },
    }) as const
)

export default isMobile ? NativeVideoImpl : DesktopVideoImpl

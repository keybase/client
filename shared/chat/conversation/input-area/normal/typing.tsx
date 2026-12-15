import * as C from '@/constants'
import * as Kb from '@/common-adapters'
import * as InputState from '../input-state'
import {useConversationThreadID} from '@/chat/conversation/thread-context'
import {useInboxTypingState} from '@/chat/inbox/typing-state'
import * as TestIDs from '@/tests/e2e/shared/test-ids'

const Names = (props: {names?: ReadonlySet<string>}) => {
  const textType = 'BodyTinySemibold'
  const names = [...(props.names ?? [])]

  switch (names.length) {
    case 0:
      return <></>
    case 1:
      return (
        <>
          <Kb.Text type={textType}>{names[0]}</Kb.Text>
          {' is typing'}
        </>
      )
    case 2:
      return (
        <>
          <Kb.Text type={textType}>{names[0]}</Kb.Text>
          {' and '}
          <Kb.Text type={textType}>{names[1]}</Kb.Text>
          {' are typing'}
        </>
      )
    case 3:
      return (
        <>
          <Kb.Text type={textType}>{names[0]}</Kb.Text>
          {', '}
          <Kb.Text type={textType}>{names[1]}</Kb.Text>
          {', and '}
          <Kb.Text type={textType}>{names[2]}</Kb.Text>
          {' are typing'}
        </>
      )
    default:
      return <>multiple people are typing</>
  }
}

const emptySet: ReadonlySet<string> = new Set<string>()

const Typing = function Typing() {
  const styles = useStyles()
  const conversationIDKey = useConversationThreadID()
  const threadTyping = useInboxTypingState(s => s.typing.get(conversationIDKey)) ?? emptySet
  const {showCommandMarkdown, showGiphySearch} = InputState.useConversationInput(
    C.useShallow(s => ({
      showCommandMarkdown: !!s.commandMarkdown,
      showGiphySearch: s.giphyWindow,
    }))
  )
  const showTypingStatus = !isMobile || (!showGiphySearch && !showCommandMarkdown)
  const names = showTypingStatus ? threadTyping : emptySet
  return (
    <Kb.Box2 alignSelf="center" direction="horizontal" style={styles.isTypingContainer}>
      {names.size > 0 && (
        <Kb.Box2 alignSelf="center" direction="vertical" style={styles.typingIconContainer} testID={TestIDs.CHAT_TYPING}>
          <Kb.Animation animationType="typing" containerStyle={styles.isTypingAnimation} />
        </Kb.Box2>
      )}
      {names.size > 0 && (
        <Kb.Text lineClamp={1} type="BodyTiny" style={styles.isTypingText}>
          <Names names={names} />
        </Kb.Text>
      )}
    </Kb.Box2>
  )
}

export const mobileTypingContainerHeight = 18
const useStyles = Kb.Styles.createStyleHook(
  theme =>
    ({
      isTypingAnimation: Kb.Styles.platformStyles({
        isMobile: {
          ...Kb.Styles.size(16),
        },
      }),
      isTypingContainer: Kb.Styles.platformStyles({
        common: {
          flexGrow: 1,
          opacity: 1,
        },
        isElectron: {
          alignItems: 'center',
          height: 16,
          marginBottom: Kb.Styles.globalMargins.xtiny,
          marginTop: 2,
          minWidth: 0,
          paddingLeft: 24,
        },
        isMobile: {
          alignItems: 'flex-end',
          backgroundColor: theme.white,
          height: mobileTypingContainerHeight,
          left: Kb.Styles.globalMargins.xtiny,
          position: 'absolute',
          top: -mobileTypingContainerHeight / 2 - 2,
          zIndex: 999,
        },
      }),
      isTypingText: Kb.Styles.platformStyles({
        isElectron: {
          flexGrow: 1,
          marginLeft: 16,
          minWidth: 0,
          textAlign: 'left',
        },
        isMobile: {
          marginRight: Kb.Styles.globalMargins.tiny,
        },
      }),
      typingIconContainer: Kb.Styles.platformStyles({
        isMobile: {
          alignItems: 'center',
          ...Kb.Styles.paddingH(Kb.Styles.globalMargins.tiny),
        },
      }),
    }) as const
)
export default Typing

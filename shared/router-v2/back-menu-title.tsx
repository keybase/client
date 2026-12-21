import * as React from 'react'
import * as Kb from '@/common-adapters'
import {useNavigation, type ParamListBase} from '@react-navigation/native'
import type {NativeStackNavigationProp} from '@react-navigation/native-stack'

// Long-pressing iOS's back button lists the screens behind it by their title, falling back to the
// route's name. A screen that draws its own header still needs a plain title for that list. iOS only:
// desktop's header lays itself out by whether a title is set.
export const backMenuTitle = (title: string) => (isIOS ? {title} : {})

// For a screen whose header shows no title. A string headerTitle takes the place of title, which
// would blank its menu entry too, so the header draws an empty title view instead.
const EmptyHeaderTitle = () => <Kb.Box2 direction="horizontal" />
export const untitledHeader = (title: string) => ({headerTitle: EmptyHeaderTitle, title})

// For a screen that only knows its name once its data loads. The title is set after the push has
// finished, because changing a bar's options mid-push restarts its transition. A screen that appears
// without a push (restored on launch) keeps its route's fallback title.
export const useBackMenuTitle = (title: string) => {
  const navigation = useNavigation() as unknown as NativeStackNavigationProp<ParamListBase>
  const [pushed, setPushed] = React.useState(false)
  React.useEffect(() => {
    if (!isIOS) return
    return navigation.addListener('transitionEnd', () => setPushed(true))
  }, [navigation])
  React.useEffect(() => {
    if (pushed && title) navigation.setOptions({title})
  }, [navigation, pushed, title])
}

// Chat helpers for the desktop flows: open a conversation by name, drive the composer and thread
// search, and read the thread's geometry straight from the DOM (the scroller and its
// [data-ordinal] rows). The rest reads the page as a user would, except the section near the end
// that reaches the app's own modules through the dev server: it reads the navigation state, the
// selected conversation, waiting keys, inbox layout and metadata stores and the signed-in user, and
// drives a few things a test cannot arrange on demand (a ChatThreadsStale notification, an inbox
// refresh, an account switch).
import {expect, type ConsoleMessage, type ElementHandle, type JSHandle, type Locator, type Page} from '@playwright/test'
import * as T from '@/tests/e2e/shared/test-ids'
import escapeRegExp from 'lodash/escapeRegExp'
import {navigateToChat, navigateToPeople} from './navigate'
import {retriedNavigation} from './step'
import {E2E_CHANNELS, e2eAccounts, type E2EChannel} from '@/tests/e2e/shared/chat-data'
import {peerSender, sendWithRetry} from '@/tests/e2e/shared/peer-actors'
import {loadE2EEnv} from '@/tests/e2e/accounts/env'

// The same tolerance the thread itself treats as at the end (list-area's endTolerancePx).
export const endTolerancePx = 2

// -- DOM shapes ------------------------------------------------------------------------------------
// The shared tsconfig has no DOM lib for react-native, so page-side code describes only the nodes
// it touches.
type RectLike = {bottom: number; height: number; left: number; top: number; width: number}
type ElLike = {
  children: ArrayLike<ElLike>
  clientHeight: number
  contains: (other: ElLike | null) => boolean
  getAttribute: (name: string) => string | null
  getBoundingClientRect: () => RectLike
  querySelector: (selector: string) => ElLike | null
  querySelectorAll: (selector: string) => ArrayLike<ElLike>
  scrollHeight: number
  scrollTop: number
  selectionEnd?: number | null
  selectionStart?: number | null
}
type PageGlobals = {
  document: {elementFromPoint: (x: number, y: number) => ElLike | null; querySelector: (s: string) => ElLike | null}
  getComputedStyle: (el: ElLike) => {overflowY: string}
}

export type ThreadGeometry = {
  clientHeight: number
  distanceFromEnd: number
  // [data-ordinal] rows in the DOM, in ordinal order, positioned relative to the viewport top
  rows: Array<{bottom: number; ordinal: number; top: number}>
  scrollHeight: number
  scrollTop: number
  viewHeight: number
}

// The thread list's scroller: the list's own overflow child of the chat-message-list wrapper (not
// the wrapper, whose padding reaches below the view). Undefined while no thread list is on the page.
// The only place that finds it; dispose of the handle after use.
export const threadScroller = async (page: Page): Promise<ElementHandle | undefined> => {
  const handle = await page.evaluateHandle(testID => {
    const g = globalThis as unknown as PageGlobals
    const wrapper = g.document.querySelector(`[data-testid="${testID}"]`)
    return (wrapper && Array.from(wrapper.children).find(c => /auto|scroll/.test(g.getComputedStyle(c).overflowY))) ?? null
  }, T.CHAT_MESSAGE_LIST)
  // typed from the page-side shape, which is not a DOM Node here: null when no element came back
  const el = (handle as JSHandle<unknown>).asElement() as ElementHandle | null
  if (el) return el
  await handle.dispose()
  return undefined
}

// Runs `run` with the thread's scroller, or returns undefined while there is none.
const withThreadScroller = async <R>(page: Page, run: (scroller: ElementHandle) => Promise<R>) => {
  const scroller = await threadScroller(page)
  if (!scroller) return undefined
  try {
    return await run(scroller)
  } finally {
    await scroller.dispose()
  }
}

const requireThreadScroller = async <R>(page: Page, run: (scroller: ElementHandle) => Promise<R>) => {
  const scroller = await threadScroller(page)
  if (!scroller) throw new Error('no thread list on the page')
  try {
    return await run(scroller)
  } finally {
    await scroller.dispose()
  }
}

// One reading of the thread list: its scroller and rows. Undefined while there is no list, or once
// the scroller found has left the page (the list remounting).
export const readThreadGeometry = async (page: Page): Promise<ThreadGeometry | undefined> =>
  withThreadScroller(page, async scroller =>
    scroller.evaluate(node => {
      const el = node as unknown as ElLike & {isConnected: boolean}
      if (!el.isConnected) return undefined
      const view = el.getBoundingClientRect()
      const rows = Array.from(el.querySelectorAll('[data-ordinal]'))
        .map(row => {
          const r = row.getBoundingClientRect()
          return {bottom: r.bottom - view.top, ordinal: Number(row.getAttribute('data-ordinal')), top: r.top - view.top}
        })
        .sort((a, b) => a.ordinal - b.ordinal)
      return {
        clientHeight: el.clientHeight,
        distanceFromEnd: el.scrollHeight - el.clientHeight - el.scrollTop,
        rows,
        scrollHeight: el.scrollHeight,
        scrollTop: el.scrollTop,
        viewHeight: view.height,
      }
    })
  )

const requireGeometry = async (page: Page) => {
  const g = await readThreadGeometry(page)
  if (!g) throw new Error('no thread list on the page')
  return g
}

export const distanceFromEnd = async (page: Page) => (await requireGeometry(page)).distanceFromEnd

// The row's box relative to the viewport's top; undefined while the row is not rendered.
export const ordinalRect = async (page: Page, ordinal: number) => {
  const g = await requireGeometry(page)
  const row = g.rows.find(r => r.ordinal === ordinal)
  return row && {bottom: row.bottom, height: row.bottom - row.top, top: row.top, viewHeight: g.viewHeight}
}

// How far the row's middle sits from the viewport's middle (positive: below it), and whether that
// is within tolerance. A row not rendered is not centred.
export const isOrdinalCentred = async (page: Page, ordinal: number, tolerancePx = 16) => {
  const rect = await ordinalRect(page, ordinal)
  if (!rect) return {centred: false, offset: undefined}
  const offset = rect.top + rect.height / 2 - rect.viewHeight / 2
  return {centred: Math.abs(offset) <= tolerancePx, offset}
}

const sameReading = (a: ThreadGeometry, b: ThreadGeometry) =>
  a.scrollTop === b.scrollTop && a.scrollHeight === b.scrollHeight && a.clientHeight === b.clientHeight

// Waits until three readings 300ms apart (600ms in all) agree with the first of them (scroll offset
// and content size), and returns the last: two close readings can both land in a pause of a
// smooth scroll. Throws if the list is still moving when the timeout runs out.
export const waitForScrollStable = async (page: Page, timeoutMs = 10_000) => {
  const deadline = Date.now() + timeoutMs
  let run: Array<ThreadGeometry> = []
  for (;;) {
    const g = await readThreadGeometry(page)
    run = g && run[0] && sameReading(run[0], g) ? [...run, g] : g ? [g] : []
    if (g && run.length >= 3) return g
    if (Date.now() > deadline) {
      throw new Error(`thread list did not settle within ${timeoutMs}ms (last: ${JSON.stringify(g && {...g, rows: g.rows.length})})`)
    }
    await page.waitForTimeout(300)
  }
}

// Waits, checking every animation frame, until the thread's scroller has moved off its top. A list
// that remounts meanwhile is followed to its new scroller.
export const waitForScrolledFromTop = async (page: Page, timeoutMs = 5_000) => {
  const deadline = Date.now() + timeoutMs
  for (;;) {
    const moved = await requireThreadScroller(page, async scroller => {
      await page.waitForFunction(
        node => {
          const el = node as unknown as ElLike & {isConnected: boolean}
          return !el.isConnected || el.scrollTop > 0
        },
        scroller,
        {polling: 'raf', timeout: Math.max(1, deadline - Date.now())}
      )
      return scroller.evaluate(node => (node as unknown as {isConnected: boolean}).isConnected)
    })
    if (moved) return
  }
}

// Records the scroller every animation frame from now until stop(): each reading that differs from
// the one before, as [ms since start, scrollTop, scrollHeight, clientHeight, distance from the end,
// the newest rendered row's ordinal and height].
export const startScrollerFrames = async (page: Page) =>
  requireThreadScroller(page, async scroller =>
    scroller.evaluate(node => {
      const el = node as unknown as ElLike
      const g = globalThis as unknown as {
        __e2eFrames?: {frames: Array<Array<number>>; stop: boolean}
        performance: {now: () => number}
        requestAnimationFrame: (f: () => void) => void
      }
      const state = {frames: [] as Array<Array<number>>, stop: false}
      const start = g.performance.now()
      const tick = () => {
        const rows = Array.from(el.querySelectorAll('[data-ordinal]'))
        const newest = rows.reduce<ElLike | undefined>(
          (a, b) => (!a || Number(b.getAttribute('data-ordinal')) > Number(a.getAttribute('data-ordinal')) ? b : a),
          undefined
        )
        const r = [
          Math.round(g.performance.now() - start),
          Math.round(el.scrollTop * 10) / 10,
          el.scrollHeight,
          el.clientHeight,
          Math.round((el.scrollHeight - el.clientHeight - el.scrollTop) * 10) / 10,
          Number(newest?.getAttribute('data-ordinal') ?? -1),
          Math.round((newest?.getBoundingClientRect().height ?? 0) * 10) / 10,
        ]
        const last = state.frames.at(-1)
        if (!last || last.slice(1).some((v, i) => v !== r[i + 1])) state.frames.push(r)
        if (!state.stop && g.performance.now() - start < 20_000) g.requestAnimationFrame(tick)
      }
      g.requestAnimationFrame(tick)
      g.__e2eFrames = state
    })
  )

export const stopScrollerFrames = async (page: Page) =>
  page.evaluate(() => {
    const g = globalThis as unknown as {__e2eFrames?: {frames: Array<Array<number>>; stop: boolean}}
    const s = g.__e2eFrames
    g.__e2eFrames = undefined
    if (!s) return []
    s.stop = true
    return s.frames
  })

// -- moving the thread as a reader ---------------------------------------------------------------

// A mouse wheel over the middle of the thread; positive dy scrolls toward the newest message.
export const wheelThread = async (page: Page, dy: number) => {
  const box = await page.getByTestId(T.CHAT_MESSAGE_LIST).boundingBox({timeout: 5_000})
  if (!box) throw new Error('no thread list on the page')
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2)
  await page.mouse.wheel(0, dy)
}

// The thread's scroller as the scrollbar sees it, in page coordinates.
const scrollerMetrics = async (page: Page) =>
  requireThreadScroller(page, async scroller =>
    scroller.evaluate(node => {
      const el = node as unknown as ElLike
      const r = el.getBoundingClientRect()
      return {
        clientHeight: el.clientHeight,
        left: r.left,
        scrollHeight: el.scrollHeight,
        scrollTop: el.scrollTop,
        top: r.top,
        width: r.width,
      }
    })
  )

// Drags the scrollbar thumb by dy pixels (positive: toward the newest message). macOS draws overlay
// scrollbars, shown only while the scroller moves and kept while the pointer is over them, so
// callers either drag right after the list scrolled (a centring's own scroll shows it) or pass
// nudge: a small wheel with the pointer already on the thumb shows it there first.
export const dragScrollbar = async (page: Page, dy: number, opts: {nudge?: boolean} = {}) => {
  const thumbAt = (m: Awaited<ReturnType<typeof scrollerMetrics>>) => {
    const thumbHeight = Math.max(20, (m.clientHeight * m.clientHeight) / m.scrollHeight)
    return {x: m.left + m.width - 5, y: m.top + (m.scrollTop / m.scrollHeight) * m.clientHeight + thumbHeight / 2}
  }
  let m = await scrollerMetrics(page)
  if (opts.nudge) {
    const at = thumbAt(m)
    await page.mouse.move(at.x, at.y)
    await page.mouse.wheel(0, -10)
    const before = m.scrollTop
    await expect.poll(async () => (await scrollerMetrics(page)).scrollTop, {timeout: 2_000}).not.toBe(before)
    m = await scrollerMetrics(page)
  }
  const {x, y} = thumbAt(m)
  await page.mouse.move(x, y)
  await page.mouse.down()
  await page.mouse.move(x, y + dy, {steps: 10})
  await page.mouse.up()
}

// Puts keyboard focus on the thread's scroller, where a reader tabbing to it would put it, so the
// browser's own scrolling keys (End, Home, Page Up/Down, arrows) move it.
export const focusThreadScroller = async (page: Page) => {
  const focused = await requireThreadScroller(page, async scroller =>
    scroller.evaluate(node => {
      ;(node as unknown as {focus: () => void}).focus()
      return (globalThis as unknown as {document: {activeElement: unknown}}).document.activeElement === node
    })
  )
  if (!focused) throw new Error('the thread scroller did not take focus')
}

// -- clicking ------------------------------------------------------------------------------------

// Clicks the locator's centre only once that point hits the element itself (or a child): isVisible
// does not check occlusion, and a click on a covered element lands on whatever covers it.
//
// The pointer moves there and a frame passes before the check, as a reader's pointer arrives before
// they press. Moving can itself change what is there: leaving a message row hides its hover toolbar,
// and a menu anchored to that toolbar is only re-placed once the frame's layout has run, so a press
// sent with the move lands on whatever was under the menu.
export const clickUnoccluded = async (locator: Locator, timeoutMs = 5_000) => {
  const page = locator.page()
  const deadline = Date.now() + timeoutMs
  let coveredBy = ''
  for (;;) {
    const box = await locator.boundingBox({timeout: timeoutMs})
    if (box) {
      const x = box.x + box.width / 2
      const y = box.y + box.height / 2
      await page.mouse.move(x, y)
      const hit = await locator.evaluate(
        async (el, [px, py]) => {
          const g = globalThis as unknown as PageGlobals & {requestAnimationFrame: (cb: () => void) => void}
          await new Promise<void>(resolve => g.requestAnimationFrame(() => g.requestAnimationFrame(resolve)))
          const target = el as unknown as ElLike
          const top = g.document.elementFromPoint(px, py)
          const owns = !!top && (top === target || target.contains(top))
          return {coveredBy: owns ? '' : ((top as unknown as {outerHTML?: string} | null)?.outerHTML ?? 'nothing').slice(0, 200), owns}
        },
        [x, y] as const,
        {timeout: timeoutMs}
      )
      if (hit.owns) {
        await page.mouse.down()
        await page.mouse.up()
        return
      }
      coveredBy = hit.coveredBy
    }
    if (Date.now() > deadline) throw new Error(`${String(locator)} is covered at its centre by ${coveredBy}`)
    await page.waitForTimeout(100)
  }
}

// Resolves once `locator` has matched one and the same element for `ms` straight: a list that
// redraws replaces its rows, and a press on the replaced one lands on nothing. Throws, naming
// `what`, when it does not settle within `timeoutMs`.
export const waitSteady = async (locator: Locator, what: string, ms = 1_000, timeoutMs = 30_000) => {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    const handle = await locator.elementHandle({timeout: Math.max(1, deadline - Date.now())}).catch(() => null)
    if (handle) {
      await locator.page().waitForTimeout(ms)
      const same = await locator.evaluate((el, h) => (el as unknown) === (h as unknown), handle, {timeout: 2_000}).catch(() => false)
      await handle.dispose()
      if (same) return
    }
  }
  throw new Error(`${what} did not stay the same element for ${ms}ms within ${timeoutMs / 1000}s`)
}

// Resolves once the Kb.Button `button` has been shown and enabled (no button--disabled) for `ms`
// straight: a button whose inputs reload is disabled again for a moment, and a press then does
// nothing. Throws, naming `what`, when it does not settle within `timeoutMs`.
export const waitEnabledSteady = async (button: Locator, what: string, ms = 1_000, timeoutMs = 20_000) => {
  const deadline = Date.now() + timeoutMs
  let since = 0
  while (Date.now() < deadline) {
    const cls = await button.getAttribute('class', {timeout: 1_000}).catch(() => null)
    if (cls === null || /\bbutton--disabled\b/.test(cls)) since = 0
    else if (!since) since = Date.now()
    else if (Date.now() - since >= ms) return
    await button.page().waitForTimeout(100)
  }
  throw new Error(`${what} was not enabled for ${ms}ms straight within ${timeoutMs / 1000}s`)
}

// -- conversations -------------------------------------------------------------------------------

export const threadHeaderTitle = (page: Page) => page.getByTestId(T.CHAT_HEADER_TITLE)

// Picks a result in the inbox search (mod+k) and waits for its thread. `pick` finds the result's
// row among everything the search shows.
const openFromInboxSearch = async (page: Page, query: string, pick: (page: Page) => Locator) => {
  await navigateToChat(page)
  await page.keyboard.press('Meta+k')
  const search = page.getByPlaceholder('Search', {exact: true})
  await expect(search).toBeFocused({timeout: 5_000})
  await search.fill(query)
  const row = pick(page).first()
  await expect(row).toBeVisible({timeout: 10_000})
  await clickUnoccluded(row)
  await expect(page.getByTestId(T.CHAT_MESSAGE_LIST)).toBeVisible({timeout: 10_000})
}

// A conversation result names its conversation in semibold; a user result above the conversations
// (which opens the profile) shows the same name in another style.
const conversationResult = (name: string) => (page: Page) =>
  page.locator('.text_BodySemibold').filter({hasText: new RegExp(`^${escapeRegExp(name)}$`)})

// Opens a team channel by name, and checks the header names it.
export const openConversationByName = async (page: Page, team: string, channel: string) => {
  await openFromInboxSearch(page, channel, p => p.getByText(`#${channel}`, {exact: true}))
  await expect(threadHeaderTitle(page)).toHaveText(`${team}#${channel}`, {timeout: 10_000})
}

// openConversationByName, for a channel inbox search can be slow to find: one made moments
// earlier, or any channel while the service's search is busy. A search that does not find it yet is
// closed and run again.
export const openChannelWithRetries = async (page: Page, team: string, channel: string) => {
  await retriedNavigation(`#${channel} through inbox search`, async () => {
    try {
      await openConversationByName(page, team, channel)
    } catch (e) {
      await page.keyboard.press('Escape')
      throw e
    }
  }, {intervals: [2_000], timeout: 60_000})
}

// Opens a small team's one conversation (its #general) through inbox search, which names it by the
// team alone; again when a search does not find a team joined moments earlier yet.
export const openSmallTeamWithRetries = async (page: Page, team: string) => {
  await retriedNavigation(`${team} through inbox search`, async () => {
    try {
      await openFromInboxSearch(page, team, conversationResult(team))
      await expect(threadHeaderTitle(page)).toHaveText(team, {timeout: 10_000})
    } catch (e) {
      await page.keyboard.press('Escape')
      throw e
    }
  }, {intervals: [2_000], timeout: 60_000})
}

// Opens `channel` fresh: the thread is switched away from first, so the list mounts and loads anew.
export const openChannelFresh = async (page: Page, channel: E2EChannel) => {
  const {team} = e2eAccounts()
  const away = channel === E2E_CHANNELS.scratch ? E2E_CHANNELS.media : E2E_CHANNELS.scratch
  await openConversationByName(page, team, away)
  await openConversationByName(page, team, channel)
}

// Opens one of the seeded e2e team channels (e2e-scratch unless named). Flows that just need "a
// conversation" open this one, never the inbox's top row: the smoke account is in conversations
// that are not the tests' to act on.
// Picking the conversation already open keeps the reader where an earlier flow left them, which
// can be far above the end, so new rows never render: that one is left for another first, and the
// open lands at the end as any switch does.
export const openE2EChannel = async (page: Page, channel: E2EChannel = E2E_CHANNELS.scratch) => {
  const {team} = e2eAccounts()
  const header = threadHeaderTitle(page)
  // a header that is mid-navigation reads as no conversation open
  const title = (await header.count()) ? await header.first().innerText({timeout: 1_000}).catch(() => '') : ''
  if (title === `${team}#${channel}`) await openChannelFresh(page, channel)
  else await openConversationByName(page, team, channel)
}

// Opens the user's conversation with themselves. Its header shows the user's full name when they
// have one, so the composer's hint is what names it.
export const openSelfConversation = async (page: Page, username: string) => {
  await openFromInboxSearch(page, username, conversationResult(username))
  await expect(composerInput(page)).toHaveAttribute('placeholder', 'Message yourself', {timeout: 10_000})
}

// Opens the signed-in user's one-on-one conversation with `username`.
export const openDirectConversation = async (page: Page, username: string) => {
  await openFromInboxSearch(page, username, conversationResult(username))
  await expect(threadHeaderTitle(page)).toHaveText(username, {timeout: 10_000})
}

// A user's profile, through the people search.
export const openUserProfile = async (page: Page, username: string) => {
  await navigateToPeople(page)
  // the people tab's search field opens the people search on its hotkey
  await page.keyboard.press('Meta+k')
  const search = page.getByPlaceholder('Search Keybase').locator('visible=true')
  await expect(search).toBeVisible({timeout: 5_000})
  await search.fill(username)
  const result = page.getByTestId(T.TEAM_BUILDING_RESULT_ROW).filter({has: page.getByText(username, {exact: true})}).first()
  await expect(result, `${username} in the people search`).toBeVisible({timeout: 15_000})
  await clickUnoccluded(result)
  await expect(page.getByTestId(T.PROFILE_PAGE).locator('visible=true').first()).toBeVisible({timeout: 10_000})
}

// A small conversation's inbox row, by the participant names its title carries (the user's own
// name for their conversation with themselves).
export const inboxRow = (page: Page, title: string) =>
  page.getByTestId(T.CHAT_INBOX_ROW).filter({has: page.locator(`[title="${title}"]`)})

// The second account sends `text` from its peer service, tried again while a channel made moments
// earlier is still missing from the peer's inbox (sendWithRetry).
export const sendAsSecond = async (convID: string, text: string) =>
  sendWithRetry(await peerSender(loadE2EEnv()), convID, text)

// Scrolls the inbox to its top, then down until `target` is in view: the inbox draws only the rows near
// what it shows. Fails naming `what` when it does not come into view in time.
export const scrollInboxTo = async (page: Page, target: Locator, what: string, timeoutMs = 20_000) => {
  await navigateToChat(page)
  const list = page.getByTestId(T.CHAT_INBOX_LIST)
  await list.hover()
  await page.mouse.wheel(0, -100_000)
  const deadline = Date.now() + timeoutMs
  while (!(await target.isVisible())) {
    if (Date.now() > deadline) throw new Error(`${what} is not in the inbox (scrolled for ${timeoutMs / 1000}s)`)
    await page.mouse.wheel(0, 300)
    await page.waitForTimeout(100)
  }
  await target.scrollIntoViewIfNeeded({timeout: 5_000})
}

// The inbox rows drawn as selected, by name: a big team's channel as `#channel` (its name turns
// semibold), a small conversation by its row's title. One entry while one conversation is selected.
export const selectedInboxRows = async (page: Page) =>
  page.evaluate(() => {
    type El = {getAttribute: (n: string) => string | null; textContent: string | null}
    const g = globalThis as unknown as {document: {querySelectorAll: (s: string) => ArrayLike<El>}}
    const inbox = '.inbox-hover-container'
    const channels = Array.from(
      g.document.querySelectorAll(`${inbox} .hover_background_color_blueGreyDark > .text_Body > .text_BodySemibold`)
    ).map(
      el => `#${(el.textContent ?? '').trim()}`
    )
    const small = Array.from(g.document.querySelectorAll(`${inbox} .small-row.selected [title]`)).map(
      el => el.getAttribute('title') ?? ''
    )
    return [...channels, ...small]
  })

// Reads the thread header and the selected inbox rows every 100ms for `forMs`, and returns each
// distinct reading in order, so a selection that moves and comes back still shows the move.
export const watchSelection = async (page: Page, forMs: number) => {
  const seen: Array<string> = []
  const start = Date.now()
  while (Date.now() - start < forMs) {
    const header = (await threadHeaderTitle(page).count()) ? await threadHeaderTitle(page).innerText({timeout: 1_000}) : ''
    const reading = `${header} | ${(await selectedInboxRows(page)).join(', ')}`
    if (seen.at(-1) !== reading) seen.push(reading)
    await page.waitForTimeout(100)
  }
  return seen
}

// Collects the renderer's console errors from now until stop(), less those matching `ignore`.
export const collectConsoleErrors = (page: Page, ignore: ReadonlyArray<RegExp> = []) => {
  const errors: Array<string> = []
  // A failed load names only its status; add the origin and first path segment of the resource
  // (never the rest, which can hold a folder path or a token).
  const where = (m: ConsoleMessage) => {
    try {
      const u = new URL(m.location().url)
      return ` [${u.origin}/${u.pathname.split('/')[1] ?? ''}]`
    } catch {
      return ''
    }
  }
  const onConsole = (m: ConsoleMessage) => {
    if (m.type() !== 'error') return
    errors.push(m.text().startsWith('Failed to load resource') ? `${m.text()}${where(m)}` : m.text())
  }
  page.on('console', onConsole)
  return {
    stop: () => {
      page.off('console', onConsole)
      return errors.filter(e => !ignore.some(r => r.test(e)))
    },
  }
}

// -- accounts ------------------------------------------------------------------------------------

// The signed-in user's name in the tab bar: "Hi <name>!", or the bare name when that is too long.
const signedInName = (page: Page) => page.locator('.username').first()
export const signedInAs = async (page: Page) =>
  (await signedInName(page).innerText({timeout: 5_000})).replace(/^Hi /, '').replace(/!$/, '').trim()

// Switches the app to another account signed in on this device, through the account switcher in
// the tab bar's user menu, waits for the tab bar to name it, and opens the chat tab (the switch
// lands on the People tab). A conversation the caller opens next stays open, even while the chat
// tab is still picking one for the account.
export const switchAccount = async (page: Page, username: string) => {
  if ((await signedInAs(page)) === username) return
  await signedInName(page).click({force: true, timeout: 5_000})
  // the row's name in semibold: the smaller line under it can show the same name
  const row = page
    .locator('.accountSwitcherScrollView .text_BodySemibold')
    .filter({hasText: new RegExp(`^${escapeRegExp(username)}$`)})
  await expect(row).toBeVisible({timeout: 5_000})
  // the switcher's popup ignores a choice within 100ms of showing (see messageMenu)
  await page.waitForTimeout(150)
  await clickUnoccluded(row)
  await expect(signedInName(page)).toHaveText(new RegExp(`^(Hi )?${escapeRegExp(username)}!?$`), {timeout: 30_000})
  await navigateToChat(page)
}

// -- rows ----------------------------------------------------------------------------------------

export const rowByOrdinal = (page: Page, ordinal: number) =>
  page.getByTestId(T.CHAT_MESSAGE_LIST).locator(`[data-ordinal="${ordinal}"]`)

// Waits for the row carrying `marker` to be in the DOM and returns its ordinal.
export const waitForRow = async (page: Page, marker: string, timeoutMs = 10_000) => {
  const row = page.getByTestId(T.CHAT_MESSAGE_LIST).locator('[data-ordinal]').filter({hasText: marker})
  await expect(row).toHaveCount(1, {timeout: timeoutMs})
  return Number(await row.getAttribute('data-ordinal', {timeout: timeoutMs}))
}

// Opens a message's "..." menu and returns the menu.
export const messageMenu = async (page: Page, ordinal: number) => {
  const row = rowByOrdinal(page, ordinal)
  const ellipsis = row.locator('.icon-gen-iconfont-ellipsis').first()
  const menu = page.getByTestId(T.FLOATING_MENU)
  // The row shows its "..." only while hovered, and the list ignores the pointer until 200ms after
  // its last scroll: hover again until the row takes it. A row that moves between the hover and the
  // click (the list settling after a send) loses the hover and hides its "...", so the click is
  // retried along with the hover.
  await expect(async () => {
    if (await menu.isVisible()) return
    await row.hover({timeout: 1_000})
    await expect(ellipsis).toBeVisible({timeout: 500})
    await clickUnoccluded(ellipsis, 1_000)
    await expect(menu).toBeVisible({timeout: 1_000})
  }).toPass({timeout: 10_000})
  // The popup ignores a hide within 100ms of its show (usePopup2's tooQuick guard against a
  // double toggle), and choosing an item hides it through that path: an item chosen sooner runs
  // but leaves the menu open.
  await page.waitForTimeout(150)
  return menu
}

// Closes the open floating menu with Escape. The menu's Escape handler registers a render after the
// menu shows, so an Escape pressed in that gap is dropped: press again until it closes.
export const closeMenu = async (page: Page) => {
  const menu = page.getByTestId(T.FLOATING_MENU)
  await expect(async () => {
    await page.keyboard.press('Escape')
    await expect(menu).toHaveCount(0, {timeout: 500})
  }).toPass({timeout: 5_000})
}

// -- composer ------------------------------------------------------------------------------------

export const composerInput = (page: Page) => page.getByTestId(T.CHAT_INPUT)

export const composer = {
  // where the caret is (start === end when nothing is selected)
  caret: async (page: Page) =>
    composerInput(page).evaluate(el => {
      const input = el as unknown as ElLike
      return {end: input.selectionEnd ?? 0, start: input.selectionStart ?? 0}
    }),
  focus: async (page: Page) => {
    await composerInput(page).click({timeout: 5_000})
  },
  // empties it, so a draft an earlier flow left in the conversation is not typed into
  clear: async (page: Page) => {
    await composerInput(page).click({timeout: 5_000})
    await page.keyboard.press('Meta+a')
    await page.keyboard.press('Backspace')
  },
  getText: async (page: Page) => composerInput(page).inputValue({timeout: 5_000}),
  press: async (page: Page, key: string) => {
    await composerInput(page).press(key, {timeout: 5_000})
  },
  // types key by key into the focused composer, as a user would
  type: async (page: Page, text: string) => {
    await composerInput(page).click({timeout: 5_000})
    await page.keyboard.type(text)
  },
}

export type SuggestionRow = {selected: boolean; text: string}

// The open suggestion list's rows top to bottom, each with its text and whether it is the
// highlighted one. Empty while no list is open.
export const suggestionRows = async (page: Page): Promise<Array<SuggestionRow>> =>
  page.evaluate(
    ([listID, rowID, selectedID]) => {
      type RowEl = ElLike & {innerText: string}
      const g = globalThis as unknown as PageGlobals
      const list = g.document.querySelector(`[data-testid="${listID}"]`)
      if (!list) return []
      const rows = Array.from(list.querySelectorAll(`[data-testid="${rowID}"], [data-testid="${selectedID}"]`)) as Array<RowEl>
      return rows
        .map(el => ({selected: el.getAttribute('data-testid') === selectedID, text: el.innerText, top: el.getBoundingClientRect().top}))
        .sort((a, b) => a.top - b.top)
        .map(({selected, text}) => ({selected, text}))
    },
    [T.CHAT_SUGGESTION_LIST, T.CHAT_SUGGESTION_ROW, T.CHAT_SUGGESTION_ROW_SELECTED] as const
  )

// Sends `text` from the composer and returns the ordinal of the row that shows it.
export const sendMessage = async (page: Page, text: string) => {
  const input = composerInput(page)
  await input.click({timeout: 5_000})
  await input.fill(text, {timeout: 5_000})
  await input.press('Enter', {timeout: 5_000})
  return waitForRow(page, text)
}

// -- thread search -------------------------------------------------------------------------------

export const threadSearch = (page: Page) => page.getByTestId(T.CHAT_THREAD_SEARCH)

export const openThreadSearch = async (page: Page) => {
  if (await threadSearch(page).isVisible()) return
  // the header sits in the window's drag region, so its controls need a forced click
  await page.getByTestId(T.CHAT_HEADER_SEARCH_BUTTON).click({force: true, timeout: 5_000})
  await expect(threadSearch(page)).toBeVisible({timeout: 5_000})
}

// Runs a search and waits for it to finish; returns the texts of the hit rows drawn, newest first.
// The hit list is virtualized, so a long one draws only the rows in its view: count hits with the
// status counter, not with this.
export const searchFor = async (page: Page, query: string, timeoutMs = 15_000) => {
  const input = threadSearch(page).getByTestId(T.CHAT_THREAD_SEARCH_INPUT).locator('input')
  await input.fill(query, {timeout: 5_000})
  await input.press('Enter', {timeout: 5_000})
  const hits = threadSearch(page).getByTestId(T.CHAT_THREAD_SEARCH_HIT)
  const counter = threadSearch(page).getByText(/^(No results|\d+ of \d+)$/)
  await expect(counter).toBeVisible({timeout: timeoutMs})
  // the counter shows as soon as the first hit lands, and the service streams the rest until it's done
  await expect(threadSearch(page).getByTestId(T.CHAT_THREAD_SEARCH_PROGRESS)).toHaveCount(0, {timeout: timeoutMs})
  return hits.allInnerTexts()
}

// Steps from the first hit down to the oldest (the walk wraps), as the counter's down arrow does,
// and waits for the counter to read "n of n".
export const selectOldestHit = async (page: Page) => {
  const status = threadSearch(page).getByTestId(T.CHAT_THREAD_SEARCH_STATUS)
  await expect(status.getByText(/^1 of \d+$/)).toBeVisible({timeout: 5_000})
  await clickUnoccluded(status.locator('.icon-gen-iconfont-arrow-down'))
  await expect(status.getByText(/^(\d+) of \1$/)).toBeVisible({timeout: 5_000})
}

export const selectHit = async (page: Page, index: number) => {
  await clickUnoccluded(threadSearch(page).getByTestId(T.CHAT_THREAD_SEARCH_HIT).nth(index))
}

export const closeSearch = async (page: Page) => {
  await threadSearch(page).getByText('Cancel', {exact: true}).click({timeout: 5_000})
  await expect(threadSearch(page)).toHaveCount(0, {timeout: 5_000})
}

// -- standing in for the service, and reading what the app asked of it ---------------------------
// A few flows need a notification the service only sends in conditions a test cannot arrange on
// demand (a thread gone stale while a delete waits to go out), or need to know what the app decided
// and asked for. These reach the app's own modules through the dev server's module graph: a dynamic
// import of a module's path returns the instance the app runs, so they add nothing to the app.
type RouterModule = {routeChatNotification: (action: unknown) => void}
type ChatTypesModule = {keyToConversationID: (key: string) => unknown}
type Store<S> = {getState: () => S; subscribe: (f: (s: S, prev: S) => void) => () => void}
type StaleGlobals = {__e2eStale?: {count: number; timer: ReturnType<typeof setInterval>}}

// Starts handing the app a ChatThreadsStale for the conversation every `everyMs`, as the service
// sends one when a thread changed underneath it; each makes the open thread reload. With
// `clickFirst`, the first one follows a click on that element in the same task, so its reload is
// asked for right behind whatever the click asks of the service.
export const startStaleReloads = async (page: Page, convID: string, everyMs = 100, clickFirst?: Locator) => {
  const target = clickFirst ? await clickFirst.elementHandle({timeout: 5_000}) : null
  return page.evaluate(
    async ([id, ms, el]) => {
      const router = (await import('/chat/notification-router.tsx' as string)) as RouterModule
      const types = (await import('/constants/types/chat/index.tsx' as string)) as ChatTypesModule
      const g = globalThis as unknown as StaleGlobals
      if (g.__e2eStale) clearInterval(g.__e2eStale.timer)
      const state = {count: 0, timer: setInterval(() => {}, 1 << 30)}
      clearInterval(state.timer)
      const fire = () => {
        state.count++
        // updateType 1: newactivity
        router.routeChatNotification({
          payload: {params: {updates: [{convID: types.keyToConversationID(id), updateType: 1}]}},
          type: 'chat.1.NotifyChat.ChatThreadsStale',
        })
      }
      ;(el as unknown as {click: () => void} | null)?.click()
      fire()
      state.timer = setInterval(fire, ms)
      g.__e2eStale = state
    },
    [convID, everyMs, target] as const
  )
}

// Stops the reloads startStaleReloads started, and returns how many it handed the app.
export const stopStaleReloads = async (page: Page) =>
  page.evaluate(() => {
    const g = globalThis as unknown as StaleGlobals
    if (!g.__e2eStale) return 0
    clearInterval(g.__e2eStale.timer)
    const {count} = g.__e2eStale
    g.__e2eStale = undefined
    return count
  })

export type ReselectSeen = {
  // the conversation the layout's reselect info named
  named: string
  // the watched conversation was the selection when the layout came
  whileSelected: boolean
  // what the app knew of the watched conversation then: an inbox row, and its meta's trust
  inboxRow: boolean
  meta: 'none' | 'error' | 'ok'
}
type ReselectGlobals = {__e2eReselects?: {seen: Array<ReselectSeen>; stop: () => void}}

// Records every inbox layout that carries reselect info, which conversation it names, and what the
// app knew of the watched conversation at that moment. The service adds that info to a layout
// while the conversation it last loaded is not in the inbox; a split layout moves a selection it
// names that is gone from the account.
export const watchReselects = async (page: Page, convID: string) =>
  page.evaluate(async id => {
    type Layout = {reselectInfo?: {oldConvID?: string}}
    type LayoutState = {layout?: Layout}
    const layoutMod = (await import('/chat/inbox/layout-state.tsx' as string)) as {
      getBigLayoutChannelRow: (s: LayoutState, id: string) => unknown
      getSmallLayoutRow: (s: LayoutState, id: string) => unknown
      useInboxLayoutState: Store<LayoutState>
    }
    const metaMod = (await import('/chat/inbox/metadata-store.tsx' as string)) as {
      useInboxMetadataState: Store<{metas: Map<string, {trustedState: string}>}>
    }
    const common = (await import('/constants/chat/common.tsx' as string)) as {getSelectedConversation: () => string}
    const g = globalThis as unknown as ReselectGlobals
    g.__e2eReselects?.stop()
    const seen: Array<ReselectSeen> = []
    const stop = layoutMod.useInboxLayoutState.subscribe((s, prev) => {
      if (s.layout === prev.layout || !s.layout?.reselectInfo) return
      const meta = metaMod.useInboxMetadataState.getState().metas.get(id)
      seen.push({
        inboxRow: !!(layoutMod.getSmallLayoutRow(s, id) || layoutMod.getBigLayoutChannelRow(s, id)),
        meta: !meta ? 'none' : meta.trustedState === 'error' ? 'error' : 'ok',
        named: s.layout.reselectInfo.oldConvID ?? '',
        whileSelected: common.getSelectedConversation() === id,
      })
    })
    g.__e2eReselects = {seen, stop}
  }, convID)

// Asks the service for a fresh inbox layout through the app's own refresh, waits for it, and reads
// the reselect info the layout the app now holds carries, and what the app knew of the conversation.
export const requestLayoutAndReadReselect = async (page: Page, convID: string) =>
  page.evaluate(async id => {
    type Layout = {reselectInfo?: {oldConvID?: string}}
    type LayoutState = {dispatch: {refresh: (reason: string) => Promise<void>}; layout?: Layout}
    const layoutMod = (await import('/chat/inbox/layout-state.tsx' as string)) as {
      getBigLayoutChannelRow: (s: LayoutState, id: string) => unknown
      getSmallLayoutRow: (s: LayoutState, id: string) => unknown
      useInboxLayoutState: Store<LayoutState>
    }
    const metaMod = (await import('/chat/inbox/metadata-store.tsx' as string)) as {
      useInboxMetadataState: Store<{metas: Map<string, {trustedState: string}>}>
    }
    const common = (await import('/constants/chat/common.tsx' as string)) as {getSelectedConversation: () => string}
    await layoutMod.useInboxLayoutState.getState().dispatch.refresh('e2e layout request')
    // the layout comes as a notification after the request answers
    await new Promise(resolve => setTimeout(resolve, 1_000))
    const s = layoutMod.useInboxLayoutState.getState()
    const meta = metaMod.useInboxMetadataState.getState().metas.get(id)
    const seen: ReselectSeen = {
      inboxRow: !!(layoutMod.getSmallLayoutRow(s, id) || layoutMod.getBigLayoutChannelRow(s, id)),
      meta: !meta ? 'none' : meta.trustedState === 'error' ? 'error' : 'ok',
      named: s.layout?.reselectInfo?.oldConvID ?? '',
      whileSelected: common.getSelectedConversation() === id,
    }
    return seen
  }, convID)

export const stopWatchingReselects = async (page: Page) =>
  page.evaluate(() => {
    const g = globalThis as unknown as ReselectGlobals
    const r = g.__e2eReselects
    g.__e2eReselects = undefined
    r?.stop()
    return r?.seen ?? []
  })

// The waiting keys the app holds right now (a spinner or a disabled control waits on each).
export const heldWaitingKeys = async (page: Page) =>
  page.evaluate(async () => {
    const mod = (await import('/stores/waiting.tsx' as string)) as {useWaitingState: Store<{counts: Map<string, number>}>}
    return [...mod.useWaitingState.getState().counts].filter(([, n]) => n > 0).map(([k]) => k)
  })

export type OutgoingRpc = {afterAccountChange: boolean; at: number; method: string; params: string}
const uidChangedMarker = 'e2e-signed-in-account-changed'

// Records every RPC the app sends from now until stop(), read off the dev build's RPC log in the
// renderer console, each marked with whether the signed-in account had changed by then and when the
// test saw it (Date.now()).
export const watchOutgoingRpcs = async (page: Page) => {
  const calls: Array<OutgoingRpc> = []
  let changed = false
  const onConsole = (m: ConsoleMessage) => {
    const text = m.text()
    if (text.includes(uidChangedMarker)) {
      changed = true
      return
    }
    const call = /<< OUT\s.*?\s((?:chat|keybase)\.1\.[\w.]+)\s.*?\[\+calling\] \S+ (\{.*)$/.exec(text.replace(/%[cs]/g, ' '))
    if (call) calls.push({afterAccountChange: changed, at: Date.now(), method: call[1]!, params: call[2]!})
  }
  page.on('console', onConsole)
  await page.evaluate(
    async marker => {
      const mod = (await import('/stores/current-user.tsx' as string)) as {useCurrentUserState: Store<{uid: string}>}
      const g = globalThis as unknown as {__e2eUidWatch?: () => void}
      g.__e2eUidWatch?.()
      g.__e2eUidWatch = mod.useCurrentUserState.subscribe((s, prev) => {
        if (s.uid !== prev.uid) console.log(marker)
      })
    },
    uidChangedMarker
  )
  return {
    // what was recorded so far, while it goes on recording
    seen: () => calls.slice(),
    stop: async () => {
      page.off('console', onConsole)
      await page.evaluate(() => {
        const g = globalThis as unknown as {__e2eUidWatch?: () => void}
        g.__e2eUidWatch?.()
        g.__e2eUidWatch = undefined
      })
      return calls
    },
  }
}

// Switches accounts through the app's own switch (what the account switcher's row calls), for a
// flow that must keep typing in the composer while the switch runs, which the switcher's menu
// would take the focus from.
export const startAccountSwitch = async (page: Page, username: string) => {
  const started = await page.evaluate(async u => {
    const mod = (await import('/stores/config.tsx' as string)) as {
      useConfigState: {getState: () => {dispatch: {switchToAccount: (u: string) => unknown}}}
    }
    return !!mod.useConfigState.getState().dispatch.switchToAccount(u)
  }, username)
  if (!started) throw new Error(`the app would not switch to ${username}`)
}

// The conversation the app has selected, every 100ms for `forMs`: each distinct one in order.
export const watchSelectedConversation = async (page: Page, forMs: number) =>
  page.evaluate(async ms => {
    const common = (await import('/constants/chat/common.tsx' as string)) as {getSelectedConversation: () => string}
    const seen: Array<string> = []
    for (const until = Date.now() + ms; Date.now() < until; ) {
      const now = common.getSelectedConversation()
      if (seen.at(-1) !== now) seen.push(now)
      await new Promise(resolve => setTimeout(resolve, 100))
    }
    return seen
  }, forMs)

// What has the page's focus: its testID, and for a text field its value and caret.
export const focusedElement = async (page: Page) =>
  page.evaluate(() => {
    type Field = {getAttribute: (n: string) => string | null; selectionEnd?: number | null; selectionStart?: number | null; value?: string}
    const g = globalThis as unknown as {document: {activeElement: Field | null}}
    const el = g.document.activeElement
    return {
      end: el?.selectionEnd ?? null,
      start: el?.selectionStart ?? null,
      testID: el?.getAttribute('data-testid') ?? null,
      value: typeof el?.value === 'string' ? el.value : null,
    }
  })

// The app's navigation state as JSON, with every thread search param taken out, and whether any
// route had one: two readings that differ only by an open search compare equal.
export const navigationWithoutSearch = async (page: Page) =>
  page.evaluate(async () => {
    const mod = (await import('/constants/router.tsx' as string)) as {getRootState: () => unknown}
    let hadSearch = false
    const json = JSON.stringify(mod.getRootState(), (k, v: unknown) => {
      if (k === 'threadSearch') {
        if (v !== undefined) hadSearch = true
        return undefined
      }
      return v
    })
    return {hadSearch, json}
  })

// Whether every image and video inside `box` that is in view has drawn its content: an image
// decoded, a video with a frame to show. False while `box` shows none.
export const mediaInViewLoaded = async (box: Locator) =>
  box.evaluate(node => {
    type Media = {
      complete?: boolean
      getBoundingClientRect: () => {bottom: number; top: number}
      naturalWidth?: number
      readyState?: number
      tagName: string
    }
    const el = node as unknown as {getBoundingClientRect: () => {bottom: number; top: number}; querySelectorAll: (s: string) => ArrayLike<Media>}
    const view = el.getBoundingClientRect()
    const inView = Array.from(el.querySelectorAll('img, video')).filter(m => {
      const r = m.getBoundingClientRect()
      return r.bottom > view.top && r.top < view.bottom
    })
    return (
      inView.length > 0 &&
      inView.every(m => (m.tagName === 'VIDEO' ? (m.readyState ?? 0) >= 2 : !!m.complete && (m.naturalWidth ?? 0) > 0))
    )
  })

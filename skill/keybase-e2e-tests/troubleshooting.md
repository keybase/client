# Diagnosing e2e failures

Read this before blaming the app for a failed flow. Each entry is a symptom that has looked like an app bug and wasn't.

## Desktop

- **A click lands on the wrong screen, or times out with "intercepts pointer events".** Playwright clicks the element's centre, and `isVisible()` does not check occlusion (a node behind a modal counts as visible). Check what owns the centre with `document.elementFromPoint(cx, cy)` before touching app code. Fixes: `clickUnoccluded` (`helpers/chat.ts`); a `position` inside the target when its centre is a nested link (a bot row's centre is its "by <owner>" link); the clickable wrapper of an input that is `pointerEvents="none"` on purpose (the "Search people" recipient inputs).
- **A click misses right after a page loads.** Playwright's stability check is two animation frames, so a reflow after that moves the target out from under the click. Poll `boundingBox()` until it stops changing (`settles` in `flows/teams-modals.test.ts`), or `waitSteady`.
- **A tab's content never shows.** Views that remember the last tab (a team page) open where an earlier test left them. Click the tab the test names.
- **`the new folder row ... Expected: 1 Received: 0` in a Files flow.** The Files list is virtualized and a new name sorts last, so leftover folders push it out of the DOM. The sweep only lists a stamped KBFS directory that is not empty (`listOnly` in `accounts/sweep-lib.ts`), so every failed Files run leaves one more. Count the `e2e-*` entries in `keybase fs ls /keybase/private/$KB_SMOKE_USER` and remove dead runs' stamped folders with `keybase fs rm -r`. The failure screenshot can be taken after the test's cleanup, so it shows a list without the folder.
- **`ERROR CODE 2501 - rate limit violation` on chat calls.** Several full desktop runs within about 15 minutes use up the server's chat rate limit. Wait out the window; `ensureChatData` waits on it by itself.
- **The window goes blank** (renderer console: `main2.desktop load failed: Failed to fetch dynamically imported module`). Causes seen: Vite re-optimizing dependencies after `yarn.lock` changed; a hot reload of an edit that changes a component's hooks or re-creates a React context; a checkout, merge or rebase under the running dev server; the dev server dropping out on its own. Don't edit app code, change dependencies or switch branches while a run drives the app. To recover: stop the app, `rm -rf node_modules/.vite`, relaunch with `node tests/e2e/electron/launch-app.mts`, and confirm a reload comes back clean. Release runs have a renderer watchdog (`electron/watchdog.ts`); targeted runs don't, so check the window yourself after one.

## iOS

- **Step screenshots are all black** (identical small PNGs) while the flows pass. The app's screen protector is on (Settings > Screen protector, `ui.screenprotector` in the app's GUI config). It blanks WebDriverAgent's screenshots of the Keybase window, while `xcrun simctl io screenshot` still shows the app, so the render phase looks fine. A black step frame says nothing about the app: turn the protector off.
- **"the app hung: its main thread was stuck in UIKit's accessibility snapshot" right after an account switch.** XCUITest tree queries while the account switcher sheet slides in over the header that the switch rebuilds. Detect the switcher by route (`screenName()`, `gate/screens.ts`) and let the sheet settle before any tree query. An attached lldb unsticks the hang, so a run under a debugger can pass falsely.
- **A change under test seems to have no effect** (a mutation passes). A direct `yarn test:e2e:ios:flows` run attaches to the app already running (`noReset`) and can run JS bundled before the edit. Terminate the app (`xcrun simctl terminate <udid> keybase.ios`) with Metro up so the session loads a fresh bundle, and confirm the new JS loaded (a sentinel change you can see) before trusting the result. The release relaunches the app onto its own Metro.
- **A testID that exists in `test-ids.ts` is never found.** See the mobile-branch gotcha in SKILL.md: check the component's `isMobile` / `.native` branch renders it before suspecting the selector.

## Both

- **Chat seeding, login or device flows fail together.** The Keybase API returns 502s for minutes at a time. Before calling it an app bug, grep the service log (`KB_E2E_SERVICE_LOG`) for `status="50`.

/* Vite bundler for the desktop (electron) app renderer + remote windows.
 *
 * Replaces desktop/webpack.config.mts. The node (main) and preload targets are
 * built separately (see desktop/vite.node.ts, consumed by the yarn-helper dev
 * orchestrator and package.desktop.mts) because they are node/electron targets,
 * not part of this web module graph.
 */
import react from '@vitejs/plugin-react'
import path from 'node:path'
import {createRequire} from 'node:module'
import {fileURLToPath} from 'node:url'
import {defineConfig, type Plugin} from 'vite'
import {visualCoveragePlugin} from './tests/e2e/visual/coverage/vite-plugin.mts'

const require = createRequire(import.meta.url)
const rootDir = path.dirname(fileURLToPath(import.meta.url))
const distDir = path.resolve(rootDir, 'desktop/dist')
// CJS empty: only ever reached via alias + optimizeDeps (pre-bundled → browser-safe
// + CJS interop for arbitrary named imports).
const emptyModulePath = path.resolve(rootDir, 'desktop/empty-module.js')
// ESM empty: safe to serve directly in dev (resolveAssetSource, native-file fallback).
const emptyEsmPath = path.resolve(rootDir, 'desktop/empty-esm.js')
const ignoredModules = require('./ignored-modules') as Array<string>

export const devServerPort = 4000
export const devOrigin = `http://localhost:${devServerPort}`
const remoteDebugURL = 'http://localhost:8097'
// Chromium major shipped with our Electron; bump it with electron.
const chromiumVersion = 152

// Packages in ignored-modules that need a REAL desktop stub (not an empty module),
// because renderer code imports their exports (e.g. @react-navigation/elements).
const stubbedModules: Record<string, string> = {
  'react-native-safe-area-context': path.resolve(rootDir, 'desktop/stubs/react-native-safe-area-context.js'),
  '@react-native-picker/picker': path.resolve(rootDir, 'desktop/stubs/react-native-picker.js'),
}

// Directories whose native.js / gif / png / jpg assets are null-loaded on desktop.
const nullLoadedAssetDirectories = [
  path.resolve(
    rootDir,
    'node_modules/@react-navigation/native-stack/node_modules/@react-navigation/elements/lib/module/assets'
  ),
  path.resolve(rootDir, 'node_modules/@react-navigation/elements/lib/module/assets'),
  path.resolve(rootDir, 'images/icons'),
]
const imagesMockDir = path.resolve(rootDir, 'images/mock')

export const makeDefines = (isDev: boolean, isHot: boolean, isProfile: boolean, fileSuffix: string) => ({
  __FILE_SUFFIX__: JSON.stringify(fileSuffix),
  __PROFILE__: JSON.stringify(isProfile),
  __DEV__: JSON.stringify(isDev),
  __HOT__: JSON.stringify(isHot),
  __VERSION__: isDev ? JSON.stringify('Development') : JSON.stringify(process.env['APP_VERSION']),
  isMobile: JSON.stringify(false),
  isElectron: JSON.stringify(true),
  isAndroid: JSON.stringify(false),
  isIOS: JSON.stringify(false),
  global: 'globalThis',
  'process.env.NODE_DEBUG': JSON.stringify(process.env['NODE_DEBUG']),
  'process.env.NODE_ENV': JSON.stringify(isDev ? 'development' : 'production'),
})

// react-native$ -> react-native-web (exact), desktop stubs, then every ignored
// module -> null-module.js, and finally '@' -> shared root. Vite/@rollup alias
// matches in array order (first match wins), so stubs must precede the null
// entries and '@' (most general) must come last.
type AliasEntry = {find: string | RegExp; replacement: string}

const escapeRe = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')

// The visual gate's fixture runtime is dev-only: a production build resolves the app
// entries' import of it to the empty module (metro.config.js does the same for the phone).
export const devOnlyAlias = (isDev: boolean): Array<AliasEntry> =>
  isDev ? [] : [{find: /^@\/tests\/e2e\/visual\/fixtures\/runtime(\.ts)?$/, replacement: emptyModulePath}]

export const makeAlias = (isDev = true): Array<AliasEntry> => {
  const entries: Array<AliasEntry> = [
    ...devOnlyAlias(isDev),
    // Point at react-native-web's CommonJS entry (not its ESM `module` build): the
    // ESM build is strictly checked by rolldown and genuinely lacks mobile-only
    // names (e.g. ActionSheetIOS) that desktop code imports but only uses behind
    // isMobile. CJS interop yields `undefined` for those, matching webpack.
    {
      find: /^react-native$/,
      replacement: path.resolve(rootDir, 'node_modules/react-native-web/dist/cjs/index.js'),
    },
    ...Object.entries(stubbedModules).map(([find, replacement]) => ({find, replacement})),
    {find: 'react-native/Libraries/Image/resolveAssetSource', replacement: emptyEsmPath},
    // Null out ignored modules and every subpath. Uses a whole-specifier regex
    // (not a string prefix): a string alias would append the leftover subpath
    // (e.g. 'react-native-screens/experimental' -> 'null-module.js/experimental'),
    // which is why webpack had to sort these longest-first. Regex replace matches
    // the entire id, so no subpath is appended.
    ...ignoredModules
      .filter(m => !(m in stubbedModules))
      .map(name => ({find: new RegExp(`^${escapeRe(name)}(/.*)?$`), replacement: emptyModulePath})),
    {find: '@', replacement: rootDir},
  ]
  return entries
}

// Pre-bundle every native-only package (nulled ones resolve via alias to
// empty-module, stubbed ones to their desktop stub). Both are CJS, and the Vite
// dev server can't see named exports on un-optimized local CJS files; as
// optimized needsInterop deps their named imports resolve (undefined for empties,
// the real stub values for stubs).
// Every nulled/stubbed bare package, pre-bundled by optimizeDeps so they resolve
// (via alias) to the CJS empty-module / desktop stub as browser-safe needsInterop
// deps rather than raw CJS files served to the browser.
const optimizeIncludes = [
  ...new Set([...ignoredModules.filter(m => !(m in stubbedModules)), ...Object.keys(stubbedModules)]),
]

// Null-load native/ios/android source files (they use @/ imports babel can't
// transform, and pull in native-only deps) and the ignored packages, plus the
// react-navigation asset dirs + images/icons, and (prod only) images/mock jpgs.
//
// Redirected to the CJS empty module with syntheticNamedExports so that
// `import {Foo} from './x.native'` / `import {addNotificationRequest} from
// 'react-native-kb'` resolve Foo to undefined instead of erroring on a missing
// named export. The prod rolldown build tolerates this via CJS interop; the Vite
// dev server strict-checks named exports, so syntheticNamedExports is what makes
// dev accept them. Mirrors webpack's null-loader behavior.
export const emptyFileModulesPlugin = (isDev: boolean): Plugin => {
  // The dev server (command 'serve') can serve the self-contained lenient ESM
  // empty; the build (rolldown, command 'build') needs the CJS empty for missing
  // named-import interop. Note isDev is true for both `vite build --mode
  // development` and the dev server, so it can't distinguish them.
  let isServe = false
  return {
  name: 'kb-empty-file-modules',
  enforce: 'pre',
  configResolved(config) {
    isServe = config.command === 'serve'
  },
  async resolveId(source, importer) {
    const clean = source.split('?')[0] ?? source
    // An explicit `.native`/`.ios`/`.android` import (e.g. '@/common-adapters/
    // portal.native') is only used in isMobile branches (dead on desktop), but its
    // named exports must still resolve. Redirect to the base module (strip the
    // platform suffix) so they resolve to the real desktop impl; fall back to the
    // empty module if there is no base.
    const nativeExt = clean.match(/^(.*)\.(native|ios|android)(\.(ts|js)x?)?$/)
    if (nativeExt) {
      // Prefer the desktop/base module (portal.native -> portal) so named exports
      // resolve to the real desktop impl. If there is no base (native-only file),
      // null it to empty-esm — processing the .native file itself is unsafe because
      // some have top-level native side effects (e.g. Animated.createAnimatedComponent).
      // empty-esm's `export *` keeps named imports lenient in dev + build.
      const base = nativeExt[1]!
      const resolved = await this.resolve(base, importer, {skipSelf: true})
      // Dev: self-contained lenient ESM (browser-safe + skips named-export check).
      // Build: CJS empty (rolldown tolerates missing named imports via interop; the
      // dev ESM's `export *` from an empty module would be strict-checked by rolldown).
      return resolved ?? (isServe ? emptyEsmPath : emptyModulePath)
    }
    // Nulled bare packages are handled by resolve.alias -> empty-module.js +
    // optimizeDeps (pre-bundled, browser-safe, CJS-interop for named imports).
    // Intercepting them here instead would serve the raw CJS file to the browser.
    return null
  },
  load(id) {
    const clean = id.split('?')[0] ?? id
    if (!isDev && clean.startsWith(imagesMockDir) && clean.endsWith('.jpg')) {
      return 'export default ""'
    }
    for (const dir of nullLoadedAssetDirectories) {
      if (clean.startsWith(dir) && /\.(native\.js|gif|png|jpg)$/.test(clean)) {
        return 'export default ""'
      }
    }
    return null
  },
  }
}

const joinCsp = (sources: Array<string | false | undefined>, separator = ' ') =>
  sources.filter(Boolean).join(separator)

// Local files reach the renderer through this scheme; keep in sync with
// util/file-url.tsx (a .tsx module the config can't import). CSP source
// expressions want the trailing colon.
const localFileCspSource = 'kbfile:'

// The service's local http servers listen on 127.0.0.1 on random ports: avatars (/av), chat
// attachments, emoji, unfurls and giphy (/at), map images (/map), all three on one port, and KBFS
// (/files/...) on another. A path without a trailing slash matches only that path, one with a slash
// is a prefix, and the query string is never matched. A redirect target is matched on scheme, host
// and port only, so any path on 127.0.0.1 passes after a redirect.
const localServer = 'http://127.0.0.1:*'
const avatarSrc = `${localServer}/av`
const chatSrc = `${localServer}/at`
const mapSrc = `${localServer}/map`
const kbfsSrc = `${localServer}/files/`

// The main window embeds previews and plays local media. Remote windows (menubar, tracker, pinentry,
// unlock folders) only show the app's own page and images: avatars and the tracker's proof icons.
// Trusted Types is enforced in the builds loaded through the app scheme (cold dev and prod), not on
// the hot dev server.
const makeCsp = (isDev: boolean, isHot: boolean, isMain: boolean) =>
  joinCsp(
    [
      "default-src 'none'",
      "base-uri 'none'",
      "form-action 'none'",
      // PDF previews: an <embed> of the PDF, which the built-in viewer then loads in a frame
      isMain && `object-src ${joinCsp([chatSrc, kbfsSrc])}`,
      isMain && `frame-src ${joinCsp([chatSrc, kbfsSrc])}`,
      `font-src ${joinCsp(["'self'", isDev && devOrigin])}`,
      isMain && `media-src ${joinCsp([chatSrc, kbfsSrc, localFileCspSource])}`,
      `img-src ${joinCsp([
        "'self'",
        avatarSrc,
        'https://keybase.io/',
        isDev && devOrigin,
        ...(isMain
          ? [
              chatSrc,
              mapSrc,
              kbfsSrc,
              localFileCspSource,
              'data:',
              'https://pbs.twimg.com/',
              'https://avatars.githubusercontent.com/',
              'https://s3.amazonaws.com/keybase_processed_uploads/',
            ]
          : []),
      ])}`,
      // Vite emits app CSS as external <link> stylesheets (webpack's style-loader
      // inlined them), so 'self'/dev-origin must be allowed, not just 'unsafe-inline'.
      `style-src ${joinCsp(["'self'", "'unsafe-inline'", isDev && devOrigin])}`,
      // In dev the renderer is the Vite ESM graph served from devOrigin, and
      // @vitejs/plugin-react injects an inline refresh preamble, so we need
      // 'unsafe-inline'/'unsafe-eval' + the dev origin. Prod stays strict.
      `script-src ${joinCsp(
        isDev ? ["'self'", devOrigin, remoteDebugURL, "'unsafe-inline'", "'unsafe-eval'"] : ["'self'"]
      )}`,
      // KBFS text previews are read with XHR
      `connect-src ${joinCsp([
        "'self'",
        isMain && kbfsSrc,
        isDev && devOrigin,
        isDev && `ws://localhost:${devServerPort}`,
        isDev && 'ws://localhost:8097',
      ])}`,
      !isHot && "require-trusted-types-for 'script'",
      // google-libphonenumber's bundled Closure library creates this policy when it loads; it is
      // never exported. kb-pdf-preview is common-adapters/pdf-embed.desktop.tsx. No other policy may
      // be created
      !isHot && 'trusted-types goog#html kb-pdf-preview',
    ],
    ';\n '
  )

// Inject CSP <meta> into every html shell, plus the react-devtools <script> into
// the main window in dev. The shells keep their source paths in the output
// (desktop/renderer/main.html, desktop/remote/remote.html) so Vite's relative
// asset URLs stay correct; html-root.desktop.tsx loads those same paths.
const htmlPlugin = (isDev: boolean, isHot: boolean): Plugin => ({
  name: 'kb-html',
  transformIndexHtml: {
    order: 'pre',
    handler(html, ctx) {
      const isMain = path.relative(rootDir, ctx.filename) === path.join('desktop', 'renderer', 'main.html')
      const csp = `<meta charset="utf-8">\n    <meta http-equiv="Content-Security-Policy" content="${makeCsp(isDev, isHot, isMain)}">`
      const devtools = isDev && isMain ? `\n    <script src="${remoteDebugURL}"></script>` : ''
      return html.replace('<!--kb-csp-->', csp + devtools)
    },
  },
})

// `compiler` runs oxc-transform-react, the Rust port of react-compiler. Metro, jest and
// lint:bailouts still use babel-plugin-react-compiler, so the two ports must stay in
// agreement. Without the compiler, un-memoized values cause effect loops.
// Platform globals come from the Vite `define`,
// '@' from resolve.alias.
export const makeReactPlugins = () => [react({compiler: true})]

export const sharedResolve = {
  alias: makeAlias(),
  extensions: [
    '.desktop.tsx',
    '.desktop.ts',
    '.desktop.js',
    '.web.js',
    '.mjs',
    '.js',
    '.jsx',
    '.tsx',
    '.ts',
    '.json',
  ],
}

export default defineConfig(({mode}) => {
  const isDev = mode !== 'production'
  const isHot = isDev && !!process.env['HOT']
  const isProfile = !isDev && !!process.env['PROFILE']
  const fileSuffix = isDev ? '.dev' : isProfile ? '.profile' : ''

  return {
    root: rootDir,
    // Only the hot dev server loads the renderer over an http origin (base '/').
    // Cold dev builds + prod are loaded through the app scheme (relative base).
    base: isHot ? '/' : './',
    define: makeDefines(isDev, isHot, isProfile, fileSuffix),
    resolve: {...sharedResolve, alias: makeAlias(isDev)},
    plugins: [
      emptyFileModulesPlugin(isDev),
      // the visual gate's opt-in call-site coverage (tests/e2e/visual/coverage)
      ...(isDev && process.env['KB_VISUAL_COVERAGE'] === '1' ? [visualCoveragePlugin()] : []),
      ...makeReactPlugins(),
      htmlPlugin(isDev, isHot),
    ],
    server: {
      port: devServerPort,
      strictPort: true,
      host: 'localhost',
      // e2e runs write their reports under tests/results; a change there must not reload the app
      // the run is driving
      watch: {ignored: ['**/tests/results/**']},
    },
    // Force the nulled native packages to be pre-bundled (they resolve to the CJS
    // empty-module via alias). The Vite dev server strict-checks named exports on
    // un-optimized modules, so `import {addNotificationRequest} from
    // 'react-native-kb'` would otherwise fail; as optimized needsInterop deps,
    // arbitrary named imports resolve to undefined. Prod (rolldown) tolerates it
    // via CJS interop regardless.
    optimizeDeps: {
      include: optimizeIncludes,
    },
    css: {
      transformer: 'lightningcss',
      lightningcss: {targets: {chrome: chromiumVersion << 16}},
    },
    build: {
      outDir: distDir,
      emptyOutDir: true,
      target: `chrome${chromiumVersion}`,
      sourcemap: true,
      minify: !isDev,
      rolldownOptions: {
        input: {
          main: path.resolve(rootDir, 'desktop/renderer/main.html'),
          remote: path.resolve(rootDir, 'desktop/remote/remote.html'),
        },
      },
    },
  }
})

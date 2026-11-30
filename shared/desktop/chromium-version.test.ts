import {execFileSync} from 'node:child_process'
import fs from 'node:fs'
import {createRequire} from 'node:module'
import {chromiumVersion} from './chromium-version'

// Packaging installs with --ignore-scripts, which skips the Electron download, so the build can't
// read the version from the binary; this checks the constant wherever the binary is installed.
const electronPath = createRequire(__filename)('electron') as string
const hasElectron = fs.existsSync(electronPath)

;(hasElectron ? test : test.skip)('chromiumVersion matches the installed Electron', () => {
  const chrome = execFileSync(electronPath, ['-p', 'process.versions.chrome'], {
    encoding: 'utf8',
    env: {...process.env, ELECTRON_RUN_AS_NODE: '1'},
  }).trim()
  expect(Number(chrome.split('.')[0])).toBe(chromiumVersion)
})

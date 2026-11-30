import {execFileSync} from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import {chromiumVersion} from './chromium-version'

// Local only: runs where `yarn` downloaded the Electron binary, and skips where it is absent (CI,
// packaging's --ignore-scripts installs). Finds the binary itself: requiring 'electron' downloads it.
const electronDir = path.dirname(require.resolve('electron/package.json'))
const pathFile = path.join(electronDir, 'path.txt')
const electronPath = fs.existsSync(pathFile)
  ? path.join(electronDir, 'dist', fs.readFileSync(pathFile, 'utf8'))
  : undefined

;(electronPath && fs.existsSync(electronPath) ? test : test.skip)(
  'chromiumVersion matches the installed Electron',
  () => {
    const chrome = execFileSync(electronPath ?? '', ['-p', 'process.versions.chrome'], {
      encoding: 'utf8',
      env: {...process.env, ELECTRON_RUN_AS_NODE: '1'},
    }).trim()
    expect(Number(chrome.split('.')[0])).toBe(chromiumVersion)
  }
)

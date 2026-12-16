import {execFile} from 'child_process'
import fs from 'fs'
import path from 'path'
import {setTimeout as delay} from 'timers/promises'
import {promisify} from 'util'
import type {FSKitRequest} from '@/util/electron'
import type {FSKitStatus} from '@/constants/types/fs'

const run = promisify(execFile)

const openSettings = async (helper: string) => {
  try {
    await run(helper, ['--settings'])
  } catch {
    // Fall back to the parent pane if FSKit can't open the extension list.
    await run('/usr/bin/open', ['x-apple.systempreferences:com.apple.LoginItems-Settings.extension'])
  }
}

const unavailableMount = new Set([
  'ENOENT', 'EACCES', 'EIO', 'ENOTCONN', 'ENXIO', 'ENODEV', 'ESTALE', 'ETIMEDOUT', 'EINVAL', 'EPIPE',
])
// A dead mount may still have cached attributes. Read one byte from the
// uncached virtual file to verify that KBFS is answering requests.
const mounted = async (dir: string) => {
  try {
    const marker = path.join(dir, '.kbfs_error')
    if (!(await fs.promises.stat(marker)).isFile()) return false
    const file = await fs.promises.open(marker, 'r')
    try {
      await file.read(Buffer.alloc(1), 0, 1, 0)
      return true
    } finally {
      await file.close()
    }
  } catch (error) {
    if (typeof error === 'object' && error && 'code' in error) {
      if (typeof error.code === 'string' && unavailableMount.has(error.code)) return false
    }
    throw error
  }
}

export const handleFSKit = async (
  resources: string,
  {action, mountDir}: FSKitRequest
): Promise<FSKitStatus> => {
  const bin = path.resolve(resources, '../SharedSupport/bin')
  const extension = path.resolve(resources, '../Extensions/KeybaseFS.appex')
  const helper = path.join(bin, 'keybase-fskit')
  if (!path.isAbsolute(mountDir)) throw new Error('Missing Keybase mount directory')
  if (action === 'settings') await openSettings(helper)
  if (await mounted(mountDir)) return 'mounted'
  if (!fs.existsSync(extension) || !fs.existsSync(helper)) return 'unavailable'

  // KBFS connects to the service before macOS finishes mounting. Give the
  // volume a chance to appear before asking about this app's registration.
  if (action === 'initialStatus') {
    const intervalMs = 250
    for (let elapsed = 0; elapsed < 3000; elapsed += intervalMs) {
      await delay(intervalMs)
      if (await mounted(mountDir)) return 'mounted'
    }
  }

  const {stdout} = await run(helper, [extension])
  const status = stdout.trim()
  if (status !== 'enabled' && status !== 'disabled' && status !== 'unregistered') {
    throw new Error('Unexpected KeybaseFS status')
  }
  if (action === 'install' && status !== 'enabled') {
    if (status === 'unregistered') await run('/usr/bin/pluginkit', ['-a', extension])
    await openSettings(helper)
  } else if ((action === 'install' || action === 'resume') && status === 'enabled') {
    // KBFS may have started before the user granted permission. Retry only
    // the mount directory and KBFS, without installing a kernel extension.
    await run(path.join(bin, 'keybase'), ['install', '--components=mountdir,kbfs'])
    for (let i = 0; i < 20; ++i) {
      if (await mounted(mountDir)) return 'mounted'
      await delay(500)
    }
    throw new Error('KeybaseFS did not mount')
  }
  return status
}

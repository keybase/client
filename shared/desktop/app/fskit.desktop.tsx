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

// The mount directory can exist even after a failed mount. Check the same
// virtual file as the service's WaitForMounts, without requiring a redirector.
const mounted = async (dir: string) => {
  try {
    return (await fs.promises.stat(path.join(dir, '.kbfs_error'))).isFile()
  } catch (error) {
    if (typeof error === 'object' && error && 'code' in error) {
      if (error.code === 'ENOENT' || error.code === 'EACCES') return false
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

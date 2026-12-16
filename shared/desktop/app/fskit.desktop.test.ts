/// <reference types="jest" />
import fs from 'fs'
import os from 'os'
import path from 'path'
import {handleFSKit} from './fskit.desktop'

const mockDelay = jest.fn<Promise<void>, [number]>()
jest.mock('timers/promises', () => ({setTimeout: async (ms: number) => mockDelay(ms)}))

// Keep all registration, settings and service commands off the test host.
const mockRun = jest.fn<string, [string, string[]]>()
jest.mock('child_process', () => ({
  execFile: (file: string, args: string[], done: (error: Error | null, result?: {stdout: string}) => void) => {
    done(null, {stdout: mockRun(file, args)})
  },
}))

const root = fs.mkdtempSync(path.join(os.tmpdir(), 'keybase-fskit-'))
const resources = path.join(root, 'Resources')
const extension = path.join(root, 'Extensions', 'KeybaseFS.appex')
const bin = path.join(root, 'SharedSupport', 'bin')
const helper = path.join(bin, 'keybase-fskit')
const mountDir = path.join(root, 'Keybase (test)')
const marker = path.join(mountDir, '.kbfs_error')

beforeEach(() => {
  mockDelay.mockReset().mockResolvedValue(undefined)
  mockRun.mockReset().mockReturnValue('')
  fs.mkdirSync(bin, {recursive: true})
  fs.writeFileSync(helper, '')
  fs.mkdirSync(extension, {recursive: true})
  fs.mkdirSync(mountDir, {recursive: true})
})
afterEach(() => fs.rmSync(marker, {force: true}))
afterAll(() => fs.rmSync(root, {recursive: true, force: true}))

test('the initial check notices a late mount without prompting or starting KBFS', async () => {
  let elapsed = 0
  mockDelay.mockImplementation(async ms => {
    elapsed += ms
    if (elapsed >= 1500) await fs.promises.writeFile(marker, '')
  })
  await expect(handleFSKit(resources, {action: 'initialStatus', mountDir})).resolves.toBe('mounted')
  expect(elapsed).toBe(1500)
  expect(mockRun).not.toHaveBeenCalled()
})

test('only the initial check waits for a missing mount before reporting registration', async () => {
  mockRun.mockReturnValue('unregistered\n')
  await expect(handleFSKit(resources, {action: 'initialStatus', mountDir})).resolves.toBe('unregistered')
  expect(mockDelay.mock.calls.reduce((sum, [ms]) => sum + ms, 0)).toBe(3000)
  mockDelay.mockClear()
  await expect(handleFSKit(resources, {action: 'status', mountDir})).resolves.toBe('unregistered')
  expect(mockDelay).not.toHaveBeenCalled()
  expect(mockRun.mock.calls).toEqual([[helper, [extension]], [helper, [extension]]])
})

test('install registers just this copy and opens File System Extensions', async () => {
  mockRun.mockReturnValueOnce('unregistered\n')
  await handleFSKit(resources, {action: 'install', mountDir})
  expect(mockRun.mock.calls).toEqual([
    [helper, [extension]],
    ['/usr/bin/pluginkit', ['-a', extension]],
    [helper, ['--settings']],
  ])
})

test('an installed extension needs approval only, and returning without it does not reopen Settings', async () => {
  mockRun.mockReturnValue('disabled\n')
  await handleFSKit(resources, {action: 'install', mountDir})
  await handleFSKit(resources, {action: 'resume', mountDir})
  expect(mockRun.mock.calls).toEqual([[helper, [extension]], [helper, ['--settings']], [helper, [extension]]])
})

test('approval starts only the mount directory and KBFS, then checks for a real mount', async () => {
  mockRun.mockReturnValueOnce('enabled\n').mockImplementationOnce(() => {
    fs.writeFileSync(marker, '')
    return ''
  })
  await expect(handleFSKit(resources, {action: 'resume', mountDir})).resolves.toBe('mounted')
  expect(mockRun.mock.calls).toEqual([
    [helper, [extension]],
    [path.join(bin, 'keybase'), ['install', '--components=mountdir,kbfs']],
  ])
})

test('an existing mount needs no registration or restart', async () => {
  fs.writeFileSync(marker, '')
  await expect(handleFSKit(resources, {action: 'initialStatus', mountDir})).resolves.toBe('mounted')
  await expect(handleFSKit(resources, {action: 'install', mountDir})).resolves.toBe('mounted')
  expect(mockDelay).not.toHaveBeenCalled()
  expect(mockRun).not.toHaveBeenCalled()
})

test.each(['EIO', 'ENOTCONN', 'ENXIO', 'ESTALE', 'ETIMEDOUT', 'EINVAL'])(
  'Try again can restart KBFS after a failed mount probe (%s)',
  async code => {
    const stat = jest.spyOn(fs.promises, 'stat').mockRejectedValueOnce(Object.assign(new Error(code), {code}))
    try {
      mockRun.mockReturnValueOnce('enabled\n').mockImplementationOnce(() => {
        fs.writeFileSync(marker, '')
        return ''
      })
      await expect(handleFSKit(resources, {action: 'install', mountDir})).resolves.toBe('mounted')
      expect(mockRun.mock.calls).toEqual([
        [helper, [extension]],
        [path.join(bin, 'keybase'), ['install', '--components=mountdir,kbfs']],
      ])
    } finally {
      stat.mockRestore()
    }
  }
)

test('cached marker attributes do not hide a dead mount', async () => {
  fs.writeFileSync(marker, '')
  const open = jest.spyOn(fs.promises, 'open').mockRejectedValueOnce(Object.assign(new Error(), {code: 'EPIPE'}))
  try {
    mockRun.mockReturnValueOnce('enabled\n')
    await expect(handleFSKit(resources, {action: 'status', mountDir})).resolves.toBe('enabled')
    expect(mockRun.mock.calls).toEqual([[helper, [extension]]])
  } finally {
    open.mockRestore()
  }
})

test('managing an active extension falls back to Login Items if FSKit cannot open the pane', async () => {
  fs.writeFileSync(marker, '')
  mockRun.mockImplementationOnce(() => {
    throw new Error('Settings unavailable')
  })
  await handleFSKit(resources, {action: 'settings', mountDir})
  expect(mockRun.mock.calls).toEqual([
    [helper, ['--settings']],
    ['/usr/bin/open', ['x-apple.systempreferences:com.apple.LoginItems-Settings.extension']],
  ])
})

test('a build without the helper does not try to install anything', async () => {
  fs.unlinkSync(helper)
  await expect(handleFSKit(resources, {action: 'install', mountDir})).resolves.toBe('unavailable')
  expect(mockRun).not.toHaveBeenCalled()
})

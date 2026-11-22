/* global chrome */
// Real implementations of the Agent's dependencies on top of Chrome APIs.

const LOCK_URL = 'lock.html'

export const storage = {
  managed: () => chrome.storage.managed.get(null),
  get: (keys) => chrome.storage.local.get(keys),
  set: (obj) => chrome.storage.local.set(obj),
  remove: (keys) => chrome.storage.local.remove(keys),
}

export const system = {
  cpu: () => chrome.system.cpu.getInfo(),
  memory: () => chrome.system.memory.getInfo(),
}

export const tabs = {
  list: () => chrome.tabs.query({}),
}

/**
 * Lock = a fullscreen extension window that takes focus back whenever it is
 * lost and reopens if closed. A deterrent, not a security boundary: ChromeOS
 * gives extensions no way to block the keyboard or the shelf.
 */
export const lock = {
  async set(locked, message) {
    await chrome.storage.local.set({ lock: { locked, message } })
    if (locked) await openLockWindow()
    else await closeLockWindow()
  },
  async isLocked() {
    const { lock: l } = await chrome.storage.local.get('lock')
    return !!l?.locked
  },
  /** Re-apply the stored state (service worker restart, reboot). */
  async restore() {
    if (await lock.isLocked()) await openLockWindow()
  },
}

async function lockWindowId() {
  const { lock_window: id } = await chrome.storage.session.get('lock_window')
  if (id === undefined) return undefined
  try {
    await chrome.windows.get(id)
    return id
  } catch {
    return undefined
  }
}

async function openLockWindow() {
  const existing = await lockWindowId()
  if (existing !== undefined) {
    await chrome.windows.update(existing, { focused: true, state: 'fullscreen' })
    return
  }
  const win = await chrome.windows.create({ url: LOCK_URL, type: 'popup', state: 'fullscreen', focused: true })
  await chrome.storage.session.set({ lock_window: win.id })
}

async function closeLockWindow() {
  const id = await lockWindowId()
  await chrome.storage.session.remove('lock_window')
  if (id !== undefined) await chrome.windows.remove(id).catch(() => {})
}

export function watchLockWindow() {
  chrome.windows.onRemoved.addListener(async (id) => {
    const { lock_window: lockId } = await chrome.storage.session.get('lock_window')
    if (id === lockId && (await lock.isLocked())) {
      await chrome.storage.session.remove('lock_window')
      await openLockWindow()
    }
  })
  chrome.windows.onFocusChanged.addListener(async (id) => {
    if (id === chrome.windows.WINDOW_ID_NONE || !(await lock.isLocked())) return
    const lockId = await lockWindowId()
    if (lockId !== undefined && id !== lockId) await chrome.windows.update(lockId, { focused: true })
  })
}

/** chrome.downloads with progress polling (onChanged has no byte counts). */
export const downloads = {
  download({ url, headers, filename }, onProgress) {
    return new Promise((resolve, reject) => {
      chrome.downloads.download({ url, headers, filename, conflictAction: 'overwrite', saveAs: false }, (id) => {
        if (id === undefined) return reject(new Error(chrome.runtime.lastError?.message || 'download refused'))
        const timer = setInterval(async () => {
          const [item] = await chrome.downloads.search({ id })
          if (!item) return
          if (item.state === 'complete') {
            clearInterval(timer)
            resolve()
          } else if (item.state === 'interrupted') {
            clearInterval(timer)
            reject(new Error(`download interrupted: ${item.error}`))
          } else {
            onProgress(item.bytesReceived)
          }
        }, 1000)
      })
    })
  },
}

export const device = {
  async machineId() {
    try {
      const id = await chrome.enterprise.deviceAttributes.getDirectoryDeviceId()
      if (id) return 'cros-' + id
    } catch {}
    const { machine_id: stored } = await chrome.storage.local.get('machine_id')
    if (stored) return stored
    const id = 'cros-' + crypto.randomUUID()
    await chrome.storage.local.set({ machine_id: id })
    return id
  },
  async hostname() {
    try {
      const h = await chrome.enterprise.deviceAttributes.getDeviceHostname()
      if (h) return h
    } catch {}
    return 'chromebook-' + (await device.machineId()).slice(5, 13)
  },
  osVersion() {
    const ua = navigator.userAgent
    const cros = ua.match(/CrOS \S+ ([\d.]+)/)
    if (cros) return `ChromeOS ${cros[1]}`
    const chromeV = ua.match(/Chrome\/([\d.]+)/)
    return chromeV ? `Chrome ${chromeV[1]}` : 'ChromeOS'
  },
  arch() {
    const m = navigator.userAgent.match(/CrOS (\S+)/)
    return m ? m[1] : ''
  },
}

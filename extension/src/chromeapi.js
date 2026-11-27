/* global chrome */
// Real implementations of the Agent's dependencies on top of Chrome APIs.

const LOCK_URL = 'lock.html'

/**
 * Settings: the Google Admin policy when the Chromebook is managed, otherwise
 * the config.json the console bundles into /install/chromebook.zip (Load
 * unpacked on an unmanaged Chromebook).
 */
async function settings() {
  let managed = {}
  try {
    managed = (await chrome.storage.managed.get(null)) || {}
  } catch {}
  if (managed.server_url) return managed
  try {
    const res = await fetch(chrome.runtime.getURL('config.json'))
    if (res.ok) return { ...(await res.json()), ...managed }
  } catch {}
  return managed
}

export const storage = {
  managed: settings,
  get: (keys) => chrome.storage.local.get(keys),
  set: (obj) => chrome.storage.local.set(obj),
  remove: (keys) => chrome.storage.local.remove(keys),
}

/**
 * Assisted self-update for an unpacked extension. Its files are read from the
 * folder it was loaded from, so the manifest fetched here is the one on disk,
 * which may be newer than the running one.
 */
export const updater = {
  async diskVersion() {
    const res = await fetch(chrome.runtime.getURL('manifest.json'), { cache: 'no-store' })
    return (await res.json()).version
  },
  reload: () => chrome.runtime.reload(),
  /** Opens the update page (a path inside the extension), or brings back the one already open. */
  async openPage(path) {
    const url = chrome.runtime.getURL(path)
    const { update_tab: id } = await chrome.storage.local.get('update_tab')
    if (id !== undefined) {
      try {
        const tab = await chrome.tabs.update(id, { url, active: true })
        await chrome.windows.update(tab.windowId, { focused: true })
        return
      } catch {} // closed meanwhile
    }
    const tab = await chrome.tabs.create({ url, active: true })
    await chrome.storage.local.set({ update_tab: tab.id })
  },
  async closePage() {
    const { update_tab: id } = await chrome.storage.local.get('update_tab')
    await chrome.storage.local.remove('update_tab')
    if (id !== undefined) await chrome.tabs.remove(id).catch(() => {})
  },
}

export const system = {
  cpu: () => chrome.system.cpu.getInfo(),
  memory: () => chrome.system.memory.getInfo(),
}

export const tabs = {
  list: () => chrome.tabs.query({}),
  /** Send a tab that was open before blocking started to the blocked page. */
  redirect: (id, host) =>
    chrome.tabs.update(id, { url: chrome.runtime.getURL('blocked.html') + '?host=' + encodeURIComponent(host) }),
}

/**
 * Keep-awake (operator toggle): no dimming, screen-off, idle lock or idle
 * sleep while on. Stored, so a service-worker restart or reboot re-applies
 * it. A closed lid still sleeps unless Admin policy says otherwise.
 */
export const power = {
  async set(on) {
    await chrome.storage.local.set({ keep_awake: !!on })
    if (on) chrome.power.requestKeepAwake('display')
    else chrome.power.releaseKeepAwake()
  },
  async isOn() {
    const { keep_awake: on } = await chrome.storage.local.get('keep_awake')
    return !!on
  },
  async restore() {
    if (await power.isOn()) chrome.power.requestKeepAwake('display')
  },
}

/** Site blocking: replaces every dynamic rule with `rules` ([] clears them). */
export const web = {
  blockedUrl: () => chrome.runtime.getURL('blocked.html'),
  async enforce(rules) {
    const old = await chrome.declarativeNetRequest.getDynamicRules()
    await chrome.declarativeNetRequest.updateDynamicRules({ removeRuleIds: old.map((r) => r.id), addRules: rules })
  },
}

/**
 * Screen = the active tab of the last focused browser window, scaled to
 * `width` and re-encoded as JPEG. Throws on pages Chrome won't capture
 * (chrome://, other extensions) or when no browser window is open.
 */
export const screen = {
  async capture({ width, quality }) {
    const win = await chrome.windows.getLastFocused({ windowTypes: ['normal', 'popup'] })
    const key = await chrome.tabs.captureVisibleTab(win.id, { format: 'jpeg', quality })
    const src = await (await fetch(key)).blob()
    const full = await createImageBitmap(src)
    const w = Math.min(width || full.width, full.width)
    const h = Math.max(1, Math.round((full.height * w) / full.width))
    const canvas = new OffscreenCanvas(w, h)
    canvas.getContext('2d').drawImage(full, 0, 0, w, h)
    full.close()
    const out = await canvas.convertToBlob({ type: 'image/jpeg', quality: (quality || 60) / 100 })
    return { bytes: new Uint8Array(await out.arrayBuffer()), width: w, height: h, key }
  },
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

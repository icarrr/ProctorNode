/* global chrome */
import { Agent } from './agent.js'
import { needsKeepalive } from './protocol.js'
import { device, downloads, lock, notify, power, screen, storage, system, tabs, updater, watchLockWindow, web } from './chromeapi.js'

const agent = new Agent({
  storage,
  system,
  tabs,
  lock,
  notify,
  downloads,
  device,
  screen,
  web,
  power,
  updater,
  WebSocket,
  fetch: (...args) => fetch(...args),
  log: (...args) => console.log('[ProctorNode]', ...args),
  setTimeout: (fn, ms) => setTimeout(fn, ms),
  clearTimeout: (t) => clearTimeout(t),
})

watchLockWindow()

// The service worker may be stopped by Chrome; WebSocket traffic every 5 s
// keeps it alive (Chrome 116+), and the alarm restarts it if it dies.
chrome.alarms.create('keepalive', { periodInMinutes: 0.5 })

// Chrome/Edge 109–115 (Windows 7 / 8.1 stop at 109): WebSocket traffic doesn't
// count, so an offscreen page pings every 20 s. On 109 Chrome still restarts
// the worker every 5 minutes; agent.start() below reconnects within seconds.
chrome.runtime.onMessage.addListener((msg, _sender, reply) => {
  if (msg && msg.keepalive) reply(true)
})
// The offscreen page's postMessage: handling the event is what keeps the worker alive.
self.addEventListener('message', () => {})
async function startKeepalive() {
  if (!needsKeepalive(navigator.userAgent) || !chrome.offscreen) return
  try {
    if (chrome.offscreen.hasDocument && (await chrome.offscreen.hasDocument())) return
    await chrome.offscreen.createDocument({
      url: 'keepalive.html',
      reasons: ['BLOBS'], // WORKERS didn't exist yet in Chrome 109; hasDocument() came in 116
      justification: 'Keeps the ProctorNode agent connected on Chrome versions before 116',
    })
  } catch (e) {
    if (!/single offscreen|already/i.test(String(e && e.message))) console.log('[ProctorNode] keep-alive:', e.message)
  }
}
startKeepalive()
// The same alarm notices updated files on disk (assisted self-update).
chrome.alarms.onAlarm.addListener((a) => {
  if (a.name !== 'keepalive') return
  startKeepalive() // recreate it if Chrome closed it
  agent.ensureRunning()
  agent.checkUpdate().catch((e) => console.log('[ProctorNode] update check failed:', e.message))
})

// Policy changes (new server) take effect without a reinstall.
chrome.storage.onChanged.addListener((_, area) => {
  if (area === 'managed') {
    agent.stop()
    agent.start()
  }
})

lock.restore()
power.restore()
agent.start()
agent.checkUpdate().catch(() => {})

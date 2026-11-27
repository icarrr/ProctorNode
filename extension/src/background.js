/* global chrome */
import { Agent } from './agent.js'
import { device, downloads, lock, power, screen, storage, system, tabs, updater, watchLockWindow, web } from './chromeapi.js'

const agent = new Agent({
  storage,
  system,
  tabs,
  lock,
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
// The same alarm notices updated files on disk (assisted self-update).
chrome.alarms.onAlarm.addListener((a) => {
  if (a.name !== 'keepalive') return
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

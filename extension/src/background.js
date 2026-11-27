/* global chrome */
import { Agent } from './agent.js'
import { device, downloads, lock, power, screen, storage, system, tabs, watchLockWindow, web } from './chromeapi.js'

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
chrome.alarms.onAlarm.addListener((a) => a.name === 'keepalive' && agent.ensureRunning())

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

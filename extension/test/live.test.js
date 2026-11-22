// Opt-in compatibility test against a real console:
//   PN_LIVE_URL=http://localhost:8080 PN_LIVE_TOKEN=<enrollment token> npm test
// Uses Node's real WebSocket and fetch; only Chrome APIs are faked.
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { Agent } from '../src/agent.js'

const url = process.env.PN_LIVE_URL
const token = process.env.PN_LIVE_TOKEN

test('enrols and stays connected to a real console', { skip: !url || !token }, async () => {
  const local = {}
  const logs = []
  const timers = new Set()
  const agent = new Agent({
    storage: {
      managed: async () => ({ server_url: url, enrollment_token: token }),
      get: async (keys) => Object.fromEntries(keys.filter((k) => k in local).map((k) => [k, local[k]])),
      set: async (obj) => Object.assign(local, obj),
      remove: async (keys) => keys.forEach((k) => delete local[k]),
    },
    system: {
      cpu: async () => ({ processors: [{ usage: { total: Date.now(), idle: Date.now() * 0.8 } }] }),
      memory: async () => ({ capacity: 4e9, availableCapacity: 3e9 }),
    },
    tabs: { list: async () => [{ id: 1, title: 'Live test tab', url: 'https://example.org/' }] },
    lock: { set: async () => {}, isLocked: async () => false },
    downloads: { download: async () => {} },
    device: {
      machineId: async () => 'cros-live-test',
      hostname: async () => 'chromebook-live',
      osVersion: () => 'ChromeOS 15183.69.0',
      arch: () => 'x86_64',
    },
    WebSocket,
    fetch,
    log: (...a) => logs.push(a.join(' ')),
    setTimeout: (fn, ms) => {
      const t = setTimeout(() => {
        timers.delete(t)
        fn()
      }, ms)
      timers.add(t)
      return t
    },
    clearTimeout: (t) => {
      clearTimeout(t)
      timers.delete(t)
    },
  })
  agent.start()
  const deadline = Date.now() + 8000
  while (Date.now() < deadline && !logs.some((l) => l.startsWith('connected as'))) {
    await new Promise((r) => setTimeout(r, 100))
  }
  agent.stop()
  timers.forEach(clearTimeout)
  assert.ok(local.device_id, `not registered; logs: ${logs.join(' | ')}`)
  assert.ok(logs.some((l) => l.startsWith('connected as')), `no welcome; logs: ${logs.join(' | ')}`)
  console.log('device', local.device_id, '—', logs.join(' | '))
})

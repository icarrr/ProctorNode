import { test } from 'node:test'
import assert from 'node:assert/strict'
import { Agent } from '../src/agent.js'
import { b64url, cleanName } from '../src/protocol.js'

class FakeWS {
  static last = null
  constructor(url, protocols) {
    this.url = url
    this.protocols = protocols
    this.sent = []
    this.readyState = 0
    FakeWS.last = this
  }
  open() {
    this.readyState = 1
    this.onopen?.()
  }
  send(text) {
    this.sent.push(JSON.parse(text))
  }
  receive(msg) {
    return this.onmessage?.({ data: JSON.stringify(msg) })
  }
  close(code = 1000, reason = '') {
    this.readyState = 3
    return this.onclose?.({ code, reason })
  }
}

const tick = () => new Promise((r) => setTimeout(r, 5))

function makeDeps(overrides = {}) {
  const local = {}
  const calls = { lock: [], downloads: [], fetch: [] }
  let cpuSample = 0
  const deps = {
    storage: {
      managed: async () => ({ server_url: 'https://console.local:8443/', enrollment_token: 'tok-1' }),
      get: async (keys) => Object.fromEntries(keys.filter((k) => k in local).map((k) => [k, local[k]])),
      set: async (obj) => Object.assign(local, obj),
      remove: async (keys) => keys.forEach((k) => delete local[k]),
    },
    system: {
      // Two processors; each sample adds 100 ticks of which 25 busy → 25 %.
      cpu: async () => {
        cpuSample++
        const usage = { total: 1000 + cpuSample * 100, idle: 900 + cpuSample * 75 }
        return { processors: [{ usage }, { usage }] }
      },
      memory: async () => ({ capacity: 8e9, availableCapacity: 2e9 }),
    },
    tabs: { list: async () => [{ id: 7, title: 'Exam', url: 'https://exam.example/' }] },
    lock: {
      locked: false,
      async set(l, m) {
        this.locked = l
        calls.lock.push([l, m])
      },
      async isLocked() {
        return this.locked
      },
    },
    downloads: {
      download: async (req, onProgress) => {
        calls.downloads.push(req)
        onProgress(512)
      },
    },
    device: {
      machineId: async () => 'cros-abc',
      hostname: async () => 'chromebook-1',
      osVersion: () => 'ChromeOS 15183.69.0',
      arch: () => 'x86_64',
    },
    WebSocket: FakeWS,
    fetch: async (url, opts = {}) => {
      calls.fetch.push({ url, opts })
      if (url.endsWith('/api/agent/register')) {
        return { ok: true, status: 200, json: async () => ({ device_id: 'dev_1', device_token: 'secret' }) }
      }
      return { ok: false, status: 400 }
    },
    log: () => {},
    setTimeout: () => 0, // retries are triggered by hand in tests
    clearTimeout: () => {},
    ...overrides,
  }
  return { deps, local, calls }
}

async function connected(deps) {
  const a = new Agent(deps)
  a.start()
  await tick()
  FakeWS.last.open()
  await tick()
  return { agent: a, ws: FakeWS.last }
}

test('registers, authenticates via subprotocol and says hello', async () => {
  const { deps, local, calls } = makeDeps()
  const { ws } = await connected(deps)

  const reg = JSON.parse(calls.fetch[0].opts.body)
  assert.equal(calls.fetch[0].url, 'https://console.local:8443/api/agent/register')
  assert.equal(reg.agent_type, 'chromeos')
  assert.equal(reg.machine_id, 'cros-abc')
  assert.equal(local.device_id, 'dev_1')

  assert.equal(ws.url, 'wss://console.local:8443/api/agent/ws')
  assert.deepEqual(ws.protocols, ['proctornode', 'pn-auth.' + b64url('dev_1:secret')])

  const hello = ws.sent.find((m) => m.type === 'hello')
  assert.equal(hello.payload.os, 'chromeos')
  assert.equal(hello.payload.capabilities.processes, true)
  assert.equal(hello.payload.capabilities.screen, false)
  assert.ok(ws.sent.some((m) => m.type === 'heartbeat'))
})

test('telemetry computes CPU from counter deltas', async () => {
  const { deps } = makeDeps()
  const a = new Agent(deps)
  const first = await a.telemetry()
  const second = await a.telemetry()
  assert.equal(first.cpu, 0) // no previous sample yet
  assert.equal(second.cpu, 25)
  assert.equal(second.mem, 75)
  assert.equal(second.locked, false)
})

test('answers commands: tabs, lock, file fetch, unsupported', async () => {
  const { deps, calls } = makeDeps()
  const { ws } = await connected(deps)

  await ws.receive({ type: 'command', id: 'c1', payload: { action: 'processes.list' } })
  let res = ws.sent.find((m) => m.type === 'result' && m.id === 'c1').payload
  assert.deepEqual(res, { ok: true, data: [{ pid: 7, name: 'Exam', user: 'https://exam.example/', cpu: 0, rss: 0 }] })

  await ws.receive({ type: 'command', id: 'c2', payload: { action: 'lock.set', params: { locked: true, message: 'Wait' } } })
  res = ws.sent.find((m) => m.id === 'c2').payload
  assert.deepEqual(res, { ok: true, data: { applied: true } })
  assert.deepEqual(calls.lock, [[true, 'Wait']])

  await ws.receive({
    type: 'command',
    id: 'c3',
    payload: { action: 'file.fetch', params: { transfer_id: 9, name: '../exam.pdf', size: 1024, sha256: 'x' } },
  })
  await tick()
  assert.deepEqual(ws.sent.find((m) => m.id === 'c3').payload, { ok: true, data: { queued: true } })
  const dl = calls.downloads[0]
  assert.equal(dl.url, 'https://console.local:8443/api/agent/transfers/9/content')
  assert.equal(dl.filename, 'ProctorNode/exam.pdf')
  assert.deepEqual(dl.headers, [{ name: 'Authorization', value: 'Bearer dev_1:secret' }])
  const progress = ws.sent.filter((m) => m.type === 'event').map((m) => m.payload.data)
  assert.deepEqual(progress, [
    { transfer_id: 9, status: 'downloading', bytes: 512 },
    { transfer_id: 9, status: 'done', bytes: 1024 },
  ])

  await ws.receive({ type: 'command', id: 'c4', payload: { action: 'power.restart' } })
  assert.equal(ws.sent.find((m) => m.id === 'c4').payload.code, 'unsupported')
})

test('re-enrols when the console removes the device', async () => {
  const { deps, local, calls } = makeDeps()
  const { agent, ws } = await connected(deps)
  await ws.close(1008, 'device removed')
  assert.equal(local.device_id, undefined)
  agent.connect()
  await tick()
  assert.equal(calls.fetch.filter((c) => c.url.endsWith('/register')).length, 2)
})

test('drops credentials when the handshake is refused for bad credentials', async () => {
  const { deps, local } = makeDeps({
    fetch: async (url) =>
      url.endsWith('/register')
        ? { ok: true, status: 200, json: async () => ({ device_id: 'dev_1', device_token: 'secret' }) }
        : { ok: false, status: 401 },
  })
  const a = new Agent(deps)
  a.start()
  await tick()
  await FakeWS.last.close(1006) // never opened
  assert.equal(local.device_id, undefined)
})

test('cleanName matches the console rule', () => {
  assert.equal(cleanName('../../etc/passwd'), 'passwd')
  assert.equal(cleanName('C:\\exam\\paper.pdf'), 'paper.pdf')
  assert.throws(() => cleanName('..'))
  assert.throws(() => cleanName('dir/'))
})

test('URL policy: blocklist and allowlist on open tabs', async () => {
  const { evaluateTabs, hostMatches } = await import('../src/protocol.js')
  assert.ok(hostMatches('*.google.com', 'docs.google.com'))
  assert.ok(!hostMatches('*.google.com', 'google.com.evil.io'))
  const tabs = [
    { url: 'https://docs.google.com/x', title: 'Docs' },
    { url: 'https://chat.openai.com/', title: 'Chat' },
    { url: 'https://chat.openai.com/2', title: 'Chat 2' },
    { url: 'chrome://settings', title: 'Settings' },
    { url: 'https://exam.school.edu/', title: 'Exam' },
  ]
  const block = evaluateTabs({ exam_id: 1, active: true, mode: 'blocklist', urls: ['chat.openai.com'] }, tabs)
  assert.deepEqual(block.map((v) => [v.kind, v.name]), [['blocked_url', 'chat.openai.com']])
  const allow = evaluateTabs({ exam_id: 1, active: true, mode: 'allowlist', urls: ['exam.school.edu'] }, tabs)
  assert.deepEqual(allow.map((v) => v.name), ['docs.google.com', 'chat.openai.com'])
  assert.deepEqual(evaluateTabs({ exam_id: 1, active: false, mode: 'blocklist', urls: ['chat.openai.com'] }, tabs), [])
})

test('policy.set stores the policy and new violations are reported once', async () => {
  const { deps, local } = makeDeps({
    tabs: { list: async () => [{ id: 1, title: 'AI', url: 'https://chat.openai.com/' }] },
  })
  const { agent, ws } = await connected(deps)
  await ws.receive({
    type: 'command',
    id: 'p1',
    payload: { action: 'policy.set', params: { exam_id: 3, active: true, mode: 'blocklist', urls: ['chat.openai.com'] } },
  })
  await tick()
  assert.equal(local.policy.exam_id, 3)
  await agent.checkPolicy() // still open: no second alert
  const violations = ws.sent.filter((m) => m.type === 'event' && m.payload.kind === 'policy.violation')
  assert.equal(violations.length, 1)
  assert.equal(violations[0].payload.data.name, 'chat.openai.com')
  assert.deepEqual((await agent.telemetry()).violations, ['chat.openai.com'])
})

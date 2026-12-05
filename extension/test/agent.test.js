import { test } from 'node:test'
import assert from 'node:assert/strict'
import { AGENT_VERSION, Agent } from '../src/agent.js'
import { b64url, buildBlockRules, cleanName, frameHeader, needsKeepalive, scanSubnet, versionNewer } from '../src/protocol.js'

class FakeWS {
  static last = null
  constructor(url, protocols) {
    this.url = url
    this.protocols = protocols
    this.sent = []
    this.binary = []
    this.readyState = 0
    FakeWS.last = this
  }
  open() {
    this.readyState = 1
    this.onopen?.()
  }
  send(data) {
    if (typeof data === 'string') this.sent.push(JSON.parse(data))
    else this.binary.push(data)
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
  const calls = { lock: [], downloads: [], fetch: [], enforce: [], redirect: [] }
  let cpuSample = 0
  const deps = {
    storage: {
      managed: async () => ({ server_url: 'https://console.local:8443/' }),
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
    tabs: {
      list: async () => [{ id: 7, title: 'Exam', url: 'https://exam.example/' }],
      redirect: async (id, host) => calls.redirect.push([id, host]),
    },
    web: {
      enforce: async (rules) => calls.enforce.push(rules),
      blockedUrl: () => 'chrome-extension://pn/blocked.html',
    },
    screen: { capture: async () => ({ bytes: new Uint8Array([0xff, 0xd8]), width: 640, height: 360, key: 'a' }) },
    power: {
      on: false,
      async set(on) {
        this.on = on
      },
      async isOn() {
        return this.on
      },
    },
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
  assert.equal(reg.agent_type, 'browser')
  assert.equal(reg.os, 'chromeos')
  assert.equal(reg.machine_id, 'cros-abc')
  assert.equal(local.device_id, 'dev_1')

  assert.equal(ws.url, 'wss://console.local:8443/api/agent/ws')
  assert.deepEqual(ws.protocols, ['proctornode', 'pn-auth.' + b64url('dev_1:secret')])

  const hello = ws.sent.find((m) => m.type === 'hello')
  assert.equal(hello.payload.os, 'chromeos')
  assert.equal(hello.payload.capabilities.processes, true)
  assert.equal(hello.payload.capabilities.screen, true)
  assert.equal(hello.payload.capabilities.input, false)
  assert.equal(hello.payload.capabilities.keep_awake, true)
  assert.ok(ws.sent.some((m) => m.type === 'heartbeat'))
})

test('plain-HTTP console (unmanaged Chromebook) uses ws://', async () => {
  const { deps, calls } = makeDeps()
  deps.storage.managed = async () => ({ server_url: 'http://192.168.1.10:8080' })
  const { ws } = await connected(deps)
  assert.equal(calls.fetch[0].url, 'http://192.168.1.10:8080/api/agent/register')
  assert.equal(ws.url, 'ws://192.168.1.10:8080/api/agent/ws')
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

test('frameHeader matches protocol.FrameHeader', () => {
  const b = frameHeader({ seq: 258, w: 640, h: 360 })
  assert.deepEqual([...b], [1, 1, 0, 0, 0, 0, 1, 2, 0, 0, 0, 0, 2, 128, 1, 104])
})

test('screen: start sends info and whole-frame tiles; duplicates skipped until a keyframe', async () => {
  const { deps } = makeDeps()
  let clock = 1000
  deps.now = () => clock
  let key = 'a'
  deps.screen.capture = async ({ width }) => ({ bytes: new Uint8Array([9, 9, 9]), width, height: 360, key })
  const { agent, ws } = await connected(deps)
  await ws.receive({ type: 'command', id: 's1', payload: { action: 'screen.start', params: { width: 640, fps: 5, quality: 55 } } })
  assert.equal(ws.sent.find((m) => m.id === 's1').payload.ok, true)

  await agent.captureTick()
  const info = ws.sent.filter((m) => m.type === 'event' && m.payload.kind === 'screen.info')
  assert.deepEqual(info.map((m) => m.payload.data), [{ width: 640, height: 360 }])
  assert.equal(ws.binary.length, 1)
  assert.deepEqual([...ws.binary[0]], [...frameHeader({ seq: 1, w: 640, h: 360 }), 9, 9, 9])

  await agent.captureTick() // same picture
  assert.equal(ws.binary.length, 1)
  clock += 10000 // idle screen: still one frame per refresh interval as a heartbeat
  await agent.captureTick()
  assert.equal(ws.binary.length, 2)
  ws.binary.pop()
  await ws.receive({ type: 'command', id: 's2', payload: { action: 'screen.keyframe' } })
  await agent.captureTick()
  assert.equal(ws.binary.length, 2)
  key = 'b'
  await agent.captureTick()
  assert.equal(ws.binary.length, 3)

  await ws.receive({ type: 'command', id: 's3', payload: { action: 'screen.stop' } })
  await agent.captureTick()
  assert.equal(ws.binary.length, 3)
  assert.equal(agent.screen, null)
})

test('screen: capture error is reported once, then recovers', async () => {
  const { deps } = makeDeps()
  let broken = true
  deps.screen.capture = async () => {
    if (broken) throw new Error('Cannot access contents of url "chrome://settings/"')
    return { bytes: new Uint8Array([1]), width: 640, height: 400, key: 'x' }
  }
  const { agent, ws } = await connected(deps)
  await ws.receive({ type: 'command', id: 's1', payload: { action: 'screen.start', params: { width: 640, fps: 5 } } })
  await agent.captureTick()
  await agent.captureTick()
  const infos = () => ws.sent.filter((m) => m.type === 'event' && m.payload.kind === 'screen.info').map((m) => m.payload.data)
  assert.equal(infos().length, 1)
  assert.ok(infos()[0].error)
  broken = false
  await agent.captureTick()
  assert.deepEqual(infos()[1], { width: 640, height: 400 })
  assert.equal(ws.binary.length, 1)
  ws.close(1006)
  assert.equal(agent.screen, null)
})

test('buildBlockRules: allowlist, blocklist, inactive', () => {
  const blocked = 'chrome-extension://pn/blocked.html'
  assert.deepEqual(buildBlockRules(null, 'h', blocked), [])
  assert.deepEqual(buildBlockRules({ exam_id: 1, active: false, mode: 'allowlist', urls: ['a.com'] }, 'h', blocked), [])
  assert.deepEqual(buildBlockRules({ exam_id: 1, active: true, mode: 'blocklist', urls: [] }, 'h', blocked), [])

  const allow = buildBlockRules({ exam_id: 1, active: true, mode: 'allowlist', urls: ['*.example.com'] }, '10.0.0.5', blocked)
  const matches = (r, url) => new RegExp(r.condition.regexFilter).test(url)
  const [catchAll, frames, ...allows] = allow
  assert.equal(catchAll.action.redirect.regexSubstitution, blocked + '?host=\\1')
  assert.ok(matches(catchAll, 'https://[::1]/') && matches(catchAll, 'http://user@evil.com/'))
  assert.equal(frames.action.type, 'block')
  assert.ok(allows.every((r) => r.priority > catchAll.priority && r.action.type === 'allow'))
  const allowed = (url) => allows.some((r) => matches(r, url))
  assert.ok(allowed('https://www.example.com/test'))
  assert.ok(allowed('http://10.0.0.5:8080/api'))
  assert.ok(!allowed('https://evil.com/www.example.com/'))
  assert.ok(!allowed('https://www.example.com.evil.io/'))
  assert.ok(!allowed('https://example.com/'))

  const block = buildBlockRules({ exam_id: 1, active: true, mode: 'blocklist', urls: ['chat.openai.com', '10.0.0.*'] }, '10.0.0.5', blocked)
  assert.equal(block.length, 2) // the console host is never blocked
  assert.ok(matches(block[0], 'https://chat.openai.com/c/1') && !matches(block[0], 'https://openai.com/'))
  assert.equal(new Set(block.map((r) => r.id)).size, block.length)
})

test('policy: running exam enforces rules and redirects open tabs; finishing clears them', async () => {
  const { deps, calls } = makeDeps()
  deps.tabs.list = async () => [
    { id: 1, url: 'https://docs.example.com/exam' },
    { id: 2, url: 'https://chat.openai.com/' },
    { id: 3, url: 'https://console.local:8443/' },
    { id: 4, url: 'chrome-extension://pn/blocked.html?host=games.io' },
  ]
  const { ws } = await connected(deps)
  assert.deepEqual(calls.enforce, [[]]) // start-up reconciles: nothing stored → no rules

  const params = { exam_id: 4, active: true, mode: 'allowlist', urls: ['*.example.com'] }
  await ws.receive({ type: 'command', id: 'p1', payload: { action: 'policy.set', params } })
  await tick()
  assert.ok(calls.enforce.at(-1).length > 0)
  assert.deepEqual(calls.redirect, [[2, 'chat.openai.com']]) // the console and blocked tabs are left alone
  const hosts = ws.sent.filter((m) => m.type === 'event' && m.payload.kind === 'policy.violation').map((m) => m.payload.data.name)
  assert.ok(hosts.includes('games.io')) // a blocked attempt still raises an alert

  await ws.receive({ type: 'command', id: 'p2', payload: { action: 'policy.set', params: { ...params, active: false } } })
  await tick()
  assert.deepEqual(calls.enforce.at(-1), [])
  assert.equal(calls.redirect.length, 1)
})

test('keep-awake command holds the request and telemetry reports it', async () => {
  const { deps } = makeDeps()
  const { agent, ws } = await connected(deps)
  await ws.receive({ type: 'command', id: 'k1', payload: { action: 'power.keep_awake', params: { on: true } } })
  assert.equal(ws.sent.find((m) => m.id === 'k1').payload.ok, true)
  assert.equal(deps.power.on, true)
  assert.equal((await agent.telemetry()).awake, true)
  await ws.receive({ type: 'command', id: 'k2', payload: { action: 'power.keep_awake', params: { on: false } } })
  assert.equal(deps.power.on, false)
})

test('notify.show opens the message window; empty text is refused', async () => {
  const shown = []
  const { deps } = makeDeps({ notify: { show: async (t) => shown.push(t) } })
  const { ws } = await connected(deps)
  await ws.receive({ type: 'command', id: 'n1', payload: { action: 'notify.show', params: { text: 'PC-1 — 10 minutes left' } } })
  assert.equal(ws.sent.find((m) => m.id === 'n1').payload.ok, true)
  assert.deepEqual(shown, ['PC-1 — 10 minutes left'])
  await ws.receive({ type: 'command', id: 'n2', payload: { action: 'notify.show', params: {} } })
  assert.equal(ws.sent.find((m) => m.id === 'n2').payload.code, 'bad_request')
})

// Console moved (new IP) ------------------------------------------------------

const identityAt = (origin, fingerprint) => async (url) => {
  if (url === origin + '/api/agent/identity') return { ok: true, json: async () => ({ service: 'proctornode-console', fingerprint }) }
  throw new Error('connection refused')
}

test('scanSubnet finds the console with the same fingerprint on the old /24', async () => {
  assert.equal(await scanSubnet('http://192.168.1.10:8080', 'aa:bb', identityAt('http://192.168.1.57:8080', 'AA:BB')), 'http://192.168.1.57:8080')
  assert.equal(await scanSubnet('http://192.168.1.10:8080', 'aa:bb', identityAt('http://192.168.1.57:8080', 'cc:dd')), null)
  assert.equal(await scanSubnet('http://console.local:8080', 'aa:bb', identityAt('http://192.168.1.57:8080', 'aa:bb')), null)
  assert.equal(await scanSubnet('http://192.168.1.10:8080', '', identityAt('http://192.168.1.57:8080', '')), null)
})

test('after repeated failures the agent follows the moved console and keeps its enrollment', async () => {
  const { deps, local } = makeDeps()
  deps.storage.managed = async () => ({ server_url: 'http://192.168.1.10:8080' })
  Object.assign(local, { server_url: 'http://192.168.1.10:8080', device_id: 'dev_1', device_token: 'secret', console_fp: 'AA:BB' })
  deps.fetch = identityAt('http://192.168.1.57:8080', 'AA:BB')
  const a = new Agent(deps)
  a.stopped = false // connect() by hand, without start()'s timers
  a.fails = 3
  await a.connect()
  assert.equal(FakeWS.last.url, 'ws://192.168.1.57:8080/api/agent/ws')
  assert.equal(local.device_id, 'dev_1')
  assert.equal(local.found_url, 'http://192.168.1.57:8080')
  assert.equal(local.found_for, 'http://192.168.1.10:8080')

  // Next connect uses the found address without scanning again.
  a.ws = null
  await a.connect()
  assert.equal(FakeWS.last.url, 'ws://192.168.1.57:8080/api/agent/ws')

  // An update from the moved console writes its address into config.json: same enrollment.
  deps.storage.managed = async () => ({ server_url: 'http://192.168.1.57:8080' })
  a.ws = null
  await a.connect()
  assert.equal(local.device_id, 'dev_1')
  assert.equal(local.found_url, undefined)
  assert.equal(local.server_url, 'http://192.168.1.57:8080')

  // A different console in the policy: fresh enrollment, found address forgotten.
  deps.storage.managed = async () => ({ server_url: 'http://10.0.0.5:8080' })
  deps.fetch = async () => ({ ok: true, json: async () => ({ device_id: 'dev_2', device_token: 't2' }) })
  a.ws = null
  await a.connect()
  assert.equal(local.device_id, 'dev_2')
  assert.equal(local.console_fp, undefined)
})

test('a connected agent remembers the console fingerprint', async () => {
  const { deps, local } = makeDeps()
  const base = deps.fetch
  deps.fetch = async (url, opts) =>
    url.endsWith('/api/agent/identity') ? { ok: true, json: async () => ({ service: 'proctornode-console', fingerprint: 'AA:BB' }) } : base(url, opts)
  await connected(deps)
  await tick()
  assert.equal(local.console_fp, 'AA:BB')
})

// Assisted self-update ---------------------------------------------------------

function fakeUpdater(disk) {
  return {
    disk,
    opened: [],
    closed: 0,
    reloads: 0,
    async diskVersion() {
      return this.disk
    },
    reload() {
      this.reloads++
    },
    async openPage(url) {
      this.opened.push(url)
    },
    async closePage() {
      this.closed++
    },
  }
}

test('AGENT_VERSION matches manifest.json', async () => {
  const { readFile } = await import('node:fs/promises')
  const manifest = JSON.parse(await readFile(new URL('../manifest.json', import.meta.url), 'utf8'))
  assert.equal(AGENT_VERSION, manifest.version)
})

test('versionNewer compares dotted numbers', () => {
  assert.equal(versionNewer('0.10.0', '0.9.1'), true)
  assert.equal(versionNewer('0.4.0', '0.4'), false)
  assert.equal(versionNewer('1.0', '0.99.99'), true)
  assert.equal(versionNewer('', '0.1'), false)
})

test('agent.update opens the update page once; same version is up to date', async () => {
  const { deps, local } = makeDeps()
  deps.storage.managed = async () => ({ server_url: 'http://192.168.1.10:8080' })
  deps.updater = fakeUpdater(AGENT_VERSION)
  const { ws } = await connected(deps)

  await ws.receive({ type: 'command', id: 'u1', payload: { action: 'agent.update', params: { version: '9.0.0' } } })
  assert.equal(ws.sent.find((m) => m.id === 'u1').payload.ok, true)
  assert.deepEqual(deps.updater.opened, ['update.html?v=9.0.0'])
  assert.equal(local.update_pending, '9.0.0')

  await ws.receive({ type: 'command', id: 'u2', payload: { action: 'agent.update', params: { version: AGENT_VERSION } } })
  assert.deepEqual(ws.sent.find((m) => m.id === 'u2').payload.data, { up_to_date: true })
  assert.equal(deps.updater.opened.length, 1)

  await ws.receive({ type: 'command', id: 'u3', payload: { action: 'agent.update', params: { version: '1; rm' } } })
  assert.equal(ws.sent.find((m) => m.id === 'u3').payload.code, 'bad_request')

  const hello = ws.sent.find((m) => m.type === 'hello')
  assert.equal(hello.payload.capabilities.self_update, true)
})

test('checkUpdate reloads only for a newer version on disk, never during a running exam', async () => {
  const { deps, local } = makeDeps()
  deps.updater = fakeUpdater(AGENT_VERSION)
  const a = new Agent(deps)

  await a.checkUpdate()
  assert.equal(deps.updater.reloads, 0, 'same version on disk')

  deps.updater.disk = '0.0.1'
  await a.checkUpdate()
  assert.equal(deps.updater.reloads, 0, 'older version on disk')

  deps.updater.disk = '99.0.0'
  local.policy = { exam_id: 3, active: true, mode: 'blocklist', urls: [] }
  await a.checkUpdate()
  assert.equal(deps.updater.reloads, 0, 'exam running')

  local.policy = { exam_id: 3, active: false }
  await a.checkUpdate()
  assert.equal(deps.updater.reloads, 1)

  // A failing disk read (packed or managed install) is ignored.
  deps.updater.diskVersion = async () => {
    throw new Error('no')
  }
  await a.checkUpdate()
  assert.equal(deps.updater.reloads, 1)
})

test('after the reload, the pending update is cleared and the page closed', async () => {
  const { deps, local } = makeDeps()
  deps.updater = fakeUpdater(AGENT_VERSION)
  const a = new Agent(deps)

  local.update_pending = '99.0.0' // still waiting for the files
  await a.checkUpdate()
  assert.equal(deps.updater.closed, 0)
  assert.equal(local.update_pending, '99.0.0')

  local.update_pending = AGENT_VERSION // now running the requested version
  await a.checkUpdate()
  assert.equal(deps.updater.closed, 1)
  assert.equal(local.update_pending, undefined)
})

test('agent.update without an updater is unsupported', async () => {
  const { deps } = makeDeps()
  const { ws } = await connected(deps)
  await ws.receive({ type: 'command', id: 'u1', payload: { action: 'agent.update', params: { version: '9.0.0' } } })
  assert.equal(ws.sent.find((m) => m.id === 'u1').payload.code, 'unsupported')
})

test('reports the desktop OS Chrome runs on', async () => {
  for (const os of ['windows', 'darwin', 'linux']) {
    const { deps, calls } = makeDeps()
    deps.device = { ...deps.device, os: async () => os, machineId: async () => 'ext-abc' }
    const { ws } = await connected(deps)
    const reg = JSON.parse(calls.fetch[0].opts.body)
    assert.equal(reg.os, os)
    assert.equal(reg.agent_type, 'browser')
    const hello = ws.sent.find((m) => m.type === 'hello')
    assert.equal(hello.payload.os, os)
    assert.equal(hello.payload.agent_type, 'browser')
  }
})

test('offscreen keep-alive only before Chrome 116', () => {
  const ua = (v) => `Mozilla/5.0 (Windows NT 6.1; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/${v}.0.0.0 Safari/537.36`
  assert.equal(needsKeepalive(ua(109)), true) // last Chrome/Edge on Windows 7 / 8.1
  assert.equal(needsKeepalive(ua(115)), true)
  assert.equal(needsKeepalive(ua(116)), false)
  assert.equal(needsKeepalive(ua(131) + ' Edg/131.0.0.0'), false)
  assert.equal(needsKeepalive(''), false)
})

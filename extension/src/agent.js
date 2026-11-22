import { ACTION, CAPABILITIES, CODE, EVENT, PROTOCOL_VERSION, T, b64url, cleanName, decode, encode, evaluateTabs, fail, ok } from './protocol.js'

export const AGENT_VERSION = '0.1.0'

/**
 * ChromeOS agent core. All Chrome APIs come in through `deps` so this file
 * runs under node:test with fakes:
 *
 *   storage  { managed(), get(keys), set(obj), remove(keys) }
 *   system   { cpu(), memory() }            chrome.system.* shapes
 *   tabs     { list() }                     chrome.tabs.Tab[]
 *   lock     { set(locked, message), isLocked() }
 *   downloads{ download({url, headers, filename}, onProgress) → Promise }
 *   device   { machineId(), hostname(), osVersion(), arch() }
 *   WebSocket, fetch, log, setTimeout, clearTimeout
 */
export class Agent {
  constructor(deps) {
    this.d = deps
    this.ws = null
    this.interval = 5000
    this.hbTimer = null
    this.retryTimer = null
    this.backoff = 1000
    this.stopped = true
    this.prevCpu = null
    this.connecting = false
    this.policy = null
    this.activeViolations = new Set()
    this.current = []
    this.policyTimer = null
  }

  start() {
    if (!this.stopped) return
    this.stopped = false
    this.d.storage.get(['policy']).then((st) => (this.policy = st.policy || null))
    this.connect()
    this.schedulePolicyCheck()
  }

  schedulePolicyCheck() {
    if (this.stopped) return
    this.policyTimer = this.d.setTimeout(async () => {
      await this.checkPolicy()
      this.schedulePolicyCheck()
    }, 5000)
  }

  /** Report hosts that newly break the policy; a closed and reopened tab alerts again. */
  async checkPolicy() {
    const found = evaluateTabs(this.policy, await this.d.tabs.list())
    this.current = found.map((v) => v.name)
    const next = new Set(found.map((v) => v.kind + '|' + v.name))
    for (const v of found) if (!this.activeViolations.has(v.kind + '|' + v.name)) this.emit(EVENT.POLICY_VIOLATION, v)
    this.activeViolations = next
  }

  stop() {
    this.stopped = true
    this.d.clearTimeout(this.retryTimer)
    this.d.clearTimeout(this.hbTimer)
    this.d.clearTimeout(this.policyTimer)
    this.ws?.close(1000, 'agent stopping')
    this.ws = null
  }

  /** Called by the keep-alive alarm: reconnect if the socket is gone. */
  ensureRunning() {
    if (this.stopped) return this.start()
    if (!this.ws && !this.connecting && !this.retryTimer) this.connect()
  }

  scheduleRetry() {
    if (this.stopped) return
    const delay = this.backoff / 2 + Math.random() * (this.backoff / 2)
    this.backoff = Math.min(this.backoff * 2, 30000)
    this.retryTimer = this.d.setTimeout(() => {
      this.retryTimer = null
      this.connect()
    }, delay)
  }

  async connect() {
    if (this.connecting || this.stopped) return
    this.connecting = true
    try {
      const cfg = await this.d.storage.managed()
      const server = (cfg.server_url || '').replace(/\/+$/, '')
      if (!server) throw new Error('server_url is not configured in the managed policy')

      let st = await this.d.storage.get(['server_url', 'device_id', 'device_token'])
      if (st.server_url !== server) {
        await this.d.storage.remove(['device_id', 'device_token'])
        await this.d.storage.set({ server_url: server })
        st = { server_url: server }
      }
      if (!st.device_id) st = await this.register(server, cfg.enrollment_token)
      this.openSocket(server, st.device_id, st.device_token)
    } catch (e) {
      this.d.log('connect failed:', e.message)
      this.scheduleRetry()
    } finally {
      this.connecting = false
    }
  }

  async register(server, enrollmentToken) {
    if (!enrollmentToken) throw new Error('not enrolled and no enrollment_token in the managed policy')
    const res = await this.d.fetch(`${server}/api/agent/register`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        enrollment_token: enrollmentToken,
        machine_id: await this.d.device.machineId(),
        hostname: await this.d.device.hostname(),
        os: 'chromeos',
        os_version: this.d.device.osVersion(),
        arch: this.d.device.arch(),
        agent_type: 'chromeos',
      }),
    })
    if (!res.ok) throw new Error(`registration refused: ${res.status}`)
    const out = await res.json()
    await this.d.storage.set({ device_id: out.device_id, device_token: out.device_token })
    this.d.log('registered; waiting for operator approval')
    return { device_id: out.device_id, device_token: out.device_token }
  }

  /** A browser WebSocket cannot send headers, so credentials ride in a subprotocol entry. */
  openSocket(server, id, token) {
    const url = server.replace(/^http/, 'ws') + '/api/agent/ws'
    const ws = new this.d.WebSocket(url, ['proctornode', 'pn-auth.' + b64url(`${id}:${token}`)])
    this.ws = ws
    let opened = false
    ws.onopen = async () => {
      opened = true
      this.backoff = 1000
      this.send(T.HELLO, {
        protocol_version: PROTOCOL_VERSION,
        agent_version: AGENT_VERSION,
        agent_type: 'chromeos',
        hostname: await this.d.device.hostname(),
        os: 'chromeos',
        os_version: this.d.device.osVersion(),
        arch: this.d.device.arch(),
        capabilities: CAPABILITIES,
      })
      this.heartbeat()
    }
    ws.onmessage = (ev) => this.onMessage(ev.data, server, id, token)
    ws.onclose = async (ev) => {
      if (this.ws !== ws) return
      this.ws = null
      this.d.clearTimeout(this.hbTimer)
      // "device removed", or a handshake refused for bad credentials (the
      // browser hides the HTTP status, so ask the console directly).
      if ((ev.code === 1008 && /removed/.test(ev.reason || '')) || (!opened && (await this.credentialsRejected(server, id, token)))) {
        this.d.log('console rejected device credentials; re-enrolling')
        await this.d.storage.remove(['device_id', 'device_token'])
      }
      this.scheduleRetry()
    }
  }

  async credentialsRejected(server, id, token) {
    try {
      const res = await this.d.fetch(`${server}/api/agent/transfers/0/content`, {
        headers: { Authorization: `Bearer ${id}:${token}` },
      })
      return res.status === 401
    } catch {
      return false // console unreachable: keep credentials
    }
  }

  send(type, payload, id) {
    if (this.ws && this.ws.readyState === 1) this.ws.send(encode(type, payload, id))
  }

  emit(kind, data) {
    this.send(T.EVENT, { kind, data })
  }

  async heartbeat() {
    this.d.clearTimeout(this.hbTimer)
    try {
      this.send(T.HEARTBEAT, await this.telemetry())
    } catch (e) {
      this.d.log('telemetry failed:', e.message)
    }
    this.hbTimer = this.d.setTimeout(() => this.heartbeat(), this.interval)
  }

  /** CPU usage is a delta between samples (chrome.system.cpu counters are cumulative). */
  async telemetry() {
    const cpu = await this.d.system.cpu()
    const totals = cpu.processors.reduce(
      (a, p) => ({ busy: a.busy + p.usage.total - p.usage.idle, total: a.total + p.usage.total }),
      { busy: 0, total: 0 },
    )
    let cpuPct = 0
    if (this.prevCpu && totals.total > this.prevCpu.total) {
      cpuPct = ((totals.busy - this.prevCpu.busy) / (totals.total - this.prevCpu.total)) * 100
    }
    this.prevCpu = totals
    const mem = await this.d.system.memory()
    const memPct = mem.capacity ? ((mem.capacity - mem.availableCapacity) / mem.capacity) * 100 : 0
    return {
      cpu: Math.round(cpuPct * 10) / 10,
      mem: Math.round(memPct * 10) / 10,
      disk: 0, // ChromeOS does not expose internal disk usage to extensions
      uptime: 0,
      locked: await this.d.lock.isLocked(),
      helper: true,
      disk_free_gb: 0,
      time: Date.now(),
      violations: this.current,
    }
  }

  async onMessage(text, server, id, token) {
    let env
    try {
      env = decode(text)
    } catch {
      return
    }
    if (env.type === T.WELCOME) {
      const w = env.payload || {}
      if (w.heartbeat_interval > 0) this.interval = w.heartbeat_interval * 1000
      this.d.log(`connected as ${w.device_name}: ${w.approved ? 'approved' : 'pending approval'}`)
      return
    }
    if (env.type !== T.COMMAND) return
    const res = await this.dispatch(env.payload || {}, server, id, token)
    this.send(T.RESULT, res, env.id)
  }

  async dispatch(cmd, server, id, token) {
    try {
      switch (cmd.action) {
        case ACTION.PROCESSES: {
          const tabs = await this.d.tabs.list()
          return ok(tabs.map((t) => ({ pid: t.id, name: t.title || '(untitled)', user: t.url || '', cpu: 0, rss: 0 })))
        }
        case ACTION.LOCK_SET: {
          const p = cmd.params || {}
          await this.d.lock.set(!!p.locked, p.message || '')
          return ok({ applied: true })
        }
        case ACTION.POLICY_SET: {
          const p = cmd.params || {}
          if (!this.policy || this.policy.exam_id !== p.exam_id) this.activeViolations = new Set()
          this.policy = p.exam_id ? p : null
          await this.d.storage.set({ policy: this.policy })
          this.checkPolicy()
          return ok()
        }
        case ACTION.FILE_FETCH:
          return this.fetchFile(cmd.params || {}, server, id, token)
        default:
          return fail(CODE.UNSUPPORTED, `unsupported on ChromeOS: ${cmd.action}`)
      }
    } catch (e) {
      return fail(CODE.ERROR, e.message)
    }
  }

  /**
   * Files go to Downloads/ProctorNode via chrome.downloads (ChromeOS has no
   * other writable location for extensions; dest_dir is ignored). The
   * browser download manager cannot verify SHA-256; integrity rests on TLS.
   */
  fetchFile(job, server, id, token) {
    if (!job.transfer_id) return fail(CODE.BAD_REQUEST, 'invalid file.fetch params')
    const name = cleanName(job.name)
    const progress = (status, bytes, error) =>
      this.emit(EVENT.FILE_PROGRESS, { transfer_id: job.transfer_id, status, bytes, ...(error ? { error } : {}) })
    this.d.downloads
      .download(
        {
          url: `${server}/api/agent/transfers/${job.transfer_id}/content`,
          headers: [{ name: 'Authorization', value: `Bearer ${id}:${token}` }],
          filename: `ProctorNode/${name}`,
        },
        (bytes) => progress('downloading', bytes),
      )
      .then(() => progress('done', job.size))
      .catch((e) => progress('failed', 0, e.message))
    return ok({ queued: true })
  }
}

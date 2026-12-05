import {
  ACTION, CAPABILITIES, CODE, EVENT, PROTOCOL_VERSION, T, b64url, buildBlockRules, cleanName, decode, encode,
  enforcing, evaluateTabs, fail, frameHeader, ok, scanSubnet, versionNewer,
} from './protocol.js'

/** Keep in sync with manifest.json (a test checks). */
export const AGENT_VERSION = '0.7.1'

/** Failed connects in a row before scanning for a console that changed IP. */
const RELOCATE_AFTER = 3

/** chrome.tabs.captureVisibleTab allows 2 calls per second. */
const MIN_CAPTURE_MS = 550
/** Send a frame at least this often, even unchanged: the console's sign the stream is alive. */
export const REFRESH_MS = 10000
/**
 * Sent as agent_type. Versions before 0.6.0 sent "chromeos"; the console
 * treats both as the browser agent.
 */
export const AGENT_TYPE = 'browser'
const CAPTURE_ERROR = "Active window can't be captured (an app or a system page is in front)"

/**
 * Browser agent core (ChromeOS, and desktop Chrome/Edge on Windows, macOS and
 * Linux). All Chrome APIs come in through `deps` so this file
 * runs under node:test with fakes:
 *
 *   storage  { managed(), get(keys), set(obj), remove(keys) }
 *   system   { cpu(), memory() }            chrome.system.* shapes
 *   tabs     { list(), redirect(tabId, host) } chrome.tabs.Tab[]
 *   web      { enforce(rules), blockedUrl() } declarativeNetRequest dynamic rules
 *   power    { set(on), isOn() }            chrome.power keep-awake, persisted
 *   screen   { capture({width, quality}) → {bytes, width, height, key} }
 *   lock     { set(locked, message), isLocked() }
 *   downloads{ download({url, headers, filename}, onProgress) → Promise }
 *   device   { machineId(), hostname(), osVersion(), arch(), os() }  os: chromeos|windows|darwin|linux
 *   updater  { diskVersion(), reload(), openPage(url), closePage() } (optional)
 *   WebSocket, fetch, log, setTimeout, clearTimeout, now() (optional, ms)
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
    this.screen = null // { params, timer, seq, key, w, h, failed, keyframe }
  }

  start() {
    if (!this.stopped) return
    this.stopped = false
    this.d.storage.get(['policy']).then((st) => {
      this.policy = st.policy || null
      return this.applyBlocking() // dynamic rules outlive restarts: reconcile them
    })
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

  /**
   * Report hosts that newly break the policy; a closed and reopened tab alerts
   * again. While the exam runs, tabs that loaded before the block rules
   * existed are sent to the blocked page.
   */
  async checkPolicy() {
    const open = await this.d.tabs.list()
    // A tab on blocked.html?host=X is an attempt on X: judge it as that site.
    const blocked = this.d.web.blockedUrl?.()
    const judged = open.map((t) => {
      if (!blocked || !String(t.url || '').startsWith(blocked + '?')) return t
      const host = new URL(t.url).searchParams.get('host')
      return host ? { ...t, url: 'https://' + host + '/', blockedPage: true } : t
    })
    const found = evaluateTabs(this.policy, judged)
    this.current = found.map((v) => v.name)
    const next = new Set(found.map((v) => v.kind + '|' + v.name))
    for (const v of found) if (!this.activeViolations.has(v.kind + '|' + v.name)) this.emit(EVENT.POLICY_VIOLATION, v)
    this.activeViolations = next
    if (!enforcing(this.policy) || found.length === 0) return
    const bad = new Set(found.map((v) => v.name))
    const consoleHost = await this.consoleHost()
    for (const t of judged) {
      if (t.blockedPage) continue
      let host
      try {
        host = new URL(t.url || '').hostname
      } catch {
        continue
      }
      if (!bad.has(host) || host === consoleHost) continue
      try {
        await this.d.tabs.redirect(t.id, host)
      } catch (e) {
        this.d.log('redirect failed:', e.message) // tab closed meanwhile
      }
    }
  }

  async consoleHost() {
    try {
      return new URL((await this.d.storage.managed()).server_url).hostname
    } catch {
      return ''
    }
  }

  /** Site blocking follows the policy: on while the exam runs, off otherwise. */
  async applyBlocking() {
    try {
      await this.d.web.enforce(buildBlockRules(this.policy, await this.consoleHost(), this.d.web.blockedUrl?.()))
    } catch (e) {
      this.d.log('site blocking failed:', e.message)
    }
  }

  stop() {
    this.stopped = true
    this.d.clearTimeout(this.retryTimer)
    this.d.clearTimeout(this.hbTimer)
    this.d.clearTimeout(this.policyTimer)
    this.stopScreen()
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
      const configured = (cfg.server_url || '').replace(/\/+$/, '')
      if (!configured) throw new Error('server_url is not configured in the managed policy')

      let st = await this.d.storage.get(['server_url', 'device_id', 'device_token', 'found_url', 'found_for'])
      if (st.server_url !== configured && st.found_url === configured) {
        // The configured address caught up with the found one (an update downloaded from the
        // moved console writes its new address into config.json): same console, same enrollment.
        await this.d.storage.remove(['found_url', 'found_for'])
        await this.d.storage.set({ server_url: configured })
        st = { ...st, server_url: configured, found_url: undefined, found_for: undefined }
      } else if (st.server_url !== configured) {
        // A new configured console: new enrollment, and any address found for the old one is void.
        await this.d.storage.remove(['device_id', 'device_token', 'found_url', 'found_for', 'console_fp'])
        await this.d.storage.set({ server_url: configured })
        st = { server_url: configured }
      }
      // The console moved (new IP) and was found by scanning: use that address, same enrollment.
      let server = st.found_for === configured && st.found_url ? st.found_url : configured
      if (this.fails >= RELOCATE_AFTER) server = (await this.relocate(configured, server)) || server
      if (!st.device_id) st = await this.register(server)
      this.openSocket(server, st.device_id, st.device_token)
    } catch (e) {
      this.d.log('connect failed:', e.message)
      this.fails = (this.fails || 0) + 1
      this.scheduleRetry()
    } finally {
      this.connecting = false
    }
  }

  /**
   * After repeated failures, scan the old address's subnet (at most once a
   * minute) for the console with the remembered fingerprint. Returns the new
   * origin, or null.
   */
  async relocate(configured, server) {
    const now = Date.now()
    if (now - (this.lastScan || 0) < 60000) return null
    this.lastScan = now
    const { console_fp: fp } = await this.d.storage.get(['console_fp'])
    if (!fp) return null
    this.d.log('console unreachable; scanning the network for it')
    const found = await scanSubnet(server, fp, this.d.fetch)
    if (!found || found === server) return null
    await this.d.storage.set({ found_url: found, found_for: configured })
    this.d.log(`console moved from ${server} to ${found}`)
    this.fails = 0
    return found
  }

  /** Remembers the console's fingerprint, so a moved console can be recognised. */
  async rememberConsole(server) {
    try {
      const res = await this.d.fetch(`${server}/api/agent/identity`)
      const j = res.ok ? await res.json() : {}
      if (j.fingerprint) await this.d.storage.set({ console_fp: j.fingerprint })
    } catch {
      // older console without the endpoint: no relocation for now
    }
  }

  /** The OS Chrome runs on; "chromeos" for fakes and builds without device.os. */
  async os() {
    return (this.d.device.os && (await this.d.device.os())) || 'chromeos'
  }

  /** Enrollment is open: the device registers as pending and an operator approves it. */
  async register(server) {
    const res = await this.d.fetch(`${server}/api/agent/register`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        machine_id: await this.d.device.machineId(),
        hostname: await this.d.device.hostname(),
        os: await this.os(),
        os_version: this.d.device.osVersion(),
        arch: this.d.device.arch(),
        agent_type: AGENT_TYPE,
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
      this.fails = 0
      this.rememberConsole(server)
      this.send(T.HELLO, {
        protocol_version: PROTOCOL_VERSION,
        agent_version: AGENT_VERSION,
        agent_type: AGENT_TYPE,
        hostname: await this.d.device.hostname(),
        os: await this.os(),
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
      this.stopScreen()
      this.d.clearTimeout(this.hbTimer)
      // "device removed", or a handshake refused for bad credentials (the
      // browser hides the HTTP status, so ask the console directly).
      if ((ev.code === 1008 && /removed/.test(ev.reason || '')) || (!opened && (await this.credentialsRejected(server, id, token)))) {
        this.d.log('console rejected device credentials; re-enrolling')
        await this.d.storage.remove(['device_id', 'device_token'])
      }
      if (!opened) this.fails = (this.fails || 0) + 1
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

  sendBinary(bytes) {
    if (this.ws && this.ws.readyState === 1) this.ws.send(bytes)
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
      awake: await this.d.power.isOn(),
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
          await this.applyBlocking()
          this.checkPolicy().catch((e) => this.d.log('policy check failed:', e.message))
          return ok()
        }
        case ACTION.NOTIFY: {
          const text = String((cmd.params || {}).text || '')
          if (!text) return fail(CODE.BAD_REQUEST, 'invalid notify.show params')
          if (!this.d.notify) return fail(CODE.UNSUPPORTED, 'messages not available')
          await this.d.notify.show(text)
          return ok({ applied: true })
        }
        case ACTION.KEEP_AWAKE:
          await this.d.power.set(!!(cmd.params || {}).on)
          return ok()
        case ACTION.SCREEN_START:
          this.startScreen(cmd.params || {})
          return ok()
        case ACTION.SCREEN_STOP:
          this.stopScreen()
          return ok()
        case ACTION.SCREEN_KEYFRAME:
          if (this.screen) this.screen.keyframe = true
          return ok()
        case ACTION.FILE_FETCH:
          return this.fetchFile(cmd.params || {}, server, id, token)
        case ACTION.AGENT_UPDATE:
          return this.requestUpdate(cmd.params || {})
        default:
          return fail(CODE.UNSUPPORTED, `unsupported by the browser agent: ${cmd.action}`)
      }
    } catch (e) {
      return fail(CODE.ERROR, e.message)
    }
  }

  /**
   * "Update agent" from the console. The service worker can't write the
   * extension folder, so this opens the extension's update page (update.html),
   * which writes the new files with one click (or none, once permitted).
   * checkUpdate() is the safety net that reloads when new files are on disk.
   */
  async requestUpdate(params) {
    if (!this.d.updater) return fail(CODE.UNSUPPORTED, 'self-update is not available')
    const v = String(params.version || '')
    if (!/^\d+(\.\d+){0,3}$/.test(v)) return fail(CODE.BAD_REQUEST, 'invalid agent.update params')
    if (!versionNewer(v, AGENT_VERSION)) return ok({ up_to_date: true })
    await this.d.storage.set({ update_pending: v })
    await this.d.updater.openPage(`update.html?v=${encodeURIComponent(v)}`)
    this.d.log(`update to ${v} requested; update page opened`)
    return ok()
  }

  /**
   * Runs on start and on the keep-alive alarm. For an unpacked extension,
   * manifest.json is read from disk, so a newer version there means new files
   * were copied in: reload to run them (chrome.storage, and with it the
   * device's approval, survives a reload). Never during a running exam.
   * After the reload, closes the update page.
   */
  async checkUpdate() {
    const u = this.d.updater
    if (!u) return
    const st = await this.d.storage.get(['update_pending', 'policy'])
    if (st.update_pending && !versionNewer(st.update_pending, AGENT_VERSION)) {
      await this.d.storage.remove(['update_pending'])
      await u.closePage().catch(() => {})
      this.d.log(`updated to ${AGENT_VERSION}`)
    }
    let disk
    try {
      disk = await u.diskVersion()
    } catch {
      return
    }
    if (!versionNewer(disk, AGENT_VERSION)) return
    if (st.policy?.exam_id && st.policy.active) {
      if (!this.updateDeferred) this.d.log(`version ${disk} is on disk; reloading after the exam`)
      this.updateDeferred = true
      return
    }
    this.d.log(`version ${disk} is on disk; reloading`)
    u.reload()
  }

  /** Starts capture, or changes its profile when already running. */
  startScreen(params) {
    const p = { width: params.width || 640, fps: params.fps || 2, quality: params.quality || 60 }
    if (this.screen) {
      this.screen.params = p
      this.screen.keyframe = true
      return
    }
    this.screen = { params: p, timer: null, seq: 0, key: null, w: 0, h: 0, failed: false, keyframe: true, sentAt: 0 }
    this.scheduleCapture(0)
  }

  stopScreen() {
    if (!this.screen) return
    this.d.clearTimeout(this.screen.timer)
    this.screen = null
  }

  scheduleCapture(delay) {
    const sc = this.screen
    if (!sc) return
    sc.timer = this.d.setTimeout(async () => {
      await this.captureTick()
      if (this.screen === sc) this.scheduleCapture(Math.max(1000 / sc.params.fps, MIN_CAPTURE_MS))
    }, delay)
  }

  /**
   * One capture: the whole frame goes out as a single tile at (0,0). Frames
   * identical to the previous one are skipped unless a keyframe is due.
   */
  async captureTick() {
    const sc = this.screen
    if (!sc) return
    let shot
    try {
      shot = await this.d.screen.capture({ width: sc.params.width, quality: sc.params.quality })
    } catch {
      if (this.screen === sc && !sc.failed) {
        sc.failed = true
        sc.key = null
        this.emit(EVENT.SCREEN_INFO, { width: sc.w, height: sc.h, error: CAPTURE_ERROR })
      }
      return
    }
    if (this.screen !== sc) return
    if (sc.failed || shot.width !== sc.w || shot.height !== sc.h) {
      sc.failed = false
      sc.w = shot.width
      sc.h = shot.height
      sc.keyframe = true
      this.emit(EVENT.SCREEN_INFO, { width: sc.w, height: sc.h })
    }
    const now = this.d.now ? this.d.now() : Date.now()
    if (shot.key === sc.key && !sc.keyframe && now - sc.sentAt < REFRESH_MS) return
    sc.key = shot.key
    sc.keyframe = false
    sc.sentAt = now
    const header = frameHeader({ seq: ++sc.seq, w: sc.w, h: sc.h })
    const frame = new Uint8Array(header.length + shot.bytes.length)
    frame.set(header)
    frame.set(shot.bytes, header.length)
    this.sendBinary(frame)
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

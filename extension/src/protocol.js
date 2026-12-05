// Wire format shared with internal/protocol (Go). Keep the two in sync.

export const PROTOCOL_VERSION = 1

export const T = {
  HELLO: 'hello',
  HEARTBEAT: 'heartbeat',
  WELCOME: 'welcome',
  COMMAND: 'command',
  RESULT: 'result',
  EVENT: 'event',
}

export const ACTION = {
  PROCESSES: 'processes.list',
  LOCK_SET: 'lock.set',
  FILE_FETCH: 'file.fetch',
  POLICY_SET: 'policy.set',
  SCREEN_START: 'screen.start',
  SCREEN_STOP: 'screen.stop',
  SCREEN_KEYFRAME: 'screen.keyframe',
  KEEP_AWAKE: 'power.keep_awake',
  AGENT_UPDATE: 'agent.update',
  NOTIFY: 'notify.show',
}

export const CODE = { UNSUPPORTED: 'unsupported', BAD_REQUEST: 'bad_request', ERROR: 'error' }

export const EVENT = { FILE_PROGRESS: 'file.progress', POLICY_VIOLATION: 'policy.violation', SCREEN_INFO: 'screen.info' }

/**
 * Host glob → regex source, unanchored. "*" and "?" match host characters
 * only when `any` is a host class, so "*.example.com" can't swallow a path.
 */
function globSource(pattern, any = '.') {
  return pattern.replace(/[.+^${}()|[\]\\*?]/g, (c) => (c === '*' ? any + '*' : c === '?' ? any : '\\' + c))
}

/** Case-insensitive host glob ("*.example.com", "docs.google.com"). */
export function hostMatches(pattern, host) {
  const p = String(pattern).trim().toLowerCase()
  if (!p) return false
  return new RegExp('^' + globSource(p) + '$').test(String(host).toLowerCase())
}

/**
 * URL rules for ChromeOS (internal/policy evaluates process names on other
 * platforms). One violation per host; browser-internal pages are ignored.
 */
export function evaluateTabs(policy, tabs) {
  if (!policy || !policy.exam_id || !policy.active) return []
  const urls = policy.urls || []
  if (urls.length === 0 && policy.mode !== 'allowlist') return []
  const seen = new Set()
  const out = []
  for (const t of tabs) {
    let host
    try {
      const u = new URL(t.url || '')
      if (u.protocol !== 'http:' && u.protocol !== 'https:') continue
      host = u.hostname
    } catch {
      continue
    }
    if (seen.has(host)) continue
    const listed = urls.some((p) => hostMatches(p, host))
    const kind = policy.mode === 'allowlist' ? (listed ? '' : 'unlisted_url') : listed ? 'blocked_url' : ''
    if (!kind) continue
    seen.add(host)
    out.push({ exam_id: policy.exam_id, kind, name: host, detail: t.title || '' })
  }
  return out
}

/** Policy that blocks sites right now: ChromeOS enforces URL rules only while the exam runs. */
export function enforcing(policy) {
  if (!policy || !policy.exam_id || !policy.active) return false
  return policy.mode === 'allowlist' || (policy.urls || []).length > 0
}

export const BLOCKED_PAGE = '/blocked.html'

/**
 * declarativeNetRequest dynamic rules for a running exam. Only page loads
 * (main_frame, sub_frame) are judged, so allowed sites can still pull from
 * CDNs. The console host is always allowed. Blocked pages land on
 * `blockedUrl` (the extension's blocked.html) with ?host=. Empty when
 * nothing is enforced.
 */
export function buildBlockRules(policy, consoleHost, blockedUrl) {
  if (!enforcing(policy)) return []
  const host = (p) => '(' + globSource(String(p).trim().toLowerCase(), '[^/?#@:]') + ')'
  const page = (h) => '^https?://' + h + '(:[0-9]+)?([/?#]|$)'
  const globs = (policy.urls || []).map((u) => String(u).trim()).filter(Boolean)
  const redirect = blockedUrl
    ? { type: 'redirect', redirect: { regexSubstitution: blockedUrl + '?host=\\1' } }
    : { type: 'redirect', redirect: { extensionPath: BLOCKED_PAGE } }
  const rules = []
  let id = 1
  const add = (priority, action, regexFilter, resourceTypes) =>
    rules.push({ id: id++, priority, action, condition: { regexFilter, resourceTypes } })
  if (policy.mode === 'allowlist') {
    // Catch-all: any host form (IPv6, user@host) must hit it, so it is looser than page().
    add(1, redirect, '^https?://(?:[^/?#@]*@)?([^/?#]+)', ['main_frame'])
    add(1, { type: 'block' }, '^https?://', ['sub_frame'])
    for (const g of consoleHost ? [...globs, consoleHost] : globs) add(2, { type: 'allow' }, page(host(g)), ['main_frame', 'sub_frame'])
  } else {
    for (const g of globs) {
      if (consoleHost && hostMatches(g, consoleHost)) continue
      add(1, redirect, page(host(g)), ['main_frame'])
      add(1, { type: 'block' }, page(host(g)), ['sub_frame'])
    }
  }
  return rules
}

/** 16-byte binary frame header, same layout as protocol.FrameHeader (Go). */
export function frameHeader({ seq, w, h }) {
  const b = new Uint8Array(16)
  const v = new DataView(b.buffer)
  v.setUint8(0, PROTOCOL_VERSION)
  v.setUint8(1, 1) // FrameScreenTile; the whole frame travels as one tile at (0,0)
  v.setUint16(2, 0) // stream id: the console stamps each viewer's own
  v.setUint32(4, seq >>> 0)
  v.setUint16(8, 0)
  v.setUint16(10, 0)
  v.setUint16(12, w)
  v.setUint16(14, h)
  return b
}

export const CAPABILITIES = {
  monitoring: true,
  processes: true, // reported as open tabs
  lock: true, // fullscreen lock window: a deterrent only
  power: false,
  file_transfer: true,
  screen: true, // active browser tab only (chrome.tabs.captureVisibleTab)
  input: false,
  clipboard: false,
  keep_awake: true, // chrome.power.requestKeepAwake('display')
  self_update: true, // assisted: opens the update page, reloads when new files are on disk
  notify: true, // small popup window (notify.html), closes itself
}

const fpHex = (s) => String(s || '').toLowerCase().replace(/[^0-9a-f]/g, '')

/**
 * Finds the console after its IP changed: probes /api/agent/identity on every
 * address of the old URL's /24 (same scheme and port) and returns the origin
 * whose fingerprint matches, or null. Hostnames are not scanned.
 */
export async function scanSubnet(base, fp, fetchFn, { concurrency = 32, timeoutMs = 1500 } = {}) {
  let u
  try {
    u = new URL(base)
  } catch {
    return null
  }
  const m = /^(\d+)\.(\d+)\.(\d+)\.\d+$/.exec(u.hostname)
  const want = fpHex(fp)
  if (!m || !want) return null
  const hosts = []
  for (let i = 1; i < 255; i++) hosts.push(`${m[1]}.${m[2]}.${m[3]}.${i}`)
  let found = null
  let next = 0
  const probe = async (host) => {
    const origin = `${u.protocol}//${host}${u.port ? ':' + u.port : ''}`
    const ctl = new AbortController()
    const timer = setTimeout(() => ctl.abort(), timeoutMs)
    try {
      const res = await fetchFn(origin + '/api/agent/identity', { signal: ctl.signal })
      if (!res.ok) return
      const j = await res.json()
      if (j.service === 'proctornode-console' && fpHex(j.fingerprint) === want) found ??= origin
    } catch {
      // nothing there
    } finally {
      clearTimeout(timer)
    }
  }
  const worker = async () => {
    while (!found && next < hosts.length) await probe(hosts[next++])
  }
  await Promise.all(Array.from({ length: concurrency }, worker))
  return found
}

/** Dotted version compare: is a newer than b ("0.10.0" > "0.9.1")? Missing parts count as 0. */
export function versionNewer(a, b) {
  const pa = String(a || '').split('.')
  const pb = String(b || '').split('.')
  for (let i = 0; i < Math.max(pa.length, pb.length); i++) {
    const x = parseInt(pa[i], 10) || 0
    const y = parseInt(pb[i], 10) || 0
    if (x !== y) return x > y
  }
  return false
}

export function encode(type, payload, id) {
  const env = { type }
  if (id) env.id = id
  if (payload !== undefined) env.payload = payload
  return JSON.stringify(env)
}

export function decode(text) {
  const env = JSON.parse(text)
  if (!env || typeof env.type !== 'string' || !env.type) throw new Error('missing type')
  return env
}

export const ok = (data) => (data === undefined ? { ok: true } : { ok: true, data })
export const fail = (code, error) => ({ ok: false, code, error })

/** base64url without padding, as the console expects for pn-auth. */
export function b64url(text) {
  return btoa(text).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

/** Same rule as filetransfer.CleanName: base name only, no traversal. */
export function cleanName(name) {
  const base = String(name).split(/[\\/]/).pop().trim()
  if (!base || base === '.' || base === '..' || base.length > 255) throw new Error('invalid file name')
  return base
}

/**
 * Whether this browser needs the offscreen keep-alive: before Chrome 116,
 * WebSocket traffic doesn't keep an MV3 service worker alive. 109 is the
 * last Chrome/Edge for Windows 7 / 8.1 and the manifest's minimum.
 */
export function needsKeepalive(userAgent) {
  const m = /(?:Chrome|Chromium)\/(\d+)/.exec(userAgent || '')
  return !!m && Number(m[1]) < 116
}

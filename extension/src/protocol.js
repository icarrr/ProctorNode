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
}

export const CODE = { UNSUPPORTED: 'unsupported', BAD_REQUEST: 'bad_request', ERROR: 'error' }

export const EVENT = { FILE_PROGRESS: 'file.progress', POLICY_VIOLATION: 'policy.violation' }

/** Case-insensitive host glob ("*.example.com", "docs.google.com"). */
export function hostMatches(pattern, host) {
  const p = String(pattern).trim().toLowerCase()
  if (!p) return false
  const re = new RegExp('^' + p.replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*').replace(/\?/g, '.') + '$')
  return re.test(String(host).toLowerCase())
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

export const CAPABILITIES = {
  monitoring: true,
  processes: true, // reported as open tabs
  lock: true, // fullscreen lock window: a deterrent only
  power: false,
  file_transfer: true,
  screen: false,
  input: false,
  clipboard: false,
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

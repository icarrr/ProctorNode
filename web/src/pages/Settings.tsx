import { useEffect, useState } from 'preact/hooks'
import { api } from '../api'
import { formatTime } from '../format'
import type { EnrollmentToken, ServerInfo, SetupCommands, User } from '../types'
import { Confirm, Modal } from '../components/ui'

export function Settings() {
  const [info, setInfo] = useState<ServerInfo | null>(null)
  const [tokens, setTokens] = useState<EnrollmentToken[]>([])
  const [creating, setCreating] = useState(false)
  const [created, setCreated] = useState<{ token: string; setup?: SetupCommands } | null>(null)
  const [revoking, setRevoking] = useState<EnrollmentToken | null>(null)

  const reload = () => api.enrollmentTokens().then(setTokens)
  useEffect(() => {
    api.serverInfo().then(setInfo)
    reload()
  }, [])

  const serverURL = info?.urls.find((u) => !u.includes('localhost')) ?? info?.urls[0] ?? ''
  const now = Date.now() / 1000

  return (
    <div class="page">
      <h1>Settings</h1>

      <section class="card">
        <h2>Console</h2>
        {info && (
          <dl class="kv">
            <dt>Version</dt>
            <dd>{info.version}</dd>
            <dt>Addresses</dt>
            <dd>
              {info.urls.map((u) => (
                <div class="mono">{u}</div>
              ))}
            </dd>
            <dt>Certificate fingerprint</dt>
            <dd class="mono small break">{info.fingerprint || 'Plain HTTP (insecure dev mode) — no certificate'}</dd>
          </dl>
        )}
        <p class="hint">
          Agents pin this fingerprint on enrollment, so a rogue console on the LAN cannot impersonate this one. The
          setup commands shown for a new token already include it.
        </p>
      </section>

      <section class="card">
        <header class="room-head">
          <h2>Enrollment tokens</h2>
          <button class="btn btn-primary btn-small" onClick={() => setCreating(true)}>
            New token
          </button>
        </header>
        <p class="hint">
          An agent needs a valid token to register. One token can enroll many devices (e.g. a whole room) until it
          expires or is revoked. Revoking a token does not disconnect devices that are already enrolled.
        </p>
        {tokens.length > 0 && (
          <table class="table">
            <thead>
              <tr>
                <th>Label</th>
                <th>Created</th>
                <th>Expires</th>
                <th>Uses</th>
                <th>Status</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {tokens.map((t) => {
                const expired = t.expires_at !== null && t.expires_at < now
                const status = t.revoked ? 'Revoked' : expired ? 'Expired' : 'Active'
                return (
                  <tr>
                    <td>{t.label || <span class="muted">(no label)</span>}</td>
                    <td class="nowrap">{formatTime(t.created_at)}</td>
                    <td class="nowrap">{t.expires_at ? formatTime(t.expires_at) : 'Never'}</td>
                    <td>{t.uses}</td>
                    <td>
                      <span class={status === 'Active' ? 'badge badge-online' : 'badge badge-offline'}>{status}</span>
                    </td>
                    <td class="right">
                      {status === 'Active' && (
                        <button class="btn btn-small btn-danger-outline" onClick={() => setRevoking(t)}>
                          Revoke
                        </button>
                      )}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        )}
      </section>

      <Operators />
      <ChangePassword />

      {creating && (
        <CreateToken
          onClose={() => setCreating(false)}
          onCreated={(res) => {
            setCreating(false)
            setCreated(res)
            reload()
          }}
        />
      )}
      {created && info && (
        <Modal title="Enrollment token created" onClose={() => setCreated(null)} wide>
          <SetupInstructions info={info} serverURL={serverURL} token={created.token} setup={created.setup} />
          <div class="actions">
            <button class="btn btn-primary" onClick={() => setCreated(null)}>
              Done
            </button>
          </div>
        </Modal>
      )}
      {revoking && (
        <Confirm
          title="Revoke token?"
          message={`New agents can no longer enroll with "${revoking.label || 'this token'}". Already-enrolled devices keep working.`}
          confirmLabel="Revoke"
          onClose={() => setRevoking(null)}
          onConfirm={async () => {
            await api.revokeEnrollmentToken(revoking.id)
            await reload()
          }}
        />
      )}
    </div>
  )
}

function CreateToken({
  onClose,
  onCreated,
}: {
  onClose: () => void
  onCreated: (res: { token: string; setup?: SetupCommands }) => void
}) {
  const [label, setLabel] = useState('')
  const [ttl, setTtl] = useState('24')
  const [error, setError] = useState('')
  return (
    <Modal title="New enrollment token" onClose={onClose}>
      <form
        class="form"
        onSubmit={async (e) => {
          e.preventDefault()
          try {
            const res = await api.createEnrollmentToken(label, Number(ttl))
            onCreated(res)
          } catch (err) {
            setError((err as Error).message)
          }
        }}
      >
        <label>
          Label
          <input placeholder="e.g. Room A deployment" value={label} onInput={(e) => setLabel(e.currentTarget.value)} autoFocus />
        </label>
        <label>
          Expires after
          <select value={ttl} onChange={(e) => setTtl(e.currentTarget.value)}>
            <option value="1">1 hour</option>
            <option value="24">24 hours</option>
            <option value="168">7 days</option>
            <option value="0">Never</option>
          </select>
        </label>
        {error && <p class="error">{error}</p>}
        <div class="actions">
          <button type="button" class="btn" onClick={onClose}>
            Cancel
          </button>
          <button class="btn btn-primary">Create</button>
        </div>
      </form>
    </Modal>
  )
}

/** One-line client setup for a new token, plus the manual install as a fallback. */
function SetupInstructions({
  info,
  serverURL,
  token,
  setup,
}: {
  info: ServerInfo
  serverURL: string
  token: string
  setup?: SetupCommands
}) {
  const has = (os: string) => info.agent_platforms.some((p) => p.startsWith(os + '-'))
  const missing = ['linux', 'windows'].filter((os) => !has(os))
  const manual =
    `proctornode-agent install --server ${serverURL} --enroll-token ${token}` +
    (info.fingerprint ? ` --fingerprint ${info.fingerprint}` : '')
  return (
    <>
      <p>Copy it now — it is not shown again. Paste one line on each client to download and install the agent.</p>
      {setup && (
        <>
          <h3>Linux (as root)</h3>
          <CopyBlock text={setup.linux} />
          <h3>Windows (PowerShell as Administrator)</h3>
          <CopyBlock text={setup.windows} />
          <p class="hint">
            The commands use <code>{setup.url}</code> and only trust this console's certificate. If clients reach the
            console by another address, change it in the command. Windows needs the built-in Windows PowerShell 5.1,
            not PowerShell 7.
          </p>
        </>
      )}
      {missing.length > 0 && (
        <p class="error">
          No {missing.join(' or ')} agent binary next to the console, so setup on {missing.join('/')} clients will fail.
          Put <code>proctornode-agent-&lt;os&gt;-&lt;arch&gt;</code> files (from <code>make dist</code>) beside the
          console executable, or start it with <code>--agents-dir</code>.
        </p>
      )}
      <details>
        <summary>Manual install (agent binary already on the client)</summary>
        <p>Token:</p>
        <CopyBlock text={token} />
        <p>As Administrator / root:</p>
        <CopyBlock text={manual} />
        <p class="hint">
          Omit <code>--server</code> to let the agent find this console by LAN discovery (UDP 8081).
        </p>
      </details>
    </>
  )
}

function CopyBlock({ text }: { text: string }) {
  const [copied, setCopied] = useState(false)
  return (
    <div class="copy-block">
      <pre class="code">{text}</pre>
      <button
        type="button"
        class="btn btn-small"
        onClick={async () => {
          try {
            await navigator.clipboard.writeText(text)
            setCopied(true)
            setTimeout(() => setCopied(false), 1500)
          } catch {
            // Clipboard API unavailable: the block is user-select: all, so select + copy still works.
          }
        }}
      >
        {copied ? 'Copied' : 'Copy'}
      </button>
    </div>
  )
}

/** Operator accounts. Every operator has full rights (the PRD defines no roles). */
function Operators() {
  const [users, setUsers] = useState<User[]>([])
  const [me, setMe] = useState<User | null>(null)
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [deleting, setDeleting] = useState<User | null>(null)

  const reload = () => api.users().then(setUsers)
  useEffect(() => {
    reload()
    api.me().then(setMe)
  }, [])

  return (
    <section class="card">
      <h2>Operators</h2>
      <p class="hint">Every operator can do everything in the console. Each action is recorded under their name in the audit log.</p>
      <table class="table">
        <tbody>
          {users.map((u) => (
            <tr>
              <td>
                {u.username} {me?.id === u.id && <span class="muted">(you)</span>}
              </td>
              <td class="right">
                {me?.id !== u.id && users.length > 1 && (
                  <button class="btn btn-small btn-danger-outline" onClick={() => setDeleting(u)}>
                    Remove
                  </button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <form
        class="toolbar"
        onSubmit={async (e) => {
          e.preventDefault()
          setError('')
          try {
            await api.createUser(username, password)
            setUsername('')
            setPassword('')
            reload()
          } catch (err) {
            setError((err as Error).message)
          }
        }}
      >
        <input placeholder="New operator name" value={username} onInput={(e) => setUsername(e.currentTarget.value)} required autoComplete="off" />
        <input
          type="password"
          placeholder="Initial password (min 8)"
          value={password}
          onInput={(e) => setPassword(e.currentTarget.value)}
          minLength={8}
          required
          autoComplete="new-password"
        />
        <button class="btn btn-primary">Add operator</button>
        {error && <span class="error">{error}</span>}
      </form>
      {deleting && (
        <Confirm
          title={`Remove ${deleting.username}?`}
          message="They are signed out everywhere and can no longer log in. Their past actions stay in the audit log."
          confirmLabel="Remove operator"
          onClose={() => setDeleting(null)}
          onConfirm={async () => {
            await api.deleteUser(deleting.id)
            await reload()
          }}
        />
      )}
    </section>
  )
}

function ChangePassword() {
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [repeat, setRepeat] = useState('')
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null)
  return (
    <section class="card">
      <h2>Your password</h2>
      <form
        class="toolbar"
        onSubmit={async (e) => {
          e.preventDefault()
          if (next !== repeat) {
            setMsg({ ok: false, text: 'The new passwords do not match.' })
            return
          }
          try {
            await api.changePassword(current, next)
            setCurrent('')
            setNext('')
            setRepeat('')
            setMsg({ ok: true, text: 'Password changed. Your other sessions were signed out.' })
          } catch (err) {
            setMsg({ ok: false, text: (err as Error).message })
          }
        }}
      >
        <input type="password" placeholder="Current password" value={current} onInput={(e) => setCurrent(e.currentTarget.value)} required autoComplete="current-password" />
        <input type="password" placeholder="New password (min 8)" value={next} onInput={(e) => setNext(e.currentTarget.value)} minLength={8} required autoComplete="new-password" />
        <input type="password" placeholder="Repeat new password" value={repeat} onInput={(e) => setRepeat(e.currentTarget.value)} required autoComplete="new-password" />
        <button class="btn btn-primary">Change password</button>
      </form>
      {msg && <p class={msg.ok ? 'check-ok' : 'error'}>{msg.text}</p>}
    </section>
  )
}

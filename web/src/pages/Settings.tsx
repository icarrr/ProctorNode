import { useEffect, useState } from 'preact/hooks'
import { api } from '../api'
import { formatTime } from '../format'
import type { BlockedMachine, Role, ServerInfo, User } from '../types'
import { Confirm, ME_CHANGED, Modal, useIsAdmin, useMe } from '../components/ui'

const ROLE_LABEL: Record<Role, string> = { admin: 'Admin', proctor: 'Proctor' }

// Same lines as internal/server/landing/landing.html.tmpl.
const STOP_WINDOWS = '& "$env:ProgramFiles\\ProctorNode\\proctornode-agent.exe" stop'
const STOP_LINUX = 'sudo /usr/local/bin/proctornode-agent stop'
// Files are deleted only if the uninstall worked (it fails without admin rights).
const UNINSTALL_WINDOWS =
  '& "$env:ProgramFiles\\ProctorNode\\proctornode-agent.exe" uninstall; if($?){Start-Sleep 2; ' +
  'Remove-Item -Recurse -Force "$env:ProgramFiles\\ProctorNode","$env:ProgramData\\ProctorNode"}'
const UNINSTALL_LINUX =
  "sudo sh -c '/usr/local/bin/proctornode-agent uninstall && rm -rf /usr/local/bin/proctornode-agent " +
  "/var/lib/proctornode/agent.json /var/lib/proctornode/logs'"

export function Settings() {
  const [info, setInfo] = useState<ServerInfo | null>(null)
  useEffect(() => {
    api.serverInfo().then(setInfo)
  }, [])
  const serverURL = info?.urls.find((u) => !u.includes('localhost')) ?? info?.urls[0] ?? ''
  const admin = useIsAdmin()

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
            <dd class="mono small break">{info.fingerprint === PUBLIC_CA ? 'Public certificate (checked by hostname)' : info.fingerprint || 'Plain HTTP (insecure dev mode) — no certificate'}</dd>
          </dl>
        )}
        {info?.fingerprint !== PUBLIC_CA && (
          <p class="hint">
            Agents pin this fingerprint on enrollment, so a rogue console on the LAN cannot impersonate this one. The
            setup commands below already include it.
          </p>
        )}
      </section>

      <section class="card">
        <h2>Add devices</h2>
        <p class="hint">
          Paste one line on each client. No token is needed: the device shows up on the Dashboard under{' '}
          <em>New devices waiting for approval</em>, and only an operator can approve it and put it in a room.
        </p>
        {info && <SetupInstructions info={info} serverURL={serverURL} />}
      </section>

      <section class="card">
        <h2>Stop or remove an agent</h2>
        <p class="hint">
          Paste a line on the client: on Windows in PowerShell as Administrator, on Linux in a terminal. It asks for
          the <strong>stop code</strong> below, which is the same for every device. Both stop monitoring and unblock websites. The
          lines are also on the public page, so you can copy them on the client without signing in. If the PC is locked, unlock it first. To lift only the exam rules, move the
          device out of the exam's room instead.
        </p>
        <StopCode />
        <h3>Stop until the next restart: Windows</h3>
        <CopyBlock text={STOP_WINDOWS} />
        <h3>Stop until the next restart: Linux</h3>
        <CopyBlock text={STOP_LINUX} />
        <p class="hint">
          The device shows as offline. To resume sooner, run the same line with <code>start</code> instead of{' '}
          <code>stop</code>.
        </p>
        <h3>Remove: Windows</h3>
        <CopyBlock text={UNINSTALL_WINDOWS} />
        <h3>Remove: Linux</h3>
        <CopyBlock text={UNINSTALL_LINUX} />
        <p class="hint">
          Exam files already received stay on the PC. Then open the device here and click <strong>Remove</strong>. Untick <em>Also block this machine</em> if you will
          install it again. For the browser extension, remove it in <code>chrome://extensions</code> instead.
        </p>
      </section>

      {admin && <BlockedMachines />}
      {admin && <Operators />}
      <ChangePassword />
    </div>
  )
}

/** Sent instead of a fingerprint when this page is open on the console's public_url. */
const PUBLIC_CA = 'public-ca'

/** One-line client setup, plus the manual install as a fallback. */
function SetupInstructions({ info, serverURL }: { info: ServerInfo; serverURL: string }) {
  const setup = info.setup
  const has = (os: string) => info.agent_platforms.some((p) => p.startsWith(os + '-'))
  const missing = ['linux', 'windows'].filter((os) => !has(os))
  const hasLegacy = has('windows7')
  const isPublic = info.fingerprint === PUBLIC_CA
  const manual =
    `proctornode-agent install --server ${serverURL}` + (info.fingerprint ? ` --fingerprint ${info.fingerprint}` : '')
  return (
    <>
      {setup && (
        <>
          <h3>Linux (as root)</h3>
          <CopyBlock text={setup.linux} />
          <h3>Windows (PowerShell as Administrator)</h3>
          <CopyBlock text={setup.windows} />
          <p class="hint">
            The commands use <code>{setup.url}</code>{isPublic ? '' : " and only trust this console's certificate"}. If clients reach the
            console by another address, change it in the command. Windows needs the built-in Windows PowerShell (2.0
            to 5.1), not PowerShell 7.
          </p>
          <h3>Windows 7 / 8.1 (PowerShell as Administrator)</h3>
          {setup.windows7 ? (
            <>
              <CopyBlock text={setup.windows7} />
              <p class="hint">
                Use this when the line above fails with <em>cannot convert value "3072"</em> (Windows 7's .NET has no
                TLS 1.2). It downloads the <code>windows7</code> agent over plain HTTP and checks it against the
                checksum inside the line, so copy the line again after the agent builds change. The agent itself then
                talks HTTPS to this console.
              </p>
            </>
          ) : (
            <p class="hint">
              {isPublic
                ? 'No one-line setup through the public address.'
                : hasLegacy
                ? "Not available: the console's plain-HTTP listener (redirect_listen) is off."
                : 'No windows7 agent build next to this console yet.'}{' '}
              Copy <code>proctornode-agent-windows7-&lt;arch&gt;.exe</code> to the PC and use the manual install below.
            </p>
          )}
          <p class="hint">
            Windows 7 SP1 needs the updates KB3125574, KB4474419 and KB4490628, and Windows 8.1 needs KB2919355,
            or the agent won't start. Windows 8.0 isn't supported: upgrade it to 8.1.
          </p>
          {setup.chromebook && (
            <>
              <h3>Chromebook, or Chrome / Edge on any computer (open in that browser)</h3>
              <CopyBlock text={setup.chromebook} />
              <p class="hint">
                The page has a <strong>Download agent</strong> button and four short steps (extract, Developer mode, Load
                unpacked). No Google Admin needed. {!isPublic && 'Browser agents talk plain HTTP to the console, so their traffic is not encrypted on the LAN. '}
                A student can remove the extension (the device then shows as offline). For
                school-managed Chromebooks, force-install it through Google Admin instead (see{' '}
                <code>extension/README.md</code>).
              </p>
              <p class="hint">
                On Windows, macOS and Linux the extension sees only that browser: other browsers and apps aren't watched,
                and lock is a fullscreen window that Alt+Tab can leave. Use the native agent above where you can install
                it; use the extension for Macs and PCs where you can't. Install one or the other on a PC, not both.
              </p>
            </>
          )}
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
        <p>As Administrator / root:</p>
        <CopyBlock text={manual} />
        <p class="hint">
          Omit <code>--server</code> to let the agent find this console by LAN discovery (UDP 8081).
        </p>
      </details>
    </>
  )
}

/** The code `proctornode-agent stop|uninstall` asks for, shared by all devices. */
function StopCode() {
  const [code, setCode] = useState('')
  const [next, setNext] = useState('')
  const [busy, setBusy] = useState(false)
  const [saved, setSaved] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    api.stopCode().then((r) => setCode(r.code), (err) => setError((err as Error).message))
  }, [])
  return (
    <>
      <h3>Stop code</h3>
      {code && <CopyBlock text={code} />}
      <form
        class="toolbar"
        onSubmit={async (e) => {
          e.preventDefault()
          setBusy(true)
          setSaved(false)
          setError('')
          try {
            setCode((await api.setStopCode(next)).code)
            setNext('')
            setSaved(true)
          } catch (err) {
            setError((err as Error).message)
          }
          setBusy(false)
        }}
      >
        <input
          aria-label="New stop code"
          placeholder="New stop code"
          value={next}
          onInput={(e) => setNext(e.currentTarget.value)}
          required
          autoComplete="off"
        />
        <button class="btn btn-primary" disabled={busy}>
          Change code
        </button>
        {saved && <span role="status">Stop code changed.</span>}
        {error && (
          <span class="error" role="alert">
            {error}
          </span>
        )}
      </form>
      <p class="hint">
        8 to 32 letters and digits; upper or lower case, spaces and dashes don't matter. Online devices get a new code
        right away. A device that is offline keeps asking for the old one until it connects again.
      </p>
    </>
  )
}

/** Machines rejected by an operator. Their agents cannot register until unblocked. */
function BlockedMachines() {
  const [list, setList] = useState<BlockedMachine[]>([])
  const [unblocking, setUnblocking] = useState<BlockedMachine | null>(null)
  const reload = () => api.blockedMachines().then(setList)
  useEffect(() => {
    reload()
  }, [])
  if (list.length === 0) return null
  return (
    <section class="card">
      <h2>Blocked machines</h2>
      <p class="hint">These machines were rejected or removed with blocking. Their agents cannot register again until unblocked.</p>
      <table class="table">
        <thead>
          <tr>
            <th>Hostname</th>
            <th>Machine ID</th>
            <th>Blocked</th>
            <th>By</th>
            <th />
          </tr>
        </thead>
        <tbody>
          {list.map((b) => (
            <tr>
              <td>{b.hostname || <span class="muted">(unknown)</span>}</td>
              <td class="mono small break">{b.machine_id}</td>
              <td class="nowrap">{formatTime(b.blocked_at)}</td>
              <td>{b.blocked_by}</td>
              <td class="right">
                <button class="btn btn-small" onClick={() => setUnblocking(b)}>
                  Unblock
                </button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {unblocking && (
        <Confirm
          title={`Unblock ${unblocking.hostname || 'machine'}?`}
          message="Its agent can register again and will appear as a new device waiting for approval."
          confirmLabel="Unblock"
          onClose={() => setUnblocking(null)}
          onConfirm={async () => {
            await api.unblockMachine(unblocking.machine_id)
            await reload()
          }}
        />
      )}
    </section>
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

/**
 * Operator accounts, admins only. Admins add, rename (including the first-run
 * "admin") or remove accounts, reset passwords and set roles; the console
 * refuses to change your own role or to leave no admin.
 */
function Operators() {
  const me = useMe()
  const [users, setUsers] = useState<User[]>([])
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [role, setRole] = useState<Role>('proctor')
  const [error, setError] = useState('')
  const [roleError, setRoleError] = useState('')
  const [deleting, setDeleting] = useState<User | null>(null)
  const [renaming, setRenaming] = useState<User | null>(null)
  const [resetting, setResetting] = useState<User | null>(null)

  const reload = () => api.users().then(setUsers)
  useEffect(() => {
    reload()
  }, [])

  const changeRole = async (u: User, next: Role) => {
    setRoleError('')
    try {
      await api.setRole(u.id, next)
    } catch (err) {
      setRoleError(`${u.username}: ${(err as Error).message}`)
    }
    // Reload either way so a refused change snaps the select back.
    await reload()
  }

  return (
    <section class="card">
      <h2>Operators</h2>
      <p class="hint">
        <strong>Admins</strong> can do everything, including managing operators, approving and removing devices, rooms,
        and deleting files and exams. <strong>Proctors</strong> run exams: lock, unlock, messages, alerts and exam steps.
        Each action is recorded under the operator's name in the audit log.
      </p>
      {roleError && (
        <p class="error" role="alert">
          {roleError}
        </p>
      )}
      <table class="table">
        <tbody>
          {users.map((u) => (
            <tr>
              <td>
                {u.username} {me?.id === u.id && <span class="muted">(you)</span>}
              </td>
              <td>
                {me?.id === u.id ? (
                  ROLE_LABEL[u.role]
                ) : (
                  <select aria-label={`Role of ${u.username}`} value={u.role} onChange={(e) => changeRole(u, e.currentTarget.value as Role)}>
                    <option value="admin">{ROLE_LABEL.admin}</option>
                    <option value="proctor">{ROLE_LABEL.proctor}</option>
                  </select>
                )}
              </td>
              <td class="right">
                <div class="actions">
                  <button class="btn btn-small" onClick={() => setRenaming(u)}>
                    Rename
                  </button>
                  {me?.id !== u.id && (
                    <button class="btn btn-small" onClick={() => setResetting(u)}>
                      Reset password
                    </button>
                  )}
                  {me?.id !== u.id && users.length > 1 && (
                    <button class="btn btn-small btn-danger-outline" onClick={() => setDeleting(u)}>
                      Remove
                    </button>
                  )}
                </div>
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
            await api.createUser(username, password, role)
            setUsername('')
            setPassword('')
            setRole('proctor')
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
        <select aria-label="Role of the new operator" value={role} onChange={(e) => setRole(e.currentTarget.value as Role)}>
          <option value="proctor">{ROLE_LABEL.proctor}</option>
          <option value="admin">{ROLE_LABEL.admin}</option>
        </select>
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
      {renaming && (
        <RenameOperator
          user={renaming}
          self={me?.id === renaming.id}
          onClose={() => setRenaming(null)}
          onDone={async (u) => {
            if (me?.id === u.id) dispatchEvent(new Event(ME_CHANGED))
            await reload()
          }}
        />
      )}
      {resetting && <ResetPassword user={resetting} onClose={() => setResetting(null)} />}
    </section>
  )
}

/** Renames an account; sessions stay valid. Past audit entries keep the old name. */
function RenameOperator(props: { user: User; self: boolean; onClose: () => void; onDone: (u: User) => Promise<void> }) {
  const [name, setName] = useState(props.user.username)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  return (
    <Modal title={`Rename ${props.user.username}`} onClose={props.onClose}>
      <form
        class="form"
        onSubmit={async (e) => {
          e.preventDefault()
          setBusy(true)
          setError('')
          try {
            await props.onDone(await api.renameUser(props.user.id, name))
            props.onClose()
          } catch (err) {
            setError((err as Error).message)
            setBusy(false)
          }
        }}
      >
        <label>
          New name
          <input value={name} onInput={(e) => setName(e.currentTarget.value)} required autoFocus autoComplete="off" />
        </label>
        <p class="hint">
          {props.self ? 'You stay signed in; use the new name next time you log in.' : 'They stay signed in; they use the new name next time they log in.'}{' '}
          Past audit entries keep the old name.
        </p>
        {error && <p class="error">{error}</p>}
        <div class="actions">
          <button type="button" class="btn" onClick={props.onClose} disabled={busy}>
            Cancel
          </button>
          <button class="btn btn-primary" disabled={busy || name.trim() === '' || name.trim() === props.user.username}>
            Rename
          </button>
        </div>
      </form>
    </Modal>
  )
}

/** Sets a new password for another operator who forgot theirs. */
function ResetPassword(props: { user: User; onClose: () => void }) {
  const [next, setNext] = useState('')
  const [repeat, setRepeat] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  return (
    <Modal title={`Reset password for ${props.user.username}`} onClose={props.onClose}>
      <form
        class="form"
        onSubmit={async (e) => {
          e.preventDefault()
          if (next !== repeat) {
            setError('The passwords do not match.')
            return
          }
          setBusy(true)
          setError('')
          try {
            await api.resetPassword(props.user.id, next)
            props.onClose()
          } catch (err) {
            setError((err as Error).message)
            setBusy(false)
          }
        }}
      >
        <label>
          New password
          <input type="password" value={next} onInput={(e) => setNext(e.currentTarget.value)} minLength={8} required autoFocus autoComplete="new-password" />
        </label>
        <label>
          Repeat new password
          <input type="password" value={repeat} onInput={(e) => setRepeat(e.currentTarget.value)} minLength={8} required autoComplete="new-password" />
        </label>
        <p class="hint">They are signed out everywhere and must log in with the new password. Tell it to them in person.</p>
        {error && <p class="error">{error}</p>}
        <div class="actions">
          <button type="button" class="btn" onClick={props.onClose} disabled={busy}>
            Cancel
          </button>
          <button class="btn btn-primary" disabled={busy}>
            Set password
          </button>
        </div>
      </form>
    </Modal>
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

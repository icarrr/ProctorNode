import { useEffect, useState } from 'preact/hooks'
import { api } from '../api'
import { formatTime } from '../format'
import type { AuditEntry } from '../types'
import { Empty } from '../components/ui'

const PAGE = 100

const actions = [
  'LOGIN',
  'LOGIN_FAILED',
  'LOGOUT',
  'DEVICE_REGISTERED',
  'APPROVE_DEVICE',
  'UPDATE_DEVICE',
  'REMOVE_DEVICE',
  'CREATE_ROOM',
  'RENAME_ROOM',
  'DELETE_ROOM',
  'BLOCK_DEVICE',
  'UNBLOCK_DEVICE',
  'INSTALL_SCRIPT_FETCHED',
  'CREATE_USER',
  'CHANGE_PASSWORD',
  'RENAME_USER',
  'RESET_PASSWORD',
  'SET_ROLE',
  'CHANGE_STOP_CODE',
  'RESTART_DEVICE',
  'SHUTDOWN_DEVICE',
  'UPLOAD_FILE',
  'DELETE_FILE',
  'SEND_FILE',
  'LOCK_DEVICE',
  'UNLOCK_DEVICE',
  'REMOTE_SESSION_STARTED',
  'REMOTE_SESSION_ENDED',
  'EXAM_CREATED',
  'EXAM_UPDATED',
  'EXAM_READY',
  'EXAM_RUNNING',
  'EXAM_FINISHING',
  'EXAM_COMPLETED',
  'EXAM_PREPARING',
  'EXAM_DELETED',
  'ALERT_ACKNOWLEDGED',
  'DELETE_USER',
  'LOGIN_THROTTLED',
]

export function Audit() {
  const [entries, setEntries] = useState<AuditEntry[]>([])
  const [action, setAction] = useState('')
  const [actor, setActor] = useState('')
  const [q, setQ] = useState('')
  const [more, setMore] = useState(false)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

  const load = async (append: boolean) => {
    setLoading(true)
    setError('')
    try {
      const before = append && entries.length ? entries[entries.length - 1].id : undefined
      const page = await api.audit({ action, actor, q, before, limit: PAGE })
      setEntries(append ? [...entries, ...page] : page)
      setMore(page.length === PAGE)
    } catch (e) {
      setError((e as Error).message)
    }
    setLoading(false)
  }

  useEffect(() => {
    const t = setTimeout(() => load(false), 250) // debounce typing
    return () => clearTimeout(t)
  }, [action, actor, q])

  return (
    <div class="page">
      <h1>Audit log</h1>
      <section class="toolbar">
        <select value={action} onChange={(e) => setAction(e.currentTarget.value)}>
          <option value="">All actions</option>
          {actions.map((a) => (
            <option value={a}>{a}</option>
          ))}
        </select>
        <input placeholder="Operator" value={actor} onInput={(e) => setActor(e.currentTarget.value)} />
        <input class="search" type="search" placeholder="Search target or detail" value={q} onInput={(e) => setQ(e.currentTarget.value)} />
        <button class="btn" onClick={() => load(false)}>
          Refresh
        </button>
      </section>
      {error && <p class="error">{error}</p>}
      {entries.length === 0 && !loading ? (
        <Empty>No audit entries match.</Empty>
      ) : (
        <section class="card">
          <table class="table">
            <thead>
              <tr>
                <th>Time</th>
                <th>Operator</th>
                <th>Action</th>
                <th>Target</th>
                <th>Detail</th>
                <th>Result</th>
              </tr>
            </thead>
            <tbody>
              {entries.map((e) => (
                <tr>
                  <td class="nowrap">{formatTime(e.created_at)}</td>
                  <td>{e.actor}</td>
                  <td class="mono small">{e.action}</td>
                  <td>{e.target}</td>
                  <td class="muted">{e.detail}</td>
                  <td>
                    <span class={e.result === 'SUCCESS' ? 'badge badge-online' : 'badge badge-offline'}>{e.result}</span>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {more && (
            <div class="actions center">
              <button class="btn" disabled={loading} onClick={() => load(true)}>
                {loading ? 'Loading…' : 'Load more'}
              </button>
            </div>
          )}
        </section>
      )}
    </div>
  )
}

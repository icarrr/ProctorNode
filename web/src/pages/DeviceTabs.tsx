import { useEffect, useState } from 'preact/hooks'
import { api } from '../api'
import { isBrowserAgent } from '../format'
import { ActionDialog, type ActionDef, ineligibleReason, useActions } from '../actions'
import type { Device, ProcessInfo } from '../types'
import { Empty } from '../components/ui'

const REFRESH_MS = 5000

/** Live process list (PRD §15), refreshed while the tab is open. */
export function ProcessesTab({ device }: { device: Device }) {
  const [procs, setProcs] = useState<ProcessInfo[] | null>(null)
  const [error, setError] = useState('')
  const [filter, setFilter] = useState('')
  const isChrome = isBrowserAgent(device)
  const [sort, setSort] = useState<'cpu' | 'rss' | 'name'>(isChrome ? 'name' : 'cpu')
  const blocked = !device.approved
    ? 'Approve this device to see its processes.'
    : !device.online
      ? 'Device is offline.'
      : !device.capabilities.processes
        ? 'This device does not report processes.'
        : ''

  useEffect(() => {
    if (blocked) return
    let alive = true
    let timer: number | undefined
    const load = async () => {
      try {
        const list = await api.processes(device.id)
        if (alive) {
          setProcs(list)
          setError('')
        }
      } catch (e) {
        if (alive) setError((e as Error).message)
      }
      if (alive) timer = window.setTimeout(load, REFRESH_MS)
    }
    load()
    return () => {
      alive = false
      clearTimeout(timer)
    }
  }, [device.id, blocked])

  if (blocked) return <Empty>{blocked}</Empty>
  if (!procs) return <Empty>{error || 'Loading processes…'}</Empty>

  const violating = new Set((device.telemetry?.violations ?? []).map((v) => v.toLowerCase()))
  const q = filter.trim().toLowerCase()
  const rows = procs
    .filter((p) => !q || p.name.toLowerCase().includes(q) || p.user.toLowerCase().includes(q) || String(p.pid) === q)
    .sort((a, b) => (sort === 'name' ? a.name.localeCompare(b.name) : sort === 'rss' ? b.rss - a.rss : b.cpu - a.cpu))

  const th = (key: typeof sort, label: string) => (
    <th class={`sortable ${sort === key ? 'sorted' : ''}`} onClick={() => setSort(key)} aria-sort={sort === key ? 'descending' : 'none'}>
      {label}
    </th>
  )

  return (
    <section class="card">
      <div class="toolbar">
        <input
          class="search"
          type="search"
          placeholder={isChrome ? 'Filter by title or URL' : 'Filter by name, user or PID'}
          value={filter}
          onInput={(e) => setFilter(e.currentTarget.value)}
        />
        <span class="muted">
          {rows.length} of {procs.length} {isChrome ? 'open tabs' : 'processes'} · refreshes every 5 s
        </span>
      </div>
      {error && <p class="error">Last refresh failed: {error}</p>}
      {isChrome ? (
        <table class="table">
          <thead>
            <tr>
              {th('name', 'Title')}
              <th>URL</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((p) => (
              <tr>
                <td>{p.name}</td>
                <td class="mono small break">{p.user}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : (
      <table class="table">
        <thead>
          <tr>
            {th('name', 'Name')}
            <th>PID</th>
            <th>User</th>
            {th('cpu', 'CPU')}
            {th('rss', 'Memory')}
          </tr>
        </thead>
        <tbody>
          {rows.slice(0, 300).map((p) => (
            <tr class={violating.has(p.name.toLowerCase()) ? 'row-alert' : ''}>
              <td>
                {violating.has(p.name.toLowerCase()) && <span title="Breaks the exam policy">⚠ </span>}
                {p.name}
              </td>
              <td class="mono">{p.pid}</td>
              <td class="muted">{p.user}</td>
              <td class="mono">{p.cpu.toFixed(1)}%</td>
              <td class="mono">{formatBytes(p.rss)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      )}
      {rows.length > 300 && <p class="hint">Showing the first 300. Use the filter to narrow down.</p>}
    </section>
  )
}

function formatBytes(n: number): string {
  if (n >= 1 << 30) return `${(n / (1 << 30)).toFixed(1)} GB`
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(0)} MB`
  return `${(n / 1024).toFixed(0)} KB`
}

/** Single-device actions (PRD §18). */
export function ActionsTab({ device }: { device: Device }) {
  const [running, setRunning] = useState<ActionDef | null>(null)
  const actions = useActions()
  return (
    <section class="card">
      <h2>Actions</h2>
      <div class="action-grid">
        {actions.map((a) => {
          const reason = ineligibleReason(device, a)
          return (
            <div class="action-item">
              <button class={a.destructive ? 'btn btn-danger-outline' : 'btn'} disabled={reason !== null} onClick={() => setRunning(a)}>
                {a.label}
              </button>
              <span class="muted small">{reason ? `Unavailable: ${reason}` : a.destructive ? 'Asks for confirmation' : ''}</span>
            </div>
          )
        })}
      </div>
      {running && <ActionDialog action={running} devices={[device]} onClose={() => setRunning(null)} />}
    </section>
  )
}

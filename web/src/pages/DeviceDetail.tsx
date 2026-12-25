import { useState } from 'preact/hooks'
import { api } from '../api'
import { live, useLive } from '../live'
import { formatAgo, formatTime, formatUptime, isBrowserAgent, osLabel } from '../format'
import type { Capabilities } from '../types'
import { Confirm, DeviceForm, Empty, LockBadge, AwakeBadge, Meter, Modal, StatusBadge, UpdateBadge } from '../components/ui'
import { ActionsTab, ProcessesTab } from './DeviceTabs'
import { TransferList } from '../components/files'
import { ScreenTab } from './ScreenTab'

const TABS = [
  { key: 'overview', label: 'Overview' },
  { key: 'screen', label: 'Screen' },
  { key: 'processes', label: 'Processes' },
  { key: 'files', label: 'Files' },
  { key: 'actions', label: 'Actions' },
]

const capabilityLabels: [keyof Capabilities, string][] = [
  ['monitoring', 'Monitoring'],
  ['processes', 'Process monitoring'],
  ['lock', 'Lock / Unlock'],
  ['power', 'Restart / Shutdown'],
  ['file_transfer', 'File transfer'],
  ['screen', 'Screen capture'],
  ['input', 'Remote input'],
  ['clipboard', 'Clipboard'],
]

export function DeviceDetail({ id, tab }: { id: string; tab: string }) {
  const { devices, rooms, loaded } = useLive()
  const [editing, setEditing] = useState(false)
  const [removing, setRemoving] = useState(false)
  const [blockOnRemove, setBlockOnRemove] = useState(true)
  const d = devices.get(id)

  if (!d) {
    return (
      <div class="page">
        <a class="back" href="#/">← Dashboard</a>
        <Empty>{loaded ? 'This device no longer exists.' : 'Loading…'}</Empty>
      </div>
    )
  }
  const room = rooms.find((r) => r.id === d.room_id)
  const t = d.telemetry

  return (
    <div class="page">
      <a class="back" href="#/">← Dashboard</a>
      <header class="detail-head">
        <div>
          <h1>
            {d.name} <StatusBadge device={d} /> <LockBadge device={d} /> <AwakeBadge device={d} />
          </h1>
          <p class="muted">
            {osLabel(d.os, d.os_version)} · <span class="mono">{d.ip}</span> · {room ? room.name : 'Unassigned'}
          </p>
        </div>
        <div class="actions">
          <button class="btn btn-primary" onClick={() => setEditing(true)}>
            {d.approved ? 'Edit' : 'Approve'}
          </button>
          <button class="btn btn-danger-outline" onClick={() => setRemoving(true)}>
            Remove
          </button>
        </div>
      </header>

      <nav class="tabs" role="tablist">
        {TABS.filter((t) => !(t.key === 'screen' && isBrowserAgent(d))).map((t) => (
          <a
            role="tab"
            aria-selected={tab === t.key}
            class={tab === t.key ? 'tab active' : 'tab'}
            href={`#/devices/${d.id}${t.key === 'overview' ? '' : '/' + t.key}`}
          >
            {t.key === 'processes' && isBrowserAgent(d) ? 'Tabs' : t.label}
          </a>
        ))}
      </nav>

      {tab === 'screen' && <ScreenTab device={d} />}
      {tab === 'processes' && <ProcessesTab device={d} />}
      {tab === 'actions' && <ActionsTab device={d} />}
      {tab === 'files' && <TransferList deviceId={d.id} />}

      {tab === 'overview' && (
      <div class="detail-grid">
        <section class="card">
          <h2>Performance</h2>
          {d.online && t ? (
            <>
              <Meter label="CPU" value={t.cpu} />
              <Meter label="Memory" value={t.mem} />
              <Meter label="Disk" value={t.disk} />
              <dl class="kv">
                <dt>Uptime</dt>
                <dd class="mono">{formatUptime(t.uptime)}</dd>
              </dl>
            </>
          ) : (
            <p class="muted">Offline. Last seen {formatAgo(d.last_seen)}.</p>
          )}
        </section>

        <section class="card">
          <h2>Device</h2>
          <dl class="kv">
            <dt>Logged-in user</dt>
            <dd>{d.telemetry?.user || <span class="muted">{d.online ? 'nobody' : '–'}</span>}</dd>
            <dt>Lock</dt>
            <dd>
              {d.telemetry?.locked ? 'Locked' : d.lock_desired ? `Pending — ${d.telemetry?.lock_note || 'applies when online'}` : 'Unlocked'}
              {d.lock_message && <span class="muted"> · “{d.lock_message}”</span>}
            </dd>
            <dt>Hostname</dt>
            <dd>{d.hostname || '–'}</dd>
            <dt>Operating system</dt>
            <dd>{osLabel(d.os, d.os_version)}</dd>
            <dt>Architecture</dt>
            <dd>{d.arch || '–'}</dd>
            <dt>IP address</dt>
            <dd class="mono">{d.ip || '–'}</dd>
            <dt>Agent</dt>
            <dd>
              {d.agent_type} {d.agent_version} <UpdateBadge device={d} />
            </dd>
            {d.agent_type === 'native' && (
              <>
                <dt>Stop code</dt>
                <dd class="mono" title="Type this on the PC when stopping or removing its agent">
                  {d.stop_code.slice(0, 4)}-{d.stop_code.slice(4)}
                </dd>
              </>
            )}
            <dt>Registered</dt>
            <dd>{formatTime(d.created_at)}</dd>
            <dt>Device ID</dt>
            <dd class="mono small">{d.id}</dd>
          </dl>
        </section>

        <section class="card">
          <h2>Capabilities</h2>
          <p class="hint">Reported by the agent. The console only offers supported features.</p>
          <ul class="caps">
            {capabilityLabels.map(([key, label]) => (
              <li class={d.capabilities[key] ? 'cap-yes' : 'cap-no'}>
                <span aria-hidden="true">{d.capabilities[key] ? '✓' : '–'}</span> {label}
              </li>
            ))}
          </ul>
        </section>
      </div>
      )}

      {editing && (
        <Modal title={d.approved ? `Edit ${d.name}` : `Approve ${d.hostname || d.name}`} onClose={() => setEditing(false)}>
          <DeviceForm
            device={d}
            rooms={rooms}
            submitLabel={d.approved ? 'Save' : 'Approve'}
            onCancel={() => setEditing(false)}
            onSubmit={async (name, roomId) => {
              const updated = d.approved ? await api.updateDevice(d.id, name, roomId) : await api.approveDevice(d.id, name, roomId)
              live.upsert(updated)
              setEditing(false)
            }}
          />
        </Modal>
      )}
      {removing && (
        <Confirm
          title={`Remove ${d.name}?`}
          message={
            <>
              The device's credentials are revoked and it disappears from the console. Without blocking, its agent
              registers again as a new device waiting for approval. This does not uninstall the agent: for that, use the
              line in Settings → Stop or remove an agent.
              <label class="radio" style={{ marginTop: ".75rem" }}>
                <input type="checkbox" checked={blockOnRemove} onChange={(e) => setBlockOnRemove(e.currentTarget.checked)} />{' '}
                Also block this machine (unblock later in Settings)
              </label>
            </>
          }
          confirmLabel="Remove device"
          onClose={() => setRemoving(false)}
          onConfirm={async () => {
            await (blockOnRemove ? api.blockDevice(d.id) : api.deleteDevice(d.id))
            live.remove(d.id)
            location.hash = '#/'
          }}
        />
      )}
    </div>
  )
}

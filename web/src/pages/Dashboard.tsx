import { useMemo, useState } from 'preact/hooks'
import { api } from '../api'
import { live, useLive } from '../live'
import { byName, formatAgo, osLabel } from '../format'
import type { Device, Room } from '../types'
import { Confirm, DeviceForm, Empty, LockBadge, AwakeBadge, Meter, Modal, StatusBadge, UpdateBadge, ViolationBadge, useIsAdmin } from '../components/ui'
import { BulkBar } from '../components/BulkBar'
import { RemoveDialog } from '../components/RemoveDialog'
import { ActionDialog, type ActionDef } from '../actions'
import { SendFileDialog } from '../components/files'
import { uploadFile } from '../api'
import type { FileItem } from '../types'

export function Dashboard() {
  const { devices, rooms, loaded } = useLive()
  const admin = useIsAdmin()
  const [query, setQuery] = useState('')
  const [roomFilter, setRoomFilter] = useState<string>('all')
  const [approving, setApproving] = useState<Device | null>(null)
  const [rejecting, setRejecting] = useState<Device | null>(null)
  const [removing, setRemoving] = useState<Device[] | null>(null)
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [running, setRunning] = useState<ActionDef | null>(null)
  const [sendingFile, setSendingFile] = useState<{ file?: FileItem; deviceIds?: string[]; roomId?: number } | null>(null)
  const [dropTarget, setDropTarget] = useState<string | null>(null)
  const [dropStatus, setDropStatus] = useState('')

  // PRD §17: drop a file on a room card → upload, then confirm sending to that room.
  const dropOnGroup = async (e: DragEvent, roomId: number | undefined, ids: string[]) => {
    e.preventDefault()
    setDropTarget(null)
    const file = e.dataTransfer?.files[0]
    if (!file) return
    setDropStatus(`Uploading ${file.name}…`)
    try {
      const f = await uploadFile(file, (frac) => setDropStatus(`Uploading ${file.name}… ${Math.round(frac * 100)}%`))
      setSendingFile(roomId !== undefined ? { file: f, roomId } : { file: f, deviceIds: ids })
      setDropStatus('')
    } catch (err) {
      setDropStatus(`Upload failed: ${(err as Error).message}`)
    }
  }

  const toggle = (ids: string[], on: boolean) => {
    const next = new Set(selected)
    ids.forEach((id) => (on ? next.add(id) : next.delete(id)))
    setSelected(next)
  }

  const all = useMemo(() => [...devices.values()].sort((a, b) => byName(a.name, b.name)), [devices])
  const pending = all.filter((d) => !d.approved)
  const approved = all.filter((d) => d.approved)

  const counts = {
    total: approved.length,
    online: approved.filter((d) => d.status === 'online').length,
    warning: approved.filter((d) => d.status === 'warning').length,
    offline: approved.filter((d) => d.status === 'offline').length,
  }

  const q = query.trim().toLowerCase()
  const visible = approved.filter(
    (d) =>
      (!q || d.name.toLowerCase().includes(q) || d.hostname.toLowerCase().includes(q) || d.ip.includes(q)) &&
      (roomFilter === 'all' || String(d.room_id ?? 'none') === roomFilter),
  )
  const groups = groupByRoom(visible, rooms)
  const outdated = visible.filter((d) => d.update_available)
  // Drop selections of devices that were removed or unapproved meanwhile.
  const selectedDevices = approved.filter((d) => selected.has(d.id))

  return (
    <div class="page">
      <section class="stats">
        <Stat label="Devices" value={counts.total} />
        <Stat label="Online" value={counts.online} tone="ok" />
        <Stat label="Warning" value={counts.warning} tone="warn" />
        <Stat label="Offline" value={counts.offline} tone="bad" />
      </section>

      {pending.length > 0 && (
        <section class="card pending">
          <h2>New devices waiting for approval</h2>
          <table class="table">
            <thead>
              <tr>
                <th>Hostname</th>
                <th>OS</th>
                <th>IP</th>
                <th>Connection</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {pending.map((d) => (
                <tr>
                  <td>
                    <a href={`#/devices/${d.id}`}>{d.hostname || d.name}</a>
                  </td>
                  <td>{osLabel(d.os, d.os_version)}</td>
                  <td class="mono">{d.ip}</td>
                  <td>{d.online ? <span class="badge badge-online">Online</span> : <span class="badge badge-offline">Offline</span>}</td>
                  <td class="right nowrap">
                    {admin ? (
                      <>
                        <button class="btn btn-small btn-danger-outline" onClick={() => setRejecting(d)}>
                          Reject
                        </button>{' '}
                        <button class="btn btn-primary btn-small" onClick={() => setApproving(d)}>
                          Approve
                        </button>
                      </>
                    ) : (
                      <span class="muted">An admin approves it</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}

      <p class="hint">Tip: drop a file onto a room to send it to every device in that room.</p>
      <section class="toolbar">
        <input
          class="search"
          type="search"
          placeholder="Search name, hostname or IP"
          value={query}
          onInput={(e) => setQuery(e.currentTarget.value)}
        />
        <select value={roomFilter} onChange={(e) => setRoomFilter(e.currentTarget.value)}>
          <option value="all">All rooms</option>
          {rooms.map((r) => (
            <option value={String(r.id)}>{r.name}</option>
          ))}
          <option value="none">Unassigned</option>
        </select>
        {outdated.length > 0 && (
          <button
            class="btn"
            title="Select every device whose agent differs from the build on this console"
            onClick={() => setSelected(new Set(outdated.map((d) => d.id)))}
          >
            Select outdated ({outdated.length})
          </button>
        )}
      </section>

      {!loaded ? (
        <Empty>Loading devices…</Empty>
      ) : approved.length === 0 ? (
        <Empty>
          No approved devices yet. Paste the setup line from <a href="#/settings">Settings → Add devices</a> on a
          client, then approve it here.
        </Empty>
      ) : groups.length === 0 ? (
        <Empty>No devices match the filter.</Empty>
      ) : (
        groups.map((g) => {
          const ids = g.devices.map((d) => d.id)
          const key = String(g.roomId ?? 'none')
          const all = ids.every((id) => selected.has(id))
          const some = !all && ids.some((id) => selected.has(id))
          return (
            <section
              class={`card room-group ${dropTarget === key ? 'drop-over' : ''}`}
              onDragOver={(e) => {
                if (e.dataTransfer?.types.includes('Files')) {
                  e.preventDefault()
                  setDropTarget(key)
                }
              }}
              onDragLeave={() => setDropTarget(null)}
              onDrop={(e) => dropOnGroup(e, g.roomId, ids)}
            >
              <header class="room-head">
                <label class="room-select">
                  <input
                    type="checkbox"
                    checked={all}
                    ref={(el) => {
                      if (el) el.indeterminate = some
                    }}
                    onChange={(e) => toggle(ids, e.currentTarget.checked)}
                    aria-label={`Select all devices in ${g.name}`}
                  />
                  <h2>{g.name}</h2>
                </label>
                <span class="muted">
                  {g.devices.filter((d) => d.online).length}/{g.devices.length} online
                </span>
              </header>
              <div class="device-list">
                {g.devices.map((d) => (
                  <DeviceRow device={d} selected={selected.has(d.id)} onSelect={(on) => toggle([d.id], on)} />
                ))}
              </div>
            </section>
          )
        })
      )}

      {selectedDevices.length > 0 && (
        <BulkBar
          selected={selectedDevices}
          onAction={setRunning}
          onSendFile={() => setSendingFile({ deviceIds: selectedDevices.map((d) => d.id) })}
          onRemove={() => setRemoving(selectedDevices)}
          onClear={() => setSelected(new Set())}
        />
      )}
      {dropStatus && <div class="toast">{dropStatus}</div>}
      {sendingFile && <SendFileDialog {...sendingFile} onClose={() => setSendingFile(null)} />}
      {running && (
        <ActionDialog action={running} devices={selectedDevices} onClose={() => setRunning(null)} />
      )}

      {removing && <RemoveDialog devices={removing} onClose={() => setRemoving(null)} />}
      {rejecting && (
        <Confirm
          title={`Reject ${rejecting.hostname || rejecting.name}?`}
          message="The device is removed and its machine is blocked, so its agent cannot register again. You can unblock it in Settings."
          confirmLabel="Reject and block"
          onClose={() => setRejecting(null)}
          onConfirm={async () => {
            await api.blockDevice(rejecting.id)
            live.remove(rejecting.id)
          }}
        />
      )}
      {approving && (
        <Modal title={`Approve ${approving.hostname || approving.name}`} onClose={() => setApproving(null)}>
          <p class="muted">
            {osLabel(approving.os, approving.os_version)} · {approving.ip}
          </p>
          <DeviceForm
            device={approving}
            rooms={rooms}
            submitLabel="Approve"
            onCancel={() => setApproving(null)}
            onSubmit={async (name, roomId) => {
              live.upsert(await api.approveDevice(approving.id, name, roomId))
              setApproving(null)
            }}
          />
        </Modal>
      )}
    </div>
  )
}

function Stat({ label, value, tone }: { label: string; value: number; tone?: 'ok' | 'warn' | 'bad' }) {
  return (
    <div class={`stat card ${tone ? 'stat-' + tone : ''}`}>
      <span class="stat-value">{value}</span>
      <span class="stat-label">{label}</span>
    </div>
  )
}

function DeviceRow({ device: d, selected, onSelect }: { device: Device; selected: boolean; onSelect: (on: boolean) => void }) {
  const t = d.telemetry
  return (
    <div
      class={`device-row status-${d.status}${selected ? ' selected' : ''}`}
      onClick={() => (location.hash = `#/devices/${d.id}`)}
    >
      <span class="device-name">
        <input
          type="checkbox"
          checked={selected}
          onClick={(e) => e.stopPropagation()}
          onChange={(e) => onSelect(e.currentTarget.checked)}
          aria-label={`Select ${d.name}`}
        />
        <span class={`dot dot-${d.status}`} aria-hidden="true" />
        <a href={`#/devices/${d.id}`} onClick={(e) => e.stopPropagation()}>
          {d.name}
        </a>
      </span>
      <span class="badges">
        <StatusBadge device={d} />
        <LockBadge device={d} /> <AwakeBadge device={d} />
        <ViolationBadge device={d} /> <UpdateBadge device={d} />
      </span>
      {d.online && t ? (
        <span class="device-meters">
          <Meter label="CPU" value={t.cpu} />
          <Meter label="RAM" value={t.mem} />
          <Meter label="Disk" value={t.disk} />
        </span>
      ) : (
        <span class="device-meters muted">Last seen {formatAgo(d.last_seen)}</span>
      )}
      <span class="device-meta muted">
        {osLabel(d.os, d.os_version)} · <span class="mono">{d.ip}</span>
      </span>
    </div>
  )
}

function groupByRoom(devices: Device[], rooms: Room[]) {
  const groups: { name: string; roomId?: number; devices: Device[] }[] = []
  for (const r of [...rooms].sort((a, b) => byName(a.name, b.name))) {
    const ds = devices.filter((d) => d.room_id === r.id)
    if (ds.length) groups.push({ name: r.name, roomId: r.id, devices: ds })
  }
  const known = new Set(rooms.map((r) => r.id))
  const rest = devices.filter((d) => d.room_id === null || !known.has(d.room_id))
  if (rest.length) groups.push({ name: 'Unassigned', devices: rest })
  return groups
}

import { createContext, type ComponentChildren } from 'preact'
import { useContext, useEffect, useRef, useState } from 'preact/hooks'
import type { Device, Room, Status, User } from '../types'

/**
 * Freshness of a screen stream: a pulsing LIVE dot, or "Not updating · 40 s"
 * when no frame arrived for longer than the agents' refresh interval allows.
 */
export function Freshness({ age, stale }: { age?: number; stale: number }) {
  if (age === undefined) return null
  if (age <= stale) return <span class="fresh fresh-live">LIVE</span>
  return <span class="fresh fresh-stale">Not updating · {Math.round(age / 1000)} s</span>
}

/** Window event: the signed-in operator's account changed (renamed). */
export const ME_CHANGED = 'pn:me-changed'

/** The signed-in operator, set by the app shell. */
export const Me = createContext<User | null>(null)
export const useMe = () => useContext(Me)
/**
 * Admins may change accounts, enrolment, rooms and stored files. Proctors don't
 * see those controls; the server still checks every request (403).
 */
export const useIsAdmin = () => useContext(Me)?.role === 'admin'

/** Light/dark switch; same storage key as the landing page's theme-toggle.js. */
export function ThemeToggle({ class: cls = '' }: { class?: string }) {
  const root = document.documentElement
  const [dark, setDark] = useState(root.dataset.theme === 'dark')
  const next = dark ? 'light' : 'dark'
  return (
    <button
      type="button"
      class={`theme-btn ${cls}`}
      title={`Switch to ${next} theme`}
      aria-label={`Switch to ${next} theme`}
      onClick={() => {
        root.dataset.theme = next
        try {
          localStorage.setItem('theme', next)
        } catch {
          // storage blocked: the choice still applies to this page
        }
        setDark(!dark)
      }}
    >
      <svg aria-hidden="true">
        <use href={`/brand/icons.svg#${dark ? 'sun' : 'moon'}`} />
      </svg>
    </button>
  )
}

export function StatusBadge({ device }: { device: Pick<Device, 'status' | 'approved'> }) {
  if (!device.approved) return <span class="badge badge-pending">Pending</span>
  const label: Record<Status, string> = { online: 'Online', warning: 'Warning', offline: 'Offline' }
  return <span class={`badge badge-${device.status}`}>{label[device.status]}</span>
}

/** A newer agent build is on the console (Update agent installs it). */
export function UpdateBadge({ device: d }: { device: Device }) {
  if (!d.update_available) return null
  return (
    <span class="badge badge-pending" title="The console has a different agent build; use Update agent">
      Update available
    </span>
  )
}

/** "Awake" while the keep-awake request is held; "Awake pending" when asked but not yet held. */
export function AwakeBadge({ device: d }: { device: Device }) {
  if (d.telemetry?.awake) return <span class="badge badge-awake" title="Sleep and screen dimming are held off">☀ Awake</span>
  if (d.keep_awake)
    return (
      <span class="badge badge-pending" title={d.online ? 'Applying…' : 'Applies when it reconnects'}>
        ☀ Awake pending
      </span>
    )
  return null
}

/** 🔒 Locked when the overlay is showing; "Lock pending" when requested but not yet applied. */
export function LockBadge({ device: d }: { device: Device }) {
  if (d.telemetry?.locked) return <span class="badge badge-locked">🔒 Locked</span>
  if (d.lock_desired)
    return (
      <span class="badge badge-pending" title={d.telemetry?.lock_note || (d.online ? 'Applying…' : 'Locks when it reconnects')}>
        🔒 Lock pending
      </span>
    )
  return null
}

/** ⚠ with the number of apps currently breaking the exam policy. */
export function ViolationBadge({ device: d }: { device: Device }) {
  const v = d.telemetry?.violations ?? []
  if (v.length === 0) return null
  return (
    <span class="badge badge-offline" title={v.join(', ')}>
      ⚠ {v.length}
    </span>
  )
}

export function Meter({ label, value }: { label: string; value: number | undefined }) {
  const v = value ?? 0
  const level = v >= 90 ? 'bad' : v >= 75 ? 'warn' : 'ok'
  return (
    <div class="meter" title={`${label} ${value === undefined ? '–' : v.toFixed(0) + '%'}`}>
      <span class="meter-label">{label}</span>
      <span class="meter-track">
        <span class={`meter-fill meter-${level}`} style={{ width: `${Math.min(v, 100)}%` }} />
      </span>
      <span class="meter-value">{value === undefined ? '–' : `${v.toFixed(0)}%`}</span>
    </div>
  )
}

/** Modal built on <dialog> (focus trap and Esc handling for free). */
export function Modal(props: { title: string; onClose: () => void; children: ComponentChildren; wide?: boolean }) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    ref.current?.showModal()
  }, [])
  return (
    <dialog
      ref={ref}
      class={props.wide ? 'modal modal-wide' : 'modal'}
      onClose={props.onClose}
      onClick={(e) => e.target === ref.current && ref.current?.close()}
    >
      <div class="modal-body">
        <header class="modal-head">
          <h2>{props.title}</h2>
          <button class="icon-btn" aria-label="Close" onClick={() => ref.current?.close()}>
            ×
          </button>
        </header>
        {props.children}
      </div>
    </dialog>
  )
}

/** In-page confirmation for destructive actions (PRD §18); no window.confirm. */
export function Confirm(props: {
  title: string
  message: ComponentChildren
  confirmLabel: string
  onConfirm: () => Promise<void>
  onClose: () => void
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  return (
    <Modal title={props.title} onClose={props.onClose}>
      <p>{props.message}</p>
      {error && <p class="error">{error}</p>}
      <div class="actions">
        <button class="btn" onClick={props.onClose} disabled={busy}>
          Cancel
        </button>
        <button
          class="btn btn-danger"
          disabled={busy}
          onClick={async () => {
            setBusy(true)
            try {
              await props.onConfirm()
              props.onClose()
            } catch (e) {
              setError((e as Error).message)
              setBusy(false)
            }
          }}
        >
          {props.confirmLabel}
        </button>
      </div>
    </Modal>
  )
}

/** Name + room form used for approving and editing a device. */
export function DeviceForm(props: {
  device: Device
  rooms: Room[]
  submitLabel: string
  onSubmit: (name: string, roomId: number | null) => Promise<void>
  onCancel: () => void
}) {
  const [name, setName] = useState(props.device.name)
  const [roomId, setRoomId] = useState<string>(props.device.room_id?.toString() ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  return (
    <form
      class="form"
      onSubmit={async (e) => {
        e.preventDefault()
        setBusy(true)
        setError('')
        try {
          await props.onSubmit(name, roomId ? Number(roomId) : null)
        } catch (err) {
          setError((err as Error).message)
          setBusy(false)
        }
      }}
    >
      <label>
        Device name
        <input value={name} onInput={(e) => setName(e.currentTarget.value)} required autoFocus />
      </label>
      <label>
        Room
        <select value={roomId} onChange={(e) => setRoomId(e.currentTarget.value)}>
          <option value="">— Unassigned —</option>
          {props.rooms.map((r) => (
            <option value={r.id}>{r.name}</option>
          ))}
        </select>
      </label>
      {props.rooms.length === 0 && <p class="hint">No rooms yet. Create one on the Rooms page.</p>}
      {error && <p class="error">{error}</p>}
      <div class="actions">
        <button type="button" class="btn" onClick={props.onCancel} disabled={busy}>
          Cancel
        </button>
        <button type="submit" class="btn btn-primary" disabled={busy}>
          {props.submitLabel}
        </button>
      </div>
    </form>
  )
}

export function Empty({ children }: { children: ComponentChildren }) {
  return <div class="empty">{children}</div>
}

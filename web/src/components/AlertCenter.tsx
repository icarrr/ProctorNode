import { useEffect, useRef, useState } from 'preact/hooks'
import { api } from '../api'
import { live, useLive } from '../live'
import type { Alert } from '../types'

/**
 * Console-wide warnings: whenever a student in a running exam opens an app or
 * site the rules don't allow, every operator sees it on whatever page they
 * are on, and can decide there (Allow, Acknowledge, View screen, Lock).
 * Alerts for the same exam + kind + name are one group, so a site 25
 * students tried is one card and one decision.
 */

interface Group {
  key: string
  examId: number
  examName: string
  allowable: boolean
  kind: string
  name: string
  alerts: Alert[] // newest first
}

const groupKey = (a: Alert) => `${a.exam_id}|${a.kind}|${a.name}`
const MAX_TOASTS = 3
const UNDO_MS = 60_000 // how long "Allowed X · Undo" stays on screen
const BASE_TITLE = 'ProctorNode'

const KIND_LABEL: Record<string, string> = {
  unlisted_app: 'app not on the allow-list',
  unlisted_url: 'website not on the allow-list',
  blocked_app: 'blocked app',
  blocked_url: 'blocked website',
}

function readPref(key: string) {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}
function writePref(key: string, value: string) {
  try {
    localStorage.setItem(key, value)
  } catch {}
}

/** Two short tones; WebAudio, so no sound file is needed. */
function beep() {
  try {
    const ctx = new AudioContext()
    ;[0, 0.18].forEach((at, i) => {
      const osc = ctx.createOscillator()
      const gain = ctx.createGain()
      osc.frequency.value = i ? 660 : 880
      gain.gain.setValueAtTime(0.0001, ctx.currentTime + at)
      gain.gain.exponentialRampToValueAtTime(0.15, ctx.currentTime + at + 0.02)
      gain.gain.exponentialRampToValueAtTime(0.0001, ctx.currentTime + at + 0.15)
      osc.connect(gain).connect(ctx.destination)
      osc.start(ctx.currentTime + at)
      osc.stop(ctx.currentTime + at + 0.16)
    })
    setTimeout(() => ctx.close(), 600)
  } catch {
    // no audio (autoplay policy before the first click, or unsupported): the toast still shows
  }
}

function groupsOf(alerts: Map<number, Alert>): Group[] {
  const by = new Map<string, Group>()
  for (const a of [...alerts.values()].sort((x, y) => y.id - x.id)) {
    const key = groupKey(a)
    let g = by.get(key)
    if (!g) {
      g = {
        key,
        examId: a.exam_id,
        examName: a.exam_name || `Exam ${a.exam_id}`,
        allowable: a.exam_mode === 'allowlist' && (a.kind === 'unlisted_app' || a.kind === 'unlisted_url'),
        kind: a.kind,
        name: a.name,
        alerts: [],
      }
      by.set(key, g)
    }
    g.alerts.push(a)
  }
  return [...by.values()]
}

export function AlertCenter() {
  const { connected } = useLive()
  const [alerts, setAlerts] = useState(new Map<number, Alert>())
  const [toasts, setToasts] = useState<string[]>([]) // group keys, newest first
  const [open, setOpen] = useState(false)
  const [muted, setMuted] = useState(() => readPref('alerts.muted') === '1')
  const [notify, setNotify] = useState(() => typeof Notification !== 'undefined' && Notification.permission === 'granted')
  const mutedRef = useRef(muted)
  mutedRef.current = muted
  const panel = useRef<HTMLDivElement>(null)
  // Recent Allows: their warning cards vanish (the alerts get acknowledged),
  // so the Undo lives in its own short-lived toast.
  const [allowed, setAllowed] = useState<{ alert: Alert; examName: string }[]>([])
  const dropAllowed = (id: number) => setAllowed((l) => l.filter((x) => x.alert.id !== id))
  const onAllowed = (g: Group, a: Alert) => {
    setAllowed((l) => [{ alert: a, examName: g.examName }, ...l.filter((x) => x.alert.id !== a.id)])
    setTimeout(() => dropAllowed(a.id), UNDO_MS)
  }

  // Seed on sign-in and after every reconnect: alerts raised while this page
  // was closed or offline must still show.
  useEffect(() => {
    if (!connected) return
    api.openAlerts().then(
      (list) => setAlerts(new Map(list.map((a) => [a.id, a]))),
      () => {},
    )
  }, [connected])

  useEffect(() => {
    const offNew = live.on('alert.new', (a: Alert) => {
      if (a.acknowledged_by) return
      setAlerts((m) => new Map(m).set(a.id, a))
      const key = groupKey(a)
      setToasts((t) => [key, ...t.filter((k) => k !== key)])
      if (!mutedRef.current) beep()
      if (typeof Notification !== 'undefined' && Notification.permission === 'granted' && document.hidden) {
        try {
          new Notification(`${a.device_name}: ${a.name}`, {
            body: `${KIND_LABEL[a.kind] ?? a.kind} · ${a.exam_name ?? 'exam'}`,
            tag: key, // one notification per group, replaced on repeat
            icon: '/brand/logo.svg',
          })
        } catch {}
      }
    })
    const offUpd = live.on('alert.updated', (a: Alert) => {
      if (!a.acknowledged_by) return
      setAlerts((m) => {
        if (!m.has(a.id)) return m
        const n = new Map(m)
        n.delete(a.id)
        return n
      })
    })
    return () => {
      offNew()
      offUpd()
    }
  }, [])

  const groups = groupsOf(alerts)
  const live_ = new Set(groups.map((g) => g.key))
  const shownToasts = toasts.filter((k) => live_.has(k))
  const byKey = new Map(groups.map((g) => [g.key, g]))

  // Tab title shows how many decisions are waiting.
  useEffect(() => {
    document.title = groups.length ? `(${groups.length}) ${BASE_TITLE}` : BASE_TITLE
  }, [groups.length])
  useEffect(() => () => void (document.title = BASE_TITLE), [])

  // Close the panel on an outside click.
  useEffect(() => {
    if (!open) return
    const close = (e: MouseEvent) => !panel.current?.contains(e.target as Node) && setOpen(false)
    document.addEventListener('mousedown', close)
    return () => document.removeEventListener('mousedown', close)
  }, [open])

  const dismiss = (key: string) => setToasts((t) => t.filter((k) => k !== key))

  return (
    <>
      <div class="alert-bell-wrap" ref={panel}>
        <button
          type="button"
          class={`theme-btn alert-bell ${groups.length ? 'has-alerts' : ''}`}
          title={groups.length ? `${groups.length} rule warning(s) waiting` : 'No rule warnings'}
          aria-label="Rule warnings"
          onClick={() => setOpen(!open)}
        >
          <svg aria-hidden="true">
            <use href="/brand/icons.svg#alert" />
          </svg>
          {groups.length > 0 && <span class="alert-count">{groups.length}</span>}
        </button>
        {open && (
          <div class="alert-panel">
            <header class="alert-panel-head">
              <strong>Rule warnings</strong>
              <span class="alert-panel-tools">
                <label class="radio small">
                  <input
                    type="checkbox"
                    checked={!muted}
                    onChange={(e) => {
                      setMuted(!e.currentTarget.checked)
                      writePref('alerts.muted', e.currentTarget.checked ? '0' : '1')
                    }}
                  />{' '}
                  Sound
                </label>
                {typeof Notification !== 'undefined' && !notify && Notification.permission !== 'denied' && (
                  <button class="btn btn-small" onClick={() => Notification.requestPermission().then((p) => setNotify(p === 'granted'))}>
                    Desktop notifications
                  </button>
                )}
              </span>
            </header>
            {groups.length === 0 ? (
              <p class="muted">No open warnings. They appear here while an exam is running.</p>
            ) : (
              groups.map((g) => <GroupCard group={g} onAllowed={onAllowed} />)
            )}
          </div>
        )}
      </div>
      {(shownToasts.length > 0 || allowed.length > 0) && (
        <div class="alert-toasts" role="status" aria-live="polite">
          {allowed.map((x) => (
            <UndoCard key={x.alert.id} alert={x.alert} examName={x.examName} onDone={() => dropAllowed(x.alert.id)} />
          ))}
          {shownToasts.slice(0, MAX_TOASTS).map((k) => (
            <GroupCard group={byKey.get(k)!} toast onDismiss={() => dismiss(k)} onAllowed={onAllowed} />
          ))}
          {shownToasts.length > MAX_TOASTS && (
            <button class="btn btn-small alert-more" onClick={() => setOpen(true)}>
              +{shownToasts.length - MAX_TOASTS} more warnings
            </button>
          )}
        </div>
      )}
    </>
  )
}

/** One decision card: what was tried, by whom, and the actions. */
function GroupCard({
  group: g,
  toast,
  onDismiss,
  onAllowed,
}: {
  group: Group
  toast?: boolean
  onDismiss?: () => void
  onAllowed: (g: Group, a: Alert) => void
}) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [done, setDone] = useState('')
  const devices = [...new Map(g.alerts.map((a) => [a.device_id, a.device_name])).entries()]
  const first = g.alerts[0]
  const what = g.kind.endsWith('_app') ? 'app' : 'website'

  const act = async (fn: () => Promise<unknown>, msg: string) => {
    setBusy(true)
    setError('')
    try {
      await fn()
      setDone(msg)
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <article class={`alert-card ${toast ? 'alert-toast' : ''}`}>
      <header class="alert-card-head">
        <span class="alert-dot" aria-hidden="true" />
        <div class="alert-card-title">
          <strong class="break">{g.name}</strong>
          <span class="muted small">
            {KIND_LABEL[g.kind] ?? g.kind} · <a href={`#/exams/${g.examId}`}>{g.examName}</a>
          </span>
        </div>
        {onDismiss && (
          <button class="icon-btn" aria-label="Hide (stays in the bell)" title="Hide (stays in the bell)" onClick={onDismiss}>
            ×
          </button>
        )}
      </header>
      <p class="small alert-devices">
        {devices.length === 1
          ? devices[0][1]
          : `${devices.length} devices: ${devices
              .map((d) => d[1])
              .slice(0, 4)
              .join(', ')}${devices.length > 4 ? '…' : ''}`}
        {first.detail && devices.length === 1 && <span class="muted"> · {first.detail}</span>}
      </p>
      {done && <p class="check-ok small">{done}</p>}
      {
        <div class="alert-actions">
          {g.allowable && (
            <button
              class="btn btn-small btn-primary"
              disabled={busy}
              title={`Add ${g.name} to the allowed ${what}s of ${g.examName} for the whole room`}
              onClick={() =>
                act(async () => {
                  await api.allowFromAlert(g.examId, first.id)
                  onAllowed(g, first)
                }, `Allowed ${g.name}.`)
              }
            >
              Allow
            </button>
          )}
          <button
            class="btn btn-small"
            disabled={busy}
            title={g.allowable ? `Keep ${g.name} blocked and clear this warning` : 'Seen; clear this warning'}
            onClick={() => act(() => api.ackAlert(first.id, true), 'Acknowledged.')}
          >
            {g.allowable ? 'Keep blocked' : 'Acknowledge'}
          </button>
          {devices.length === 1 ? (
            <a class="btn btn-small" href={`#/devices/${devices[0][0]}/screen`}>
              View screen
            </a>
          ) : (
            <a class="btn btn-small" href={`#/exams/${g.examId}`}>
              Open exam
            </a>
          )}
          <button
            class="btn btn-small btn-danger-outline"
            disabled={busy}
            title="Cover the screen and block the keyboard until you unlock"
            onClick={() =>
              act(
                () =>
                  api.runAction(
                    'lock',
                    devices.map((d) => d[0]),
                    'Please wait for the proctor.',
                  ),
                `Locked ${devices.length === 1 ? devices[0][1] : `${devices.length} devices`}.`,
              )
            }
          >
            {devices.length === 1 ? 'Lock PC' : `Lock ${devices.length} PCs`}
          </button>
        </div>
      }
      {error && <p class="error small">{error}</p>}
    </article>
  )
}

/** "Allowed X · Undo": takes a mistaken Allow back without stopping the exam. */
function UndoCard({ alert: a, examName, onDone }: { alert: Alert; examName: string; onDone: () => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const what = a.kind.endsWith('_app') ? 'app' : 'website'
  return (
    <article class="alert-card alert-toast">
      <header class="alert-card-head">
        <div class="alert-card-title">
          <strong class="break">Allowed {a.name}</strong>
          <span class="muted small">
            {what} · <a href={`#/exams/${a.exam_id}`}>{examName}</a>
          </span>
        </div>
        <button class="icon-btn" aria-label="Close" title="Close" onClick={onDone}>
          ×
        </button>
      </header>
      <div class="alert-actions">
        <button
          class="btn btn-small"
          disabled={busy}
          title={`Block ${a.name} again for the whole room, without stopping the exam`}
          onClick={async () => {
            setBusy(true)
            setError('')
            try {
              await api.revokeFromAlert(a.exam_id, a.id)
              onDone()
            } catch (e) {
              setError((e as Error).message)
              setBusy(false)
            }
          }}
        >
          Undo
        </button>
      </div>
      {error && <p class="error small">{error}</p>}
    </article>
  )
}

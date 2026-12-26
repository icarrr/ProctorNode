import { useEffect, useState } from 'preact/hooks'
import { api } from '../api'
import { live, useLive } from '../live'
import { formatTime } from '../format'
import type { Alert, Exam, ExamStatus, Readiness } from '../types'
import { Confirm, Empty, Modal, useIsAdmin } from '../components/ui'
import { ExamForm, ExamStatusBadge, STATUS_LABEL } from './Exams'

const STEPS: ExamStatus[] = ['preparing', 'ready', 'running', 'finishing', 'completed']

interface Step {
  to: ExamStatus
  label: string
  danger?: boolean
  describe: (e: Exam, room: string) => string
}

/** Next steps from each state; the first is the primary action. */
const NEXT: Partial<Record<ExamStatus, Step[]>> = {
  preparing: [
    {
      to: 'ready',
      label: 'Get ready',
      describe: (e, room) =>
        [
          `Push the application policy to ${room}`,
          e.settings.file_ids.length ? `send ${e.settings.file_ids.length} file(s)` : '',
          e.settings.lock_until_running ? 'lock every computer' : '',
        ]
          .filter(Boolean)
          .join(', ') + '. Monitoring stays off until you start.',
    },
  ],
  ready: [
    {
      to: 'running',
      label: 'Start exam',
      describe: (e) => (e.settings.lock_until_running ? 'Unlock the computers and start' : 'Start') + ' application monitoring.',
    },
    { to: 'preparing', label: 'Back to preparation', describe: () => 'Remove the policy and unlock, so the settings can be changed.' },
  ],
  running: [
    {
      to: 'finishing',
      label: 'Finish exam',
      danger: true,
      describe: (e) => 'Stop application monitoring' + (e.settings.lock_on_finish ? ' and lock every computer.' : '.'),
    },
  ],
  finishing: [{ to: 'completed', label: 'Complete', describe: () => 'Remove the policy and unlock every computer.' }],
  completed: [
    {
      to: 'running',
      label: 'Resume exam',
      describe: (_e, room) =>
        `Push the application policy back to every computer in ${room} and restart monitoring. ` +
        'The original start time is kept. Resume is refused if another exam is active in this room.',
    },
  ],
}

export function ExamDetail({ id }: { id: number }) {
  const { rooms } = useLive()
  const admin = useIsAdmin()
  const [exam, setExam] = useState<Exam | null>(null)
  const [error, setError] = useState('')
  const [confirming, setConfirming] = useState<Step | null>(null)
  const [notes, setNotes] = useState<string[]>([])
  const [editing, setEditing] = useState(false)
  const [deleting, setDeleting] = useState(false)

  useEffect(() => {
    const load = () => api.exam(id).then(setExam, (e) => setError(e.message))
    load()
    return live.on('exams.changed', load)
  }, [id])

  if (error) return <Empty>{error}</Empty>
  if (!exam) return <Empty>Loading…</Empty>
  const room = rooms.find((r) => r.id === exam.room_id)
  const roomName = room?.name ?? 'the room'
  const steps = NEXT[exam.status] ?? []
  const current = STEPS.indexOf(exam.status)

  return (
    <div class="page">
      <a class="back" href="#/exams">
        ← Exams
      </a>
      <header class="detail-head">
        <div>
          <h1>
            {exam.name} <ExamStatusBadge status={exam.status} />
          </h1>
          <p class="muted">
            {room ? room.name : 'No room chosen'} · {exam.settings.mode === 'allowlist' ? 'allow-list' : 'block-list'} of{' '}
            {exam.settings.apps.length} app(s)
            {exam.started_at && ` · started ${formatTime(exam.started_at)}`}
            {exam.ended_at && ` · ended ${formatTime(exam.ended_at)}`}
          </p>
        </div>
        <div class="actions">
          {room && (
            <button
              class="btn"
              onClick={() => {
                try {
                  localStorage.setItem('wall.room', String(room.id))
                } catch {}
                location.hash = '#/wall'
              }}
            >
              Screen Wall
            </button>
          )}
          <a class="btn" href={`/api/exams/${exam.id}/report.csv`} download title="Alerts and audit entries as a CSV file">
            Download report
          </a>
          {exam.status !== 'completed' && (
            <button class="btn" onClick={() => setEditing(true)} title={exam.status === 'preparing' ? '' : 'Change the name, apps and websites; applies to the room at once'}>
              {exam.status === 'preparing' ? 'Edit' : 'Edit rules'}
            </button>
          )}
          {admin && (exam.status === 'preparing' || exam.status === 'completed') && (
            <button class="btn btn-danger-outline" onClick={() => setDeleting(true)}>
              Delete
            </button>
          )}
          {steps.map((s, i) => (
            <button
              class={i === 0 ? (s.danger ? 'btn btn-danger' : 'btn btn-primary') : 'btn'}
              disabled={s.to === 'ready' && !exam.room_id}
              title={s.to === 'ready' && !exam.room_id ? 'Choose a room first (Edit)' : ''}
              onClick={() => setConfirming(s)}
            >
              {s.label}
            </button>
          ))}
        </div>
      </header>

      <ol class="stepper">
        {STEPS.map((s, i) => (
          <li class={i < current ? 'done' : i === current ? 'current' : ''}>{STATUS_LABEL[s]}</li>
        ))}
      </ol>
      {notes.length > 0 && <p class="hint">Done: {notes.join(' · ')}</p>}

      {exam.status !== 'preparing' && exam.status !== 'completed' && <ReadinessTable exam={exam} />}
      {exam.status !== 'preparing' && <AlertFeed exam={exam} onExamChange={setExam} />}

      {confirming && (
        <Confirm
          title={`${confirming.label}?`}
          message={confirming.describe(exam, roomName)}
          confirmLabel={confirming.label}
          onClose={() => setConfirming(null)}
          onConfirm={async () => {
            const res = await api.transitionExam(exam.id, confirming.to)
            setExam(res.exam)
            setNotes(res.notes)
          }}
        />
      )}
      {editing && (
        <Modal title={exam.status === 'preparing' ? `Edit ${exam.name}` : `Edit rules — ${exam.name}`} onClose={() => setEditing(false)} wide>
          <ExamForm
            exam={exam}
            locked={exam.status !== 'preparing'}
            onCancel={() => setEditing(false)}
            onSave={async (body) => {
              setExam(await api.updateExam(exam.id, body))
              setEditing(false)
            }}
          />
        </Modal>
      )}
      {deleting && (
        <Confirm
          title={`Delete ${exam.name}?`}
          message="The exam and its alerts are removed. The audit log keeps its history."
          confirmLabel="Delete exam"
          onClose={() => setDeleting(false)}
          onConfirm={async () => {
            await api.deleteExam(exam.id)
            location.hash = '#/exams'
          }}
        />
      )}
    </div>
  )
}

function Check({ ok, label }: { ok: boolean; label?: string }) {
  return <span class={ok ? 'check-ok' : 'check-bad'}>{ok ? '✓' : '✕'}{label ? ` ${label}` : ''}</span>
}

/** Per-device checklist: online, helper, clock, policy, files (PRD §34 health check). */
function ReadinessTable({ exam }: { exam: Exam }) {
  const [rows, setRows] = useState<Readiness[] | null>(null)
  useEffect(() => {
    let alive = true
    let timer: number | undefined
    const load = async () => {
      try {
        const r = await api.readiness(exam.id)
        if (alive) setRows(r)
      } catch {}
      if (alive) timer = window.setTimeout(load, 5000)
    }
    load()
    return () => {
      alive = false
      clearTimeout(timer)
    }
  }, [exam.id, exam.status])

  if (!rows) return null
  const ready = rows.filter((r) => r.ready).length
  return (
    <section class="card">
      <header class="room-head">
        <h2>Readiness</h2>
        <span class={ready === rows.length ? 'check-ok' : 'muted'}>
          {ready}/{rows.length} ready
        </span>
      </header>
      {rows.length === 0 ? (
        <p class="muted">No approved devices in this room.</p>
      ) : (
        <table class="table">
          <thead>
            <tr>
              <th>Device</th>
              <th>Online</th>
              <th>Student</th>
              <th>Desktop helper</th>
              <th>Clock</th>
              <th>Policy</th>
              <th>Files</th>
              <th>Lock</th>
              <th>Alerts now</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr class={r.ready ? '' : 'row-warn'}>
                <td>
                  <a href={`#/devices/${r.device_id}`}>{r.name}</a>
                </td>
                <td>
                  <Check ok={r.online} />
                </td>
                <td>{r.user || <span class="muted">nobody</span>}</td>
                <td>
                  <Check ok={r.helper} />
                </td>
                <td title={r.clock_skew_ms === null ? 'unknown' : `${r.clock_skew_ms} ms`}>
                  <Check ok={r.clock_ok} label={r.clock_skew_ms === null ? '' : `${(r.clock_skew_ms / 1000).toFixed(1)}s`} />
                </td>
                <td>
                  <Check ok={r.policy_ok} />
                </td>
                <td>
                  {r.files_total === 0 ? <span class="muted">—</span> : <Check ok={r.files_done === r.files_total} label={`${r.files_done}/${r.files_total}`} />}
                </td>
                <td>{r.locked ? '🔒' : <span class="muted">—</span>}</td>
                <td>{r.violations > 0 ? <span class="error-inline">⚠ {r.violations}</span> : <span class="muted">0</span>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  )
}

/** Live alerts for this exam (PRD §15). */
function AlertFeed({ exam, onExamChange }: { exam: Exam; onExamChange: (e: Exam) => void }) {
  const [alerts, setAlerts] = useState<Alert[] | null>(null)
  const [note, setNote] = useState('')
  // The last Allow, so a mistaken click can be undone (blocked again) at once.
  const [undo, setUndo] = useState<Alert | null>(null)
  // An unlisted app or site in a running allow-list exam can be allowed in one click.
  const canAllow = (a: Alert) =>
    !a.acknowledged_by && exam.status !== 'completed' && exam.settings.mode === 'allowlist' && (a.kind === 'unlisted_app' || a.kind === 'unlisted_url')
  useEffect(() => {
    api.alerts(exam.id).then(setAlerts)
    const offNew = live.on('alert.new', (a: Alert) => a.exam_id === exam.id && setAlerts((l) => [a, ...(l ?? [])]))
    const offUpd = live.on('alert.updated', (a: Alert) => setAlerts((l) => l?.map((x) => (x.id === a.id ? a : x)) ?? null))
    return () => {
      offNew()
      offUpd()
    }
  }, [exam.id])

  if (!alerts) return null
  const open = alerts.filter((a) => !a.acknowledged_by).length
  return (
    <section class="card">
      <header class="room-head">
        <h2>Alerts</h2>
        <span class={open ? 'error-inline' : 'muted'}>{open} open</span>
      </header>
      {note && (
        <p class="hint">
          {note}{' '}
          {undo && exam.status !== 'completed' && (
            <button
              class="btn btn-small"
              title={`Remove ${undo.name} from the allowed list again, without stopping the exam`}
              onClick={async () => {
                const a = undo
                try {
                  onExamChange(await api.revokeFromAlert(exam.id, a.id))
                  setUndo(null)
                  setNote(`${a.name} is blocked again.`)
                } catch (err) {
                  setNote((err as Error).message)
                }
              }}
            >
              Undo
            </button>
          )}
        </p>
      )}
      {alerts.length === 0 ? (
        <p class="muted">{exam.status === 'running' ? 'No policy violations so far.' : 'Alerts appear while the exam is running.'}</p>
      ) : (
        <table class="table">
          <thead>
            <tr>
              <th>Time</th>
              <th>Device</th>
              <th>What</th>
              <th>Detail</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {alerts.map((a) => (
              <tr class={a.acknowledged_by ? 'muted' : 'row-alert'}>
                <td class="nowrap">{formatTime(a.created_at)}</td>
                <td>
                  <a href={`#/devices/${a.device_id}/screen`}>{a.device_name}</a>
                </td>
                <td>
                  <strong>{a.name}</strong> <span class="muted">{a.kind.replace('_', ' ')}</span>
                </td>
                <td class="muted small">{a.detail}</td>
                <td class="right nowrap">
                  {a.acknowledged_by ? (
                    <span class="small">✓ {a.acknowledged_by}</span>
                  ) : (
                    <div class="actions">
                      {canAllow(a) && (
                        <button
                          class="btn btn-small btn-primary"
                          title={`Add ${a.name} to the allowed ${a.kind === 'unlisted_app' ? 'apps' : 'websites'} for the whole room`}
                          onClick={async () => {
                            try {
                              onExamChange(await api.allowFromAlert(exam.id, a.id))
                              setUndo(a)
                              setNote(`Added ${a.name} to the allowed ${a.kind === 'unlisted_app' ? 'apps' : 'websites'}.`)
                            } catch (err) {
                              setUndo(null)
                              setNote((err as Error).message)
                            }
                          }}
                        >
                          Allow
                        </button>
                      )}
                      <button class="btn btn-small" onClick={() => api.ackAlert(a.id)}>
                        Acknowledge
                      </button>
                    </div>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  )
}

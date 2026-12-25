import { useEffect, useState } from 'preact/hooks'
import { api } from '../api'
import { live, useLive } from '../live'
import { byName, formatTime } from '../format'
import type { Exam, ExamSettings, ExamStatus, FileItem } from '../types'
import { Empty, Modal } from '../components/ui'
import { formatBytes } from '../components/files'

export const STATUS_LABEL: Record<ExamStatus, string> = {
  preparing: 'Preparing',
  ready: 'Ready',
  running: 'Running',
  finishing: 'Finishing',
  completed: 'Completed',
}

export function ExamStatusBadge({ status }: { status: ExamStatus }) {
  return <span class={`badge exam-${status}`}>{STATUS_LABEL[status]}</span>
}

/** Exam sessions (PRD §14). */
export function Exams() {
  const { rooms } = useLive()
  const [exams, setExams] = useState<Exam[] | null>(null)
  const [creating, setCreating] = useState(false)

  useEffect(() => {
    const load = () => api.exams().then(setExams).catch(() => {})
    load()
    return live.on('exams.changed', load)
  }, [])

  const roomName = (id: number | null) => rooms.find((r) => r.id === id)?.name ?? '—'

  return (
    <div class="page">
      <header class="wall-head">
        <h1>Exams</h1>
        <button class="btn btn-primary" onClick={() => setCreating(true)}>
          New exam
        </button>
      </header>
      {!exams ? (
        <Empty>Loading…</Empty>
      ) : exams.length === 0 ? (
        <Empty>
          An exam bundles a room, an application policy, files to hand out and lock rules, and walks them through Preparing → Ready →
          Running → Finishing → Completed.
        </Empty>
      ) : (
        <section class="card">
          <table class="table">
            <thead>
              <tr>
                <th>Exam</th>
                <th>Room</th>
                <th>Status</th>
                <th>Policy</th>
                <th>Created</th>
              </tr>
            </thead>
            <tbody>
              {exams.map((e) => (
                <tr class="clickable" onClick={() => (location.hash = `#/exams/${e.id}`)}>
                  <td>
                    <a href={`#/exams/${e.id}`}>{e.name}</a>
                  </td>
                  <td>{roomName(e.room_id)}</td>
                  <td>
                    <ExamStatusBadge status={e.status} />
                  </td>
                  <td class="muted">
                    {e.settings.mode === 'allowlist' ? 'Allow only' : 'Block'} {e.settings.apps.length} app(s)
                  </td>
                  <td class="nowrap muted">
                    {e.created_by}, {formatTime(e.created_at)}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}
      {creating && (
        <Modal title="New exam" onClose={() => setCreating(false)} wide>
          <ExamForm
            onCancel={() => setCreating(false)}
            onSave={async (body) => {
              const e = await api.createExam(body)
              location.hash = `#/exams/${e.id}`
            }}
          />
        </Modal>
      )}
    </div>
  )
}

/**
 * Create or edit an exam. Once the exam is Ready (`locked`), only the name and
 * rules can change; room, files and lock options are fixed.
 */
export function ExamForm(props: {
  exam?: Exam
  locked?: boolean
  onSave: (body: { name: string; room_id: number | null; settings: ExamSettings }) => Promise<void>
  onCancel: () => void
}) {
  const { rooms } = useLive()
  const e = props.exam
  const [name, setName] = useState(e?.name ?? '')
  const [roomId, setRoomId] = useState(e?.room_id?.toString() ?? '')
  const [mode, setMode] = useState<ExamSettings['mode']>(e?.settings.mode ?? 'blocklist')
  const [apps, setApps] = useState((e?.settings.apps ?? []).join('\n'))
  const [urls, setUrls] = useState((e?.settings.urls ?? []).join('\n'))
  const [lockUntilRunning, setLockUntilRunning] = useState(e?.settings.lock_until_running ?? true)
  const [lockOnFinish, setLockOnFinish] = useState(e?.settings.lock_on_finish ?? true)
  const [fileIds, setFileIds] = useState<number[]>(e?.settings.file_ids ?? [])
  const [files, setFiles] = useState<FileItem[]>([])
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    api.files().then(setFiles)
    if (!e) api.examDefaults().then((d) => setApps(d.blocklist.join('\n')))
  }, [])

  const lines = (s: string) =>
    s
      .split('\n')
      .map((x) => x.trim())
      .filter(Boolean)

  return (
    <form
      class="form"
      onSubmit={async (ev) => {
        ev.preventDefault()
        setBusy(true)
        setError('')
        try {
          await props.onSave({
            name,
            room_id: roomId ? Number(roomId) : null,
            settings: { mode, apps: lines(apps), urls: lines(urls), lock_until_running: lockUntilRunning, lock_on_finish: lockOnFinish, file_ids: fileIds },
          })
        } catch (err) {
          setError((err as Error).message)
          setBusy(false)
        }
      }}
    >
      {props.locked && (
        <p class="hint">
          This exam is under way. Changes to the name, apps and websites apply to the room immediately. Room, files and lock
          options are fixed once the exam is Ready.
        </p>
      )}
      <div class="form-row">
        <label>
          Name
          <input value={name} onInput={(x) => setName(x.currentTarget.value)} placeholder="e.g. Math final, class 12A" required autoFocus />
        </label>
        <label>
          Room
          <select value={roomId} onChange={(x) => setRoomId(x.currentTarget.value)} disabled={props.locked}>
            <option value="">— Choose later —</option>
            {[...rooms]
              .sort((a, b) => byName(a.name, b.name))
              .map((r) => (
                <option value={r.id}>
                  {r.name} ({r.device_count} devices)
                </option>
              ))}
          </select>
        </label>
      </div>

      <fieldset class="fieldset">
        <legend>Application monitoring</legend>
        <label class="radio">
          <input type="radio" checked={mode === 'blocklist'} onChange={() => setMode('blocklist')} /> Alert when a listed app runs
        </label>
        <label class="radio">
          <input type="radio" checked={mode === 'allowlist'} onChange={() => setMode('allowlist')} /> Alert when the student runs anything
          not listed
        </label>
        <div class="form-row">
          <label>
            Apps <span class="muted">(one per line; “chrome” matches chrome.exe; * wildcards)</span>
            <textarea rows={7} value={apps} onInput={(x) => setApps(x.currentTarget.value)} />
          </label>
          <label>
            Websites, Chrome and Edge only <span class="muted">(host names, e.g. *.openai.com)</span>
            <textarea rows={7} value={urls} onInput={(x) => setUrls(x.currentTarget.value)} />
          </label>
        </div>
        <p class="hint">
          Apps: alerts only, applications are never closed automatically. Websites: while the exam is running,
          Chromebooks, browsers with the ProctorNode extension, and Chrome/Edge on Windows PCs block them (allow-list
          blocks every unlisted site) and attempts raise alerts. On Windows PCs, tabs that are already open are blocked,
          and alerted on, only at their next page load. Chrome older than 142 (Windows 7) must be reopened after the exam starts. Other
          browsers such as Firefox are not blocked.
        </p>
      </fieldset>

      <fieldset class="fieldset">
        <legend>Room control</legend>
        <label class="radio">
          <input type="checkbox" checked={lockUntilRunning} disabled={props.locked} onChange={(x) => setLockUntilRunning(x.currentTarget.checked)} /> Lock computers
          from Ready until the exam starts
        </label>
        <label class="radio">
          <input type="checkbox" checked={lockOnFinish} disabled={props.locked} onChange={(x) => setLockOnFinish(x.currentTarget.checked)} /> Lock computers when the
          exam finishes
        </label>
      </fieldset>

      <fieldset class="fieldset">
        <legend>Files to hand out at Ready</legend>
        {files.length === 0 ? (
          <p class="hint">
            No files in the library. Upload on the <a href="#/files">Files</a> page.
          </p>
        ) : (
          <div class="checklist">
            {files.map((f) => (
              <label class="radio">
                <input
                  type="checkbox"
                  disabled={props.locked}
                  checked={fileIds.includes(f.id)}
                  onChange={(x) => setFileIds(x.currentTarget.checked ? [...fileIds, f.id] : fileIds.filter((id) => id !== f.id))}
                />{' '}
                {f.name} <span class="muted">({formatBytes(f.size)})</span>
              </label>
            ))}
          </div>
        )}
      </fieldset>

      {error && <p class="error">{error}</p>}
      <div class="actions">
        <button type="button" class="btn" onClick={props.onCancel} disabled={busy}>
          Cancel
        </button>
        <button class="btn btn-primary" disabled={busy}>
          {e ? 'Save' : 'Create exam'}
        </button>
      </div>
    </form>
  )
}

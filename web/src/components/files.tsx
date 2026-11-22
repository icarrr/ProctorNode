import { useEffect, useState } from 'preact/hooks'
import { api, uploadFile } from '../api'
import { live, useLive } from '../live'
import { byName, formatTime } from '../format'
import type { ActionResult, Device, FileItem, Transfer, TransferStatus } from '../types'
import { Modal } from './ui'

export function formatBytes(n: number): string {
  if (n >= 1 << 30) return `${(n / (1 << 30)).toFixed(1)} GB`
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`
  if (n >= 1024) return `${(n / 1024).toFixed(0)} KB`
  return `${n} B`
}

/** A device can be sent a file if approved, and (when online) supports it. Offline devices are queued. */
export function canReceive(d: Device) {
  return d.approved && (!d.online || d.capabilities.file_transfer)
}

/** Drag-and-drop or pick a file; uploads with a progress bar. */
export function UploadZone({ onUploaded }: { onUploaded: (f: FileItem) => void }) {
  const [over, setOver] = useState(false)
  const [progress, setProgress] = useState<{ name: string; frac: number } | null>(null)
  const [error, setError] = useState('')

  const start = async (file: File | undefined) => {
    if (!file) return
    setError('')
    setProgress({ name: file.name, frac: 0 })
    try {
      const f = await uploadFile(file, (frac) => setProgress({ name: file.name, frac }))
      onUploaded(f)
    } catch (e) {
      setError((e as Error).message)
    }
    setProgress(null)
  }

  return (
    <label
      class={`dropzone ${over ? 'over' : ''}`}
      onDragOver={(e) => {
        e.preventDefault()
        setOver(true)
      }}
      onDragLeave={() => setOver(false)}
      onDrop={(e) => {
        e.preventDefault()
        setOver(false)
        start(e.dataTransfer?.files[0])
      }}
    >
      <input type="file" hidden onChange={(e) => start(e.currentTarget.files?.[0])} disabled={!!progress} />
      {progress ? (
        <div class="upload-progress">
          Uploading {progress.name}… {Math.round(progress.frac * 100)}%
          <span class="meter-track">
            <span class="meter-fill meter-ok" style={{ width: `${progress.frac * 100}%` }} />
          </span>
        </div>
      ) : (
        <span>
          <strong>Drop a file here</strong> or click to choose (max 4 GB)
        </span>
      )}
      {error && <span class="error">{error}</span>}
    </label>
  )
}

/**
 * Send a library file to devices or a room. `deviceIds` / `roomId` preset the
 * target (BulkBar, room drop); otherwise the operator picks one.
 */
export function SendFileDialog(props: { file?: FileItem; deviceIds?: string[]; roomId?: number; onClose: () => void }) {
  const { rooms, devices } = useLive()
  const [files, setFiles] = useState<FileItem[]>(props.file ? [props.file] : [])
  const [fileId, setFileId] = useState<number | null>(props.file?.id ?? null)
  const [roomId, setRoomId] = useState<string>(props.roomId?.toString() ?? '')
  const [destDir, setDestDir] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [skipped, setSkipped] = useState<ActionResult[] | null>(null)

  useEffect(() => {
    if (!props.file) api.files().then(setFiles)
  }, [])

  const presetDevices = props.deviceIds?.map((id) => devices.get(id)).filter((d): d is Device => !!d)
  const targetCount = presetDevices
    ? presetDevices.filter(canReceive).length
    : roomId
      ? [...devices.values()].filter((d) => d.room_id === Number(roomId) && canReceive(d)).length
      : 0
  const file = files.find((f) => f.id === fileId)

  if (skipped) {
    return (
      <Modal title="File sent" onClose={props.onClose}>
        <p>Transfer started. Offline devices receive the file when they reconnect.</p>
        {skipped.length > 0 && (
          <>
            <p class="hint">Skipped ({skipped.length}):</p>
            <ul class="result-list">
              {skipped.map((r) => (
                <li>
                  {r.name} <span class="muted">— {r.status.replace('_', ' ')}</span>
                </li>
              ))}
            </ul>
          </>
        )}
        <div class="actions">
          <a class="btn" href="#/files" onClick={props.onClose}>
            View progress
          </a>
          <button class="btn btn-primary" onClick={props.onClose}>
            Close
          </button>
        </div>
      </Modal>
    )
  }

  return (
    <Modal title="Send file" onClose={props.onClose}>
      <form
        class="form"
        onSubmit={async (e) => {
          e.preventDefault()
          if (!fileId) return
          setBusy(true)
          setError('')
          try {
            const res = await api.createTransfer({
              file_id: fileId,
              ...(presetDevices ? { device_ids: presetDevices.map((d) => d.id) } : { room_id: Number(roomId) }),
              dest_dir: destDir.trim() || undefined,
            })
            setSkipped(res.skipped)
          } catch (err) {
            setError((err as Error).message)
            setBusy(false)
          }
        }}
      >
        {props.file ? (
          <p>
            <strong>{props.file.name}</strong> <span class="muted">({formatBytes(props.file.size)})</span>
          </p>
        ) : (
          <label>
            File
            <select value={fileId ?? ''} onChange={(e) => setFileId(Number(e.currentTarget.value) || null)} required>
              <option value="">— Choose from the library —</option>
              {files.map((f) => (
                <option value={f.id}>
                  {f.name} ({formatBytes(f.size)})
                </option>
              ))}
            </select>
            {files.length === 0 && (
              <span class="hint">
                The library is empty. Upload on the <a href="#/files">Files</a> page.
              </span>
            )}
          </label>
        )}
        {presetDevices ? (
          <p>
            To <strong>{presetDevices.length}</strong> selected device{presetDevices.length === 1 ? '' : 's'}
            {targetCount < presetDevices.length && <span class="muted"> ({presetDevices.length - targetCount} cannot receive files)</span>}
          </p>
        ) : (
          <label>
            Room
            <select value={roomId} onChange={(e) => setRoomId(e.currentTarget.value)} required>
              <option value="">— Choose a room —</option>
              {[...rooms]
                .sort((a, b) => byName(a.name, b.name))
                .map((r) => (
                  <option value={r.id}>
                    {r.name} ({r.device_count} devices)
                  </option>
                ))}
            </select>
          </label>
        )}
        <label>
          Destination folder <span class="muted">(optional)</span>
          <input
            placeholder="Default: Public Documents\ProctorNode (Windows), /var/lib/proctornode/files (Linux)"
            value={destDir}
            onInput={(e) => setDestDir(e.currentTarget.value)}
          />
        </label>
        {error && <p class="error">{error}</p>}
        <div class="actions">
          <button type="button" class="btn" onClick={props.onClose} disabled={busy}>
            Cancel
          </button>
          <button class="btn btn-primary" disabled={busy || !file || targetCount === 0}>
            {busy ? 'Sending…' : `Send to ${targetCount} device${targetCount === 1 ? '' : 's'}`}
          </button>
        </div>
      </form>
    </Modal>
  )
}

const statusText: Record<TransferStatus, string> = {
  queued: 'Queued',
  sent: 'Starting',
  downloading: 'Downloading',
  done: 'Done',
  failed: 'Failed',
}

/** Live transfer list; `deviceId` restricts to one device's targets. */
export function TransferList({ deviceId }: { deviceId?: string }) {
  const [transfers, setTransfers] = useState<Transfer[] | null>(null)

  useEffect(() => {
    const load = () => api.transfers(deviceId).then(setTransfers).catch(() => {})
    load()
    const offChanged = live.on('transfers.changed', load)
    const offFiles = live.on('files.changed', load)
    const offUpdate = live.on('transfer.update', (u: { transfer_id: number; device_id: string; status: TransferStatus; bytes: number; error: string }) => {
      setTransfers((list) =>
        list?.map((t) =>
          t.id !== u.transfer_id
            ? t
            : { ...t, targets: t.targets.map((tg) => (tg.device_id === u.device_id ? { ...tg, status: u.status, bytes: u.bytes, error: u.error } : tg)) },
        ) ?? null,
      )
    })
    return () => {
      offChanged()
      offFiles()
      offUpdate()
    }
  }, [deviceId])

  if (!transfers) return <p class="muted">Loading transfers…</p>
  if (transfers.length === 0) return <p class="muted">No transfers yet.</p>

  return (
    <div class="transfers">
      {transfers.map((t) => {
        const targets = deviceId ? t.targets.filter((tg) => tg.device_id === deviceId) : t.targets
        const done = targets.filter((tg) => tg.status === 'done').length
        const failed = targets.filter((tg) => tg.status === 'failed').length
        return (
          <details class="transfer card" open={targets.length <= 40 && done + failed < targets.length}>
            <summary>
              <span class="transfer-name">{t.file.name}</span>
              <span class="muted">
                {done}/{targets.length} done{failed > 0 && <span class="error-inline"> · {failed} failed</span>} · {formatBytes(t.file.size)} ·{' '}
                {t.created_by}, {formatTime(t.created_at)}
                {t.dest_dir && ` · ${t.dest_dir}`}
              </span>
              {failed > 0 && !deviceId && (
                <button
                  class="btn btn-small"
                  onClick={(e) => {
                    e.preventDefault()
                    api.retryTransfer(t.id)
                  }}
                >
                  Retry failed
                </button>
              )}
            </summary>
            <div class="transfer-targets">
              {targets.map((tg) => {
                const frac = tg.status === 'done' ? 1 : t.file.size ? tg.bytes / t.file.size : 0
                return (
                  <div class="transfer-row" title={tg.error}>
                    <span class="transfer-device">{tg.device_name}</span>
                    <span class="meter-track">
                      <span
                        class={`meter-fill ${tg.status === 'failed' ? 'meter-bad' : tg.status === 'done' ? 'meter-ok' : 'meter-warn'}`}
                        style={{ width: `${Math.min(frac, 1) * 100}%` }}
                      />
                    </span>
                    <span class={`transfer-status status-${tg.status}`}>
                      {tg.status === 'downloading' ? `${Math.round(frac * 100)}%` : statusText[tg.status]}
                    </span>
                    {tg.error && <span class="transfer-error error-inline">{tg.error}</span>}
                  </div>
                )
              })}
            </div>
          </details>
        )
      })}
    </div>
  )
}

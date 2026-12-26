import { useEffect, useState } from 'preact/hooks'
import { api } from '../api'
import { live } from '../live'
import { formatTime } from '../format'
import type { FileItem } from '../types'
import { Confirm, Empty, useIsAdmin } from '../components/ui'
import { SendFileDialog, TransferList, UploadZone, formatBytes } from '../components/files'

/** File library and distribution progress (PRD §16). */
export function Files() {
  const [files, setFiles] = useState<FileItem[] | null>(null)
  const [sending, setSending] = useState<FileItem | null>(null)
  const [deleting, setDeleting] = useState<FileItem | null>(null)
  const admin = useIsAdmin()

  useEffect(() => {
    const load = () => api.files().then(setFiles).catch(() => {})
    load()
    return live.on('files.changed', load)
  }, [])

  return (
    <div class="page">
      <h1>Files</h1>
      <UploadZone onUploaded={(f) => setSending(f)} />

      <section class="card">
        <h2>Library</h2>
        {!files ? (
          <p class="muted">Loading…</p>
        ) : files.length === 0 ? (
          <Empty>Upload exam papers, installers or configuration files, then send them to a room.</Empty>
        ) : (
          <table class="table">
            <thead>
              <tr>
                <th>Name</th>
                <th>Size</th>
                <th>SHA-256</th>
                <th>Uploaded</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {files.map((f) => (
                <tr>
                  <td>{f.name}</td>
                  <td class="nowrap">{formatBytes(f.size)}</td>
                  <td class="mono small" title={f.sha256}>
                    {f.sha256.slice(0, 12)}…
                  </td>
                  <td class="nowrap muted">
                    {f.uploaded_by}, {formatTime(f.created_at)}
                  </td>
                  <td class="right nowrap">
                    <button class="btn btn-small btn-primary" onClick={() => setSending(f)}>
                      Send…
                    </button>{' '}
                    {admin && (
                      <button class="btn btn-small btn-danger-outline" onClick={() => setDeleting(f)}>
                        Delete
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      <section>
        <h2>Transfers</h2>
        <TransferList />
      </section>

      {sending && <SendFileDialog file={sending} onClose={() => setSending(null)} />}
      {deleting && (
        <Confirm
          title={`Delete ${deleting.name}?`}
          message="The file and its transfer history are removed from the console. Copies already on devices are not touched."
          confirmLabel="Delete file"
          onClose={() => setDeleting(null)}
          onConfirm={async () => {
            await api.deleteFile(deleting.id)
          }}
        />
      )}
    </div>
  )
}

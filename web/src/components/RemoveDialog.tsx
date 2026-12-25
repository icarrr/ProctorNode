import { useState } from 'preact/hooks'
import { api, ApiError } from '../api'
import { live } from '../live'
import type { Device } from '../types'
import { Confirm } from './ui'

/** Confirm and remove one or more devices. Pass a snapshot: a retry skips devices that are already gone. */
export function RemoveDialog(props: { devices: Device[]; onClose: () => void; onRemoved?: () => void }) {
  const [block, setBlock] = useState(true)
  const { devices } = props
  const one = devices.length === 1

  const removeAll = async () => {
    const failed: string[] = []
    for (const d of devices) {
      try {
        await (block ? api.blockDevice(d.id) : api.deleteDevice(d.id))
      } catch (e) {
        if (!(e instanceof ApiError && e.status === 404)) {
          failed.push(`${d.name} (${(e as Error).message})`)
          continue
        }
      }
      live.remove(d.id)
    }
    if (failed.length) throw new Error(`Could not remove ${failed.join(', ')}`)
    props.onRemoved?.()
  }

  return (
    <Confirm
      title={one ? `Remove ${devices[0].name}?` : `Remove ${devices.length} devices?`}
      message={
        <>
          {!one && (
            <ul class="result-list">
              {devices.map((d) => (
                <li>{d.name}</li>
              ))}
            </ul>
          )}
          {one ? "The device's credentials are revoked and it disappears" : 'Their credentials are revoked and they disappear'}{' '}
          from the console. Without blocking, {one ? 'its agent registers' : 'their agents register'} again as{' '}
          {one ? 'a new device' : 'new devices'} waiting for approval. This does not uninstall the agent: for that, use the
          line in Settings → Stop or remove an agent.
          <label class="radio" style={{ marginTop: '.75rem' }}>
            <input type="checkbox" checked={block} onChange={(e) => setBlock(e.currentTarget.checked)} />{' '}
            Also block {one ? 'this machine' : 'these machines'} (unblock later in Settings)
          </label>
        </>
      }
      confirmLabel={one ? 'Remove device' : `Remove ${devices.length} devices`}
      onClose={props.onClose}
      onConfirm={removeAll}
    />
  )
}

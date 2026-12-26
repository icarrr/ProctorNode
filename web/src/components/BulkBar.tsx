import { type ActionDef, ineligibleReason, useActions } from '../actions'
import type { Device } from '../types'
import { canReceive } from './files'
import { useIsAdmin } from './ui'

/** Sticky bar shown while devices are selected on the dashboard (PRD §13, §18). */
export function BulkBar(props: { selected: Device[]; onAction: (a: ActionDef) => void; onSendFile: () => void; onRemove: () => void; onClear: () => void }) {
  const receivers = props.selected.filter(canReceive).length
  const n = props.selected.length
  const actions = useActions()
  const admin = useIsAdmin()
  return (
    <div class="bulkbar" role="toolbar" aria-label="Actions for selected devices">
      <span class="bulkbar-count">
        {n} selected
      </span>
      <div class="bulkbar-actions">
        {actions.map((a) => {
          const ok = props.selected.filter((d) => ineligibleReason(d, a) === null).length
          return (
            <button
              class={a.destructive ? 'btn btn-danger-outline' : 'btn'}
              disabled={ok === 0}
              title={ok === 0 ? 'None of the selected devices can do this right now' : `${ok} of ${n} can`}
              onClick={() => props.onAction(a)}
            >
              {a.label}
              {ok > 0 && ok < n && <span class="muted"> ({ok})</span>}
            </button>
          )
        })}
        <button class="btn" disabled={receivers === 0} onClick={props.onSendFile} title="Offline devices receive it when they reconnect">
          Send file
          {receivers > 0 && receivers < n && <span class="muted"> ({receivers})</span>}
        </button>
        {admin && (
          <button class="btn btn-danger-outline" onClick={props.onRemove}>
            Remove
          </button>
        )}
        <button class="btn" onClick={props.onClear}>
          Clear
        </button>
      </div>
    </div>
  )
}

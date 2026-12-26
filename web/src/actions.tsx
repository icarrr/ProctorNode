import { useState } from 'preact/hooks'
import { api } from './api'
import { isBrowserAgent } from './format'
import type { ActionResult, ActionStatus, Capabilities, Device } from './types'
import { Modal, useIsAdmin } from './components/ui'

/**
 * Operator actions. `capability` and the eligibility rules mirror
 * checkDevice in internal/server/actions.go, so the UI greys out exactly what
 * the console would reject.
 */
export interface ActionDef {
  key: string
  label: string
  capability: keyof Capabilities
  destructive: boolean
  confirm: (n: number) => string
  /** Offline devices are accepted and get the change when they reconnect. */
  allowOffline?: boolean
  /** Ask for a message shown on the client. */
  withMessage?: boolean
  /** The message must not be empty (Send stays disabled until it is set). */
  messageRequired?: boolean
  /** Extra per-device rule; returns why the device is skipped, or null. */
  extra?: (d: Device) => string | null
  /** The console answers 403 for proctors, so they don't see it. */
  adminOnly?: boolean
}

export const ACTIONS: ActionDef[] = [
  {
    key: 'lock',
    label: 'Lock',
    capability: 'lock',
    destructive: false,
    allowOffline: true,
    withMessage: true,
    confirm: (n) =>
      `Lock ${n} computer${n === 1 ? '' : 's'}? The screen is covered and the keyboard is blocked until you unlock. Offline computers lock when they reconnect.`,
  },
  {
    key: 'unlock',
    label: 'Unlock',
    capability: 'lock',
    destructive: false,
    allowOffline: true,
    confirm: (n) => `Unlock ${n} computer${n === 1 ? '' : 's'}?`,
  },
  {
    key: 'notify',
    label: 'Send message',
    capability: 'notify',
    destructive: false,
    withMessage: true,
    messageRequired: true,
    confirm: (n) =>
      `Show a message on ${n} screen${n === 1 ? '' : 's'} for 15 seconds? Each one starts with the computer's name. Offline computers don't get it.`,
  },
  {
    key: 'keep_awake',
    label: 'Keep awake',
    capability: 'keep_awake',
    destructive: false,
    allowOffline: true,
    confirm: (n) =>
      `Keep ${n} computer${n === 1 ? '' : 's'} awake? Sleep, screen dimming and the idle screen lock are held off until you allow sleep again (a closed laptop lid still sleeps). Offline computers apply it when they reconnect.`,
  },
  {
    key: 'allow_sleep',
    label: 'Allow sleep',
    capability: 'keep_awake',
    destructive: false,
    allowOffline: true,
    confirm: (n) => `Let ${n} computer${n === 1 ? '' : 's'} sleep and dim normally again?`,
  },
  {
    key: 'update_agent',
    label: 'Update agent',
    capability: 'self_update',
    destructive: false,
    adminOnly: true,
    extra: (d) => (d.update_available ? null : 'no newer agent on the console'),
    confirm: (n) =>
      `Update the agent on ${n} device${n === 1 ? '' : 's'}? PCs download the new agent from this console, check it and restart it by themselves (about 5–10 s offline; lock and keep-awake are re-applied). Browser agents (Chromebooks, Chrome/Edge) open an update page instead: someone clicks Update now on each one (the first time, they also pick the agent folder). Rooms with a running exam are skipped.`,
  },
  {
    key: 'restart',
    label: 'Restart',
    capability: 'power',
    destructive: true,
    confirm: (n) => `Restart ${n} computer${n === 1 ? '' : 's'}? Open applications are closed and unsaved work is lost.`,
  },
  {
    key: 'shutdown',
    label: 'Shut down',
    capability: 'power',
    destructive: true,
    confirm: (n) =>
      `Shut down ${n} computer${n === 1 ? '' : 's'}? Unsaved work is lost, and someone must switch them on again by hand.`,
  },
]

/** The actions the signed-in operator may run. */
export function useActions(): ActionDef[] {
  const admin = useIsAdmin()
  return admin ? ACTIONS : ACTIONS.filter((a) => !a.adminOnly)
}

/** Why a device cannot run the action, or null if it can. */
export function ineligibleReason(d: Device, a: ActionDef): string | null {
  if (!d.approved) return 'not approved'
  if (!d.online) return a.allowOffline ? null : 'offline'
  if (!d.capabilities[a.capability]) {
    if (a.key === 'update_agent' && d.agent_type === 'native') return 'agent too old to update itself: re-run the setup line once'
    if (a.key === 'update_agent' && isBrowserAgent(d)) return 'extension too old: copy the new version onto it by hand once'
    return 'not supported by this device'
  }
  return a.extra ? a.extra(d) : null
}

const statusLabel: Record<ActionStatus, string> = {
  ok: 'Done',
  queued: 'Queued',
  offline: 'Offline',
  unsupported: 'Not supported',
  not_approved: 'Not approved',
  not_found: 'Removed',
  error: 'Failed',
}

/**
 * Confirm → run → results, for one action on a set of devices. Ineligible
 * devices are listed up front and not sent.
 */
export function ActionDialog(props: { action: ActionDef; devices: Device[]; onClose: () => void }) {
  const { action, devices } = props
  const eligible = devices.filter((d) => ineligibleReason(d, action) === null)
  const skipped = devices.filter((d) => ineligibleReason(d, action) !== null)
  const [phase, setPhase] = useState<'confirm' | 'running' | 'done'>('confirm')
  const [results, setResults] = useState<ActionResult[]>([])
  const [error, setError] = useState('')
  const [message, setMessage] = useState('')

  const run = async () => {
    setPhase('running')
    try {
      setResults(await api.runAction(action.key, eligible.map((d) => d.id), message.trim() || undefined))
      setPhase('done')
    } catch (e) {
      setError((e as Error).message)
      setPhase('confirm')
    }
  }

  const failed = results.filter((r) => r.status !== 'ok' && r.status !== 'queued')
  const queued = results.filter((r) => r.status === 'queued')
  const notes = results.filter((r) => r.status === 'ok' && r.error)

  return (
    <Modal title={phase === 'done' ? `${action.label}: results` : action.label} onClose={props.onClose}>
      {phase !== 'done' ? (
        <>
          {eligible.length > 0 ? (
            <p>{action.confirm(eligible.length)}</p>
          ) : (
            <p>None of the selected devices can do this right now.</p>
          )}
          {eligible.length > 0 && eligible.length <= 8 && (
            <p class="muted">{eligible.map((d) => d.name).join(', ')}</p>
          )}
          {skipped.length > 0 && (
            <div class="skipped">
              <p class="hint">Skipped ({skipped.length}):</p>
              <ul class="result-list">
                {skipped.slice(0, 10).map((d) => (
                  <li>
                    {d.name} <span class="muted">— {ineligibleReason(d, action)}</span>
                  </li>
                ))}
                {skipped.length > 10 && <li class="muted">…and {skipped.length - 10} more</li>}
              </ul>
            </div>
          )}
          {action.withMessage && eligible.length > 0 && (
            <label class="form-inline">
              Message on screen {!action.messageRequired && <span class="muted">(optional)</span>}
              <input
                maxLength={200}
                placeholder={action.messageRequired ? '10 minutes left' : 'Please wait...'}
                value={message}
                onInput={(e) => setMessage(e.currentTarget.value)}
              />
            </label>
          )}
          {error && <p class="error">{error}</p>}
          <div class="actions">
            <button class="btn" onClick={props.onClose} disabled={phase === 'running'}>
              Cancel
            </button>
            {eligible.length > 0 && (
              <button
                class={action.destructive ? 'btn btn-danger' : 'btn btn-primary'}
                onClick={run}
                disabled={phase === 'running' || (action.messageRequired && !message.trim())}
              >
                {phase === 'running' ? 'Sending…' : `${action.label} ${eligible.length}`}
              </button>
            )}
          </div>
        </>
      ) : (
        <>
          <p>
            <strong>{results.length - failed.length - queued.length}</strong> of {results.length} done
            {queued.length > 0 && <>, <strong>{queued.length}</strong> queued</>}.
          </p>
          {notes.length > 0 && (
            <ul class="result-list">
              {notes.map((r) => (
                <li>
                  {r.name}: <span class="muted">{r.error}</span>
                </li>
              ))}
            </ul>
          )}
          {queued.length > 0 && (
            <ul class="result-list">
              {queued.map((r) => (
                <li>
                  {r.name}: <span class="muted">{r.error || 'applies when the device reconnects'}</span>
                </li>
              ))}
            </ul>
          )}
          {failed.length > 0 && (
            <ul class="result-list">
              {failed.map((r) => (
                <li>
                  {r.name}: <span class="error-inline">{statusLabel[r.status]}</span>
                  {r.error && <span class="muted"> — {r.error}</span>}
                </li>
              ))}
            </ul>
          )}
          <div class="actions">
            <button class="btn btn-primary" onClick={props.onClose}>
              Close
            </button>
          </div>
        </>
      )}
    </Modal>
  )
}

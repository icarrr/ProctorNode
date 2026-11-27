import { useEffect, useRef, useState } from 'preact/hooks'
import { STALE_MS, useScreens } from '../screen'
import type { Device } from '../types'
import { Empty, Freshness } from '../components/ui'

const BUTTONS: Record<number, number> = { 0: 0, 1: 1, 2: 2 }

/** Focus view of one screen with optional remote control (PRD §4–8). */
export function ScreenTab({ device: d }: { device: Device }) {
  const { attach, states, send, remote, connected, ages } = useScreens([d.id], 'focus')
  const [fit, setFit] = useState(true)
  const [controlling, setControlling] = useState(false)
  const [notice, setNotice] = useState('')
  const wrap = useRef<HTMLDivElement>(null)
  const canvas = useRef<HTMLCanvasElement | null>(null)
  const pendingMove = useRef<{ x: number; y: number } | null>(null)
  const st = states[d.id] ?? {}

  useEffect(() => {
    if (!remote || remote.device_id !== d.id) return
    if (remote.type === 'remote.started') {
      setControlling(true)
      setNotice('')
      canvas.current?.focus()
    } else {
      setControlling(false)
      setNotice(remote.type === 'remote.error' ? `Could not start: ${remote.error}` : `Session ended: ${remote.reason}`)
    }
  }, [remote])

  // Mouse moves are coalesced to one per animation frame.
  useEffect(() => {
    if (!controlling) return
    let raf = 0
    const tick = () => {
      if (pendingMove.current) {
        send({ type: 'input', device_id: d.id, event: { kind: 'move', ...pendingMove.current } })
        pendingMove.current = null
      }
      raf = requestAnimationFrame(tick)
    }
    raf = requestAnimationFrame(tick)
    return () => cancelAnimationFrame(raf)
  }, [controlling])

  if (!d.capabilities.screen && d.last_seen !== null) return <Empty>This device does not support screen viewing.</Empty>
  if (!d.approved) return <Empty>Approve this device to view its screen.</Empty>

  const pos = (e: MouseEvent) => {
    const r = (e.currentTarget as HTMLCanvasElement).getBoundingClientRect()
    return { x: (e.clientX - r.left) / r.width, y: (e.clientY - r.top) / r.height }
  }
  const input = (event: object) => send({ type: 'input', device_id: d.id, event })
  const canControl = d.online && d.capabilities.input && !!st.width && !st.error

  const handlers = controlling
    ? {
        onMouseMove: (e: MouseEvent) => (pendingMove.current = pos(e)),
        onMouseDown: (e: MouseEvent) => {
          e.preventDefault()
          canvas.current?.focus()
          if (e.button in BUTTONS) input({ kind: 'down', button: BUTTONS[e.button], ...pos(e) })
        },
        onMouseUp: (e: MouseEvent) => e.button in BUTTONS && input({ kind: 'up', button: BUTTONS[e.button], ...pos(e) }),
        onWheel: (e: WheelEvent) => {
          e.preventDefault()
          input({ kind: 'wheel', delta: e.deltaY < 0 ? 1 : -1 })
        },
        onContextMenu: (e: Event) => e.preventDefault(),
        onKeyDown: (e: KeyboardEvent) => {
          e.preventDefault()
          input({ kind: 'key', code: e.code, down: true })
        },
        onKeyUp: (e: KeyboardEvent) => {
          e.preventDefault()
          input({ kind: 'key', code: e.code, down: false })
        },
      }
    : {}

  return (
    <section class="card screen-view">
      <div class="toolbar">
        <button class="btn btn-small" onClick={() => setFit(!fit)}>
          {fit ? 'Actual size' : 'Fit to window'}
        </button>
        <button class="btn btn-small" onClick={() => wrap.current?.requestFullscreen?.()}>
          Full screen
        </button>
        {controlling ? (
          <button class="btn btn-small btn-danger" onClick={() => send({ type: 'remote.stop', device_id: d.id })}>
            Stop remote control
          </button>
        ) : (
          <button
            class="btn btn-small btn-primary"
            disabled={!canControl}
            title={canControl ? 'The student sees a banner while you are in control' : 'Remote control unavailable'}
            onClick={() => send({ type: 'remote.start', device_id: d.id })}
          >
            Remote control
          </button>
        )}
        <span class="muted small">
          {!connected
            ? 'Connecting…'
            : st.width
              ? `${st.width}×${st.height}${controlling ? ' · You are in control — click the screen, then type' : ''}`
              : ''}
        </span>
      </div>
      {notice && <p class="hint">{notice}</p>}
      <div ref={wrap} class={`screen-wrap ${fit ? 'fit' : 'actual'} ${controlling ? 'controlling' : ''}`}>
        <canvas
          tabIndex={0}
          ref={(el) => {
            if (el) canvas.current = el
            attach(d.id)(el)
          }}
          {...handlers}
        />
        {(!d.online || st.error || !st.width) && (
          <div class="wall-overlay">{!d.online ? 'Device is offline' : st.error ?? 'Waiting for the screen…'}</div>
        )}
        {d.online && !st.error && !!st.width && <Freshness age={ages[d.id]} stale={STALE_MS} />}
      </div>
      {controlling && <p class="hint">Ctrl+Alt+Del and some system shortcuts cannot be sent from a browser.</p>}
    </section>
  )
}

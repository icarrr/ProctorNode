import { useEffect, useRef, useState } from 'preact/hooks'

/**
 * Screen streaming client for /api/screen/ws. Binary messages are JPEG tiles
 * prefixed with the 16-byte FrameHeader from internal/protocol:
 *   0 version · 1 kind · 2-3 stream · 4-7 seq · 8-9 x · 10-11 y · 12-13 w · 14-15 h
 */

export interface StreamState {
  width?: number
  height?: number
  error?: string
}

export type Profile = 'thumb' | 'focus'

/**
 * Agents send a full frame at least every 10 s even when nothing changes, so
 * a stream that has been quiet for longer than this is stuck, not idle.
 */
export const STALE_MS = 25_000

/** Draws tiles onto one canvas; drops tiles older than one already drawn at the same spot. */
class Compositor {
  private ctx: CanvasRenderingContext2D | null
  private seen = new Map<number, number>()
  constructor(readonly canvas: HTMLCanvasElement) {
    this.ctx = canvas.getContext('2d')
  }
  resize(w: number, h: number) {
    if (this.canvas.width !== w || this.canvas.height !== h) {
      this.canvas.width = w
      this.canvas.height = h
    }
    this.seen.clear() // stream restarted or resized: sequence numbers start over
  }
  async tile(seq: number, x: number, y: number, body: Blob) {
    const key = (y << 16) | x
    if ((this.seen.get(key) ?? -1) > seq) return
    this.seen.set(key, seq)
    const bmp = await createImageBitmap(body)
    if (this.seen.get(key) === seq) this.ctx?.drawImage(bmp, x, y)
    bmp.close()
  }
}

interface Hook {
  /** Ref callback: attach a canvas for a device. */
  attach: (deviceId: string) => (el: HTMLCanvasElement | null) => void
  states: Record<string, StreamState>
  connected: boolean
  send: (msg: object) => void
  /** Last remote-control event for the caller to react to. */
  remote: { type: string; device_id: string; error?: string; reason?: string } | null
  /** Milliseconds since the last frame per streaming device, refreshed every second. */
  ages: Record<string, number>
}

export function useScreens(deviceIds: string[], profile: Profile): Hook {
  const key = deviceIds.join(',')
  const [states, setStates] = useState<Record<string, StreamState>>({})
  const [connected, setConnected] = useState(false)
  const [remote, setRemote] = useState<Hook['remote']>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const compositors = useRef(new Map<string, Compositor>())
  const streamToDevice = useRef(new Map<number, string>())
  const pendingSize = useRef(new Map<string, [number, number]>())
  const lastFrame = useRef(new Map<string, number>()) // not state: tiles arrive far too often to re-render
  const refs = useRef(new Map<string, (el: HTMLCanvasElement | null) => void>())
  const [ages, setAges] = useState<Record<string, number>>({})

  useEffect(() => {
    if (deviceIds.length === 0) return
    let closed = false
    let retry: number | undefined
    const update = (id: string, patch: StreamState) => setStates((s) => ({ ...s, [id]: { ...s[id], ...patch } }))

    const open = () => {
      const proto = location.protocol === 'https:' ? 'wss' : 'ws'
      const ws = new WebSocket(`${proto}://${location.host}/api/screen/ws?devices=${encodeURIComponent(key)}&profile=${profile}`)
      ws.binaryType = 'arraybuffer'
      wsRef.current = ws
      ws.onopen = () => setConnected(true)
      ws.onmessage = (ev) => {
        if (ev.data instanceof ArrayBuffer) {
          const v = new DataView(ev.data)
          if (ev.data.byteLength < 16) return
          const id = streamToDevice.current.get(v.getUint16(2))
          if (id) lastFrame.current.set(id, Date.now())
          const c = id && compositors.current.get(id)
          if (c) c.tile(v.getUint32(4), v.getUint16(8), v.getUint16(10), new Blob([ev.data.slice(16)], { type: 'image/jpeg' }))
          return
        }
        const msg = JSON.parse(ev.data)
        const dev = (stream: number) => streamToDevice.current.get(stream)
        switch (msg.type) {
          case 'screen.streams':
            streamToDevice.current = new Map(msg.streams.map((s: any) => [s.id, s.device_id]))
            for (const s of msg.streams) if (s.error) update(s.device_id, { error: s.error })
            break
          case 'screen.info': {
            const id = dev(msg.stream)
            if (!id) break
            if (msg.error) {
              update(id, { error: msg.error })
              break
            }
            update(id, { width: msg.width, height: msg.height, error: undefined })
            lastFrame.current.set(id, Date.now()) // (re)started: give it a full interval before calling it stale
            const c = compositors.current.get(id)
            pendingSize.current.set(id, [msg.width, msg.height]) // for a canvas attached later
            if (c) c.resize(msg.width, msg.height)
            break
          }
          case 'screen.error': {
            const id = dev(msg.stream)
            if (id) update(id, { error: msg.error })
            break
          }
          case 'remote.started':
          case 'remote.ended':
          case 'remote.error':
            setRemote(msg)
            break
        }
      }
      ws.onclose = () => {
        setConnected(false)
        if (!closed) retry = window.setTimeout(open, 2000)
      }
    }
    open()

    // Freshness: once a second, publish frame ages and ask a stuck stream for
    // a keyframe (at most once per stale period; the console rate-limits too).
    const asked = new Map<string, number>()
    const ticker = window.setInterval(() => {
      const now = Date.now()
      const next: Record<string, number> = {}
      for (const [id, t] of lastFrame.current) {
        next[id] = now - t
        if (now - t > STALE_MS && now - (asked.get(id) ?? 0) > STALE_MS && wsRef.current?.readyState === WebSocket.OPEN) {
          asked.set(id, now)
          wsRef.current.send(JSON.stringify({ type: 'keyframe', device_id: id }))
        }
      }
      setAges(next)
    }, 1000)

    return () => {
      closed = true
      clearInterval(ticker)
      lastFrame.current.clear()
      clearTimeout(retry)
      wsRef.current?.close()
      wsRef.current = null
      setStates({})
    }
  }, [key, profile])

  // One stable callback per device: a fresh function each render would make
  // Preact detach and re-attach the canvas on every live update. A null call
  // is ignored; a different canvas for the device replaces the compositor.
  const attach = (deviceId: string) => {
    let cb = refs.current.get(deviceId)
    if (!cb) {
      cb = (el: HTMLCanvasElement | null) => {
        if (!el || compositors.current.get(deviceId)?.canvas === el) return
        const c = new Compositor(el)
        compositors.current.set(deviceId, c)
        const size = pendingSize.current.get(deviceId)
        if (size) c.resize(size[0], size[1])
      }
      refs.current.set(deviceId, cb)
    }
    return cb
  }

  const send = (msg: object) => {
    if (wsRef.current?.readyState === WebSocket.OPEN) wsRef.current.send(JSON.stringify(msg))
  }

  return { attach, states, connected, send, remote, ages }
}

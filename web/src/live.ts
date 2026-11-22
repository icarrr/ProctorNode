import { useEffect, useState } from 'preact/hooks'
import { api } from './api'
import type { Device, Room } from './types'

/**
 * Live device and room state. Loads once over REST, then applies pushes from
 * /api/ws. On reconnect it reloads everything, so a missed message never
 * leaves the view stale.
 */
export interface LiveState {
  devices: Map<string, Device>
  rooms: Room[]
  connected: boolean
  loaded: boolean
}

type Listener = (s: LiveState) => void
type MessageListener = (payload: any) => void

class LiveStore {
  state: LiveState = { devices: new Map(), rooms: [], connected: false, loaded: false }
  private listeners = new Set<Listener>()
  private messageListeners = new Map<string, Set<MessageListener>>()
  private ws: WebSocket | null = null
  private retry = 0
  private stopped = true
  private timer: number | undefined

  /** Listen for one push message type (e.g. transfer.update). */
  on(type: string, fn: MessageListener) {
    if (!this.messageListeners.has(type)) this.messageListeners.set(type, new Set())
    this.messageListeners.get(type)!.add(fn)
    return () => {
      this.messageListeners.get(type)?.delete(fn)
    }
  }

  subscribe(fn: Listener) {
    this.listeners.add(fn)
    return () => this.listeners.delete(fn)
  }

  private set(patch: Partial<LiveState>) {
    this.state = { ...this.state, ...patch }
    this.listeners.forEach((fn) => fn(this.state))
  }

  start() {
    if (!this.stopped) return
    this.stopped = false
    this.connect()
  }

  stop() {
    this.stopped = true
    clearTimeout(this.timer)
    this.ws?.close()
    this.ws = null
    this.state = { devices: new Map(), rooms: [], connected: false, loaded: false }
  }

  async reloadDevices() {
    const list = await api.devices()
    this.set({ devices: new Map(list.map((d) => [d.id, d])), loaded: true })
  }

  async reloadRooms() {
    this.set({ rooms: await api.rooms() })
  }

  /** Apply a device returned by a REST call without waiting for the push. */
  upsert(d: Device) {
    const devices = new Map(this.state.devices)
    devices.set(d.id, d)
    this.set({ devices })
  }

  remove(id: string) {
    const devices = new Map(this.state.devices)
    devices.delete(id)
    this.set({ devices })
  }

  private connect() {
    const proto = location.protocol === 'https:' ? 'wss' : 'ws'
    const ws = new WebSocket(`${proto}://${location.host}/api/ws`)
    this.ws = ws
    ws.onopen = () => {
      this.retry = 0
      this.set({ connected: true })
      Promise.all([this.reloadDevices(), this.reloadRooms()]).catch(() => {})
    }
    ws.onmessage = (ev) => {
      const msg = JSON.parse(ev.data) as { type: string; payload?: any }
      switch (msg.type) {
        case 'device.update':
          this.upsert(msg.payload as Device)
          break
        case 'device.removed':
          this.remove(msg.payload.id)
          break
        case 'devices.reload':
          this.reloadDevices().catch(() => {})
          break
        case 'rooms.changed':
          this.reloadRooms().catch(() => {})
          this.reloadDevices().catch(() => {})
          break
      }
      this.messageListeners.get(msg.type)?.forEach((fn) => fn(msg.payload))
    }
    ws.onclose = () => {
      if (this.ws !== ws) return
      this.set({ connected: false })
      if (this.stopped) return
      const delay = Math.min(1000 * 2 ** this.retry, 15000)
      this.retry++
      this.timer = window.setTimeout(() => this.connect(), delay)
    }
  }
}

export const live = new LiveStore()

export function useLive(): LiveState {
  const [s, setS] = useState(live.state)
  useEffect(() => {
    setS(live.state)
    const unsub = live.subscribe(setS)
    return () => {
      unsub()
    }
  }, [])
  return s
}

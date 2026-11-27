import { useEffect, useMemo, useState } from 'preact/hooks'
import { useLive } from '../live'
import { byName } from '../format'
import { STALE_MS, useScreens } from '../screen'
import { Empty, Freshness, LockBadge, AwakeBadge } from '../components/ui'
import type { Device } from '../types'

const SIZES = [4, 9, 16, 25]

function readPref(key: string, fallback: string) {
  try {
    return localStorage.getItem(key) ?? fallback
  } catch {
    return fallback
  }
}
function writePref(key: string, value: string) {
  try {
    localStorage.setItem(key, value)
  } catch {}
}

/** Many screens at once, low frame rate (PRD §11–12). */
export function ScreenWall() {
  const { devices, rooms } = useLive()
  const sortedRooms = useMemo(() => [...rooms].sort((a, b) => byName(a.name, b.name)), [rooms])
  const [roomId, setRoomId] = useState(() => readPref('wall.room', ''))
  const [size, setSize] = useState(() => Number(readPref('wall.size', '9')))
  const [page, setPage] = useState(0)

  useEffect(() => {
    if (!roomId && sortedRooms.length) setRoomId(String(sortedRooms[0].id))
  }, [sortedRooms])

  const inRoom = [...devices.values()]
    .filter((d) => d.approved && (roomId === 'all' || String(d.room_id) === roomId))
    .sort((a, b) => byName(a.name, b.name))
  const pages = Math.max(1, Math.ceil(inRoom.length / size))
  const current = Math.min(page, pages - 1)
  const shown = inRoom.slice(current * size, (current + 1) * size)
  const watchable = shown.filter((d) => d.capabilities.screen || d.last_seen === null)

  return (
    <div class="page">
      <header class="wall-head">
        <h1>Screen Wall</h1>
        <div class="toolbar">
          <select
            value={roomId}
            onChange={(e) => {
              setRoomId(e.currentTarget.value)
              writePref('wall.room', e.currentTarget.value)
              setPage(0)
            }}
          >
            {sortedRooms.map((r) => (
              <option value={String(r.id)}>{r.name}</option>
            ))}
            <option value="all">All devices</option>
          </select>
          <select
            value={String(size)}
            onChange={(e) => {
              setSize(Number(e.currentTarget.value))
              writePref('wall.size', e.currentTarget.value)
              setPage(0)
            }}
            aria-label="Screens per page"
          >
            {SIZES.map((n) => (
              <option value={String(n)}>{n} screens</option>
            ))}
          </select>
          {pages > 1 && (
            <span class="pager">
              <button class="btn btn-small" disabled={current === 0} onClick={() => setPage(current - 1)}>
                ‹
              </button>
              Page {current + 1} / {pages}
              <button class="btn btn-small" disabled={current >= pages - 1} onClick={() => setPage(current + 1)}>
                ›
              </button>
            </span>
          )}
        </div>
      </header>
      {inRoom.length === 0 ? (
        <Empty>No approved devices in this room.</Empty>
      ) : (
        <Wall devices={shown} watch={watchable} columns={Math.sqrt(size)} />
      )}
    </div>
  )
}

function Wall({ devices, watch, columns }: { devices: Device[]; watch: Device[]; columns: number }) {
  const { attach, states, ages } = useScreens(
    watch.map((d) => d.id),
    'thumb',
  )
  return (
    <div class="wall" style={{ gridTemplateColumns: `repeat(${columns}, minmax(0, 1fr))` }}>
      {devices.map((d) => {
        const st = states[d.id] ?? {}
        const message = !d.online
          ? 'Offline'
          : !d.capabilities.screen
            ? 'Screen not supported'
            : st.error ?? (st.width ? '' : 'Connecting…')
        return (
          <a class={`wall-tile status-${d.status}`} href={`#/devices/${d.id}/screen`}>
            <div class="wall-screen">
              <canvas ref={attach(d.id)} />
              {message && <div class="wall-overlay">{message}</div>}
              {!message && <Freshness age={ages[d.id]} stale={STALE_MS} />}
            </div>
            <div class="wall-label">
              <span class={`dot dot-${d.status}`} />
              <span class="wall-name">{d.name}</span>
              <LockBadge device={d} /> <AwakeBadge device={d} />
              {d.telemetry?.user && <span class="muted small">{d.telemetry.user}</span>}
            </div>
          </a>
        )
      })}
    </div>
  )
}

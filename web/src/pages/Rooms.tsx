import { useState } from 'preact/hooks'
import { api } from '../api'
import { live, useLive } from '../live'
import { byName } from '../format'
import type { Room } from '../types'
import { Confirm, Empty, Modal, useIsAdmin } from '../components/ui'

export function Rooms() {
  const { rooms, devices } = useLive()
  const [name, setName] = useState('')
  const [error, setError] = useState('')
  const [renaming, setRenaming] = useState<Room | null>(null)
  const [deleting, setDeleting] = useState<Room | null>(null)
  const admin = useIsAdmin()

  const online = (roomId: number) => [...devices.values()].filter((d) => d.room_id === roomId && d.online).length

  return (
    <div class="page">
      <h1>Rooms</h1>
      {admin && (
      <form
        class="toolbar card"
        onSubmit={async (e) => {
          e.preventDefault()
          setError('')
          try {
            await api.createRoom(name)
            setName('')
            await live.reloadRooms()
          } catch (err) {
            setError((err as Error).message)
          }
        }}
      >
        <input placeholder="New room name, e.g. Room A" value={name} onInput={(e) => setName(e.currentTarget.value)} required />
        <button class="btn btn-primary">Add room</button>
        {error && <span class="error">{error}</span>}
      </form>
      )}

      {rooms.length === 0 ? (
        <Empty>No rooms yet. Rooms group devices for the dashboard and, later, bulk actions and file distribution.</Empty>
      ) : (
        <section class="card">
          <table class="table">
            <thead>
              <tr>
                <th>Room</th>
                <th>Devices</th>
                <th>Online</th>
                {admin && <th />}
              </tr>
            </thead>
            <tbody>
              {[...rooms]
                .sort((a, b) => byName(a.name, b.name))
                .map((r) => (
                  <tr>
                    <td>{r.name}</td>
                    <td>{r.device_count}</td>
                    <td>{online(r.id)}</td>
                    {admin && (
                      <td class="right">
                        <button class="btn btn-small" onClick={() => setRenaming(r)}>
                          Rename
                        </button>{' '}
                        <button class="btn btn-small btn-danger-outline" onClick={() => setDeleting(r)}>
                          Delete
                        </button>
                      </td>
                    )}
                  </tr>
                ))}
            </tbody>
          </table>
          {admin && <p class="hint">To move a device to another room, open the device and choose Edit.</p>}
        </section>
      )}

      {renaming && <RenameRoom room={renaming} onClose={() => setRenaming(null)} />}
      {deleting && (
        <Confirm
          title={`Delete ${deleting.name}?`}
          message={`${deleting.device_count} device(s) in this room become unassigned. Devices themselves are not removed.`}
          confirmLabel="Delete room"
          onClose={() => setDeleting(null)}
          onConfirm={async () => {
            await api.deleteRoom(deleting.id)
            await Promise.all([live.reloadRooms(), live.reloadDevices()])
          }}
        />
      )}
    </div>
  )
}

function RenameRoom({ room, onClose }: { room: Room; onClose: () => void }) {
  const [name, setName] = useState(room.name)
  const [error, setError] = useState('')
  return (
    <Modal title={`Rename ${room.name}`} onClose={onClose}>
      <form
        class="form"
        onSubmit={async (e) => {
          e.preventDefault()
          try {
            await api.renameRoom(room.id, name)
            await live.reloadRooms()
            onClose()
          } catch (err) {
            setError((err as Error).message)
          }
        }}
      >
        <label>
          Room name
          <input value={name} onInput={(e) => setName(e.currentTarget.value)} required autoFocus />
        </label>
        {error && <p class="error">{error}</p>}
        <div class="actions">
          <button type="button" class="btn" onClick={onClose}>
            Cancel
          </button>
          <button class="btn btn-primary">Save</button>
        </div>
      </form>
    </Modal>
  )
}

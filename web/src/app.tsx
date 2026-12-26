import { useEffect, useState } from 'preact/hooks'
import { api, setUnauthorizedHandler } from './api'
import { live, useLive } from './live'
import type { User } from './types'
import { Login } from './pages/Login'
import { Dashboard } from './pages/Dashboard'
import { DeviceDetail } from './pages/DeviceDetail'
import { Rooms } from './pages/Rooms'
import { Audit } from './pages/Audit'
import { Settings } from './pages/Settings'
import { Files } from './pages/Files'
import { ScreenWall } from './pages/ScreenWall'
import { Exams } from './pages/Exams'
import { ExamDetail } from './pages/ExamDetail'
import { ME_CHANGED, Me, ThemeToggle } from './components/ui'
import { AlertCenter } from './components/AlertCenter'

/** Hash routes: #/ · #/devices/:id · #/rooms · #/audit · #/settings */
function useRoute(): string[] {
  const parse = () => location.hash.replace(/^#\/?/, '').split('/').filter(Boolean)
  const [route, setRoute] = useState(parse)
  useEffect(() => {
    const onChange = () => setRoute(parse())
    addEventListener('hashchange', onChange)
    return () => removeEventListener('hashchange', onChange)
  }, [])
  return route
}

export function App() {
  const [user, setUser] = useState<User | null | undefined>(undefined) // undefined = checking

  useEffect(() => {
    setUnauthorizedHandler(() => {
      live.stop()
      setUser(null)
    })
    api.me().then(setUser, () => setUser(null))
    // Settings renamed the signed-in operator: refresh the name (and role) in the shell.
    const refresh = () => api.me().then(setUser, () => {})
    addEventListener(ME_CHANGED, refresh)
    return () => removeEventListener(ME_CHANGED, refresh)
  }, [])

  useEffect(() => {
    if (user) live.start()
  }, [user])

  if (user === undefined) return <div class="splash">Loading…</div>
  if (user === null) return <Login onLogin={setUser} />
  return (
    <Shell
      user={user}
      onLogout={async () => {
        await api.logout().catch(() => {})
        live.stop()
        // Back to the public landing page, which "/" shows without a session.
        location.href = '/'
        setUser(null)
      }}
    />
  )
}

function Shell({ user, onLogout }: { user: User; onLogout: () => void }) {
  const route = useRoute()
  const { connected, devices } = useLive()
  const pending = [...devices.values()].filter((d) => !d.approved).length
  const page = route[0] ?? ''

  const nav = [
    { href: '#/', label: 'Dashboard', active: page === '' || page === 'devices' },
    { href: '#/exams', label: 'Exams', active: page === 'exams' },
    { href: '#/wall', label: 'Screen Wall', active: page === 'wall' },
    { href: '#/rooms', label: 'Rooms', active: page === 'rooms' },
    { href: '#/files', label: 'Files', active: page === 'files' },
    { href: '#/audit', label: 'Audit log', active: page === 'audit' },
    { href: '#/settings', label: 'Settings', active: page === 'settings' },
  ]

  let content
  if (page === 'devices' && route[1]) content = <DeviceDetail id={route[1]} tab={route[2] ?? 'overview'} />
  else if (page === 'rooms') content = <Rooms />
  else if (page === 'wall') content = <ScreenWall />
  else if (page === 'exams' && route[1]) content = <ExamDetail id={Number(route[1])} />
  else if (page === 'exams') content = <Exams />
  else if (page === 'files') content = <Files />
  else if (page === 'audit') content = <Audit />
  else if (page === 'settings') content = <Settings />
  else content = <Dashboard />

  return (
    <Me.Provider value={user}>
    <div class="shell">
      <header class="topbar">
        <div class="topbar-inner">
          <a class="brand" href="#/">
            <img src="/brand/logo.svg" alt="" width="30" height="30" />
            ProctorNode
          </a>
          <nav class="nav">
            {nav.map((n) => (
              <a href={n.href} class={n.active ? 'active' : ''}>
                {n.label}
                {n.label === 'Dashboard' && pending > 0 && <span class="nav-count">{pending}</span>}
              </a>
            ))}
          </nav>
          <div class="topbar-right">
            <span class={connected ? 'conn conn-ok' : 'conn conn-bad'} title={connected ? 'Live updates connected' : 'Reconnecting…'}>
              <span class="conn-text">{connected ? 'Live' : 'Reconnecting'}</span>
            </span>
            <span class="user">{user.username}</span>
            <AlertCenter />
            <ThemeToggle />
            <button class="btn btn-small" onClick={onLogout}>
              Log out
            </button>
          </div>
        </div>
      </header>
      <main class="main">{content}</main>
    </div>
    </Me.Provider>
  )
}

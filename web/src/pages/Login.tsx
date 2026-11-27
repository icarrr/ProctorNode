import { useState } from 'preact/hooks'
import { api } from '../api'
import type { User } from '../types'
import { ThemeToggle } from '../components/ui'

export function Login({ onLogin }: { onLogin: (u: User) => void }) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  return (
    <div class="login-wrap">
      <ThemeToggle class="login-theme" />
      <form
        class="login card"
        onSubmit={async (e) => {
          e.preventDefault()
          setBusy(true)
          setError('')
          try {
            onLogin(await api.login(username, password))
          } catch (err) {
            setError((err as Error).message)
            setBusy(false)
          }
        }}
      >
        <div class="brand brand-large">
          <img src="/brand/logo.svg" alt="" width="40" height="40" />
          ProctorNode
        </div>
        <p class="muted">Operator console</p>
        <label>
          Username
          <input value={username} onInput={(e) => setUsername(e.currentTarget.value)} autoComplete="username" required autoFocus />
        </label>
        <label>
          Password
          <input
            type="password"
            value={password}
            onInput={(e) => setPassword(e.currentTarget.value)}
            autoComplete="current-password"
            required
          />
        </label>
        {error && <p class="error">{error}</p>}
        <button class="btn btn-primary btn-block" disabled={busy}>
          {busy ? 'Signing in…' : 'Sign in'}
        </button>
        <a class="login-home" href="/">
          ← ProctorNode home and device setup
        </a>
      </form>
    </div>
  )
}

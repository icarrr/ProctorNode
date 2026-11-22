import { useState } from 'preact/hooks'
import { api } from '../api'
import type { User } from '../types'

export function Login({ onLogin }: { onLogin: (u: User) => void }) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  return (
    <div class="login-wrap">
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
          <span class="brand-mark" aria-hidden="true" />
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
      </form>
    </div>
  )
}

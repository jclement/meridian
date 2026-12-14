// Sign-in uses the gateway's existing admin session and failed-login throttle.
import { ArrowRight, Fingerprint, MapPinned } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { admin } from './api'
import { ErrorText } from './common'

export function Login({ onSuccess }: { onSuccess: () => void }) {
  const [error, setError] = useState<unknown>()
  const [pending, setPending] = useState(false)

  async function signIn(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    setError(undefined)
    setPending(true)
    try {
      await admin('/login', 'POST', { username: form.get('username'), password: form.get('password') })
      onSuccess()
    } catch (err) { setError(err) }
    finally { setPending(false) }
  }

  return <main className="login-view">
    <div className="login-box">
      <div className="brand"><MapPinned size={20} /> meridian</div>
      <h1>Operator sign-in</h1>
      <form onSubmit={event => void signIn(event)}>
        <label>Username<input name="username" autoComplete="username" defaultValue="admin" required /></label>
        <label>Password<input name="password" type="password" autoComplete="current-password" required /></label>
        <ErrorText error={error} />
        <button className="primary" disabled={pending}><Fingerprint size={16} />{pending ? 'Signing in…' : 'Sign in'}<ArrowRight size={15} /></button>
      </form>
    </div>
  </main>
}

// The login form supplies the documented admin identity and reports invalid credentials.
import '@testing-library/jest-dom/vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Login } from './login'

afterEach(() => { cleanup(); vi.unstubAllGlobals() })

describe('Login', () => {
  it('posts the credentials and refreshes the session', async () => {
    const fetch = vi.fn().mockResolvedValue(Response.json({ username: 'admin' }))
    vi.stubGlobal('fetch',fetch)
    const success = vi.fn()
    render(<Login onSuccess={success} />)
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'local-only' } })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))
    await waitFor(() => expect(success).toHaveBeenCalledOnce())
    expect(fetch).toHaveBeenCalledWith('/admin/api/login',expect.objectContaining({method:'POST',body:'{"username":"admin","password":"local-only"}'}))
  })

  it('displays the API error', async () => {
    vi.stubGlobal('fetch',vi.fn().mockResolvedValue(Response.json({ error: { message: 'Check the admin username and password.' } },{status:401})))
    render(<Login onSuccess={vi.fn()} />)
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'wrong' } })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Check the admin username and password.')
  })
})

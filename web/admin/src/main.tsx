// The embedded bundle shares the public landing map and the authenticated admin routes.
import { QueryClient, QueryClientProvider, useQuery, useQueryClient } from '@tanstack/react-query'
import { createRootRoute, createRoute, createRouter, Link, Outlet, RouterProvider } from '@tanstack/react-router'
import { Activity, ChevronRight, Database, Globe2, KeyRound, LogOut, MapPinned, Monitor, Moon, Server, Shield, Sun } from 'lucide-react'
import { useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { admin, type Health, RequestError, request, useAdmin } from './api'
import { ErrorText } from './common'
import { Coverage } from './coverage'
import { Dashboard } from './dashboard'
import { Datasets } from './datasets'
import { Keys } from './keys'
import { Login } from './login'
import { MapPanel } from './map'
import { AccessPage, System } from './settings'
import './theme.css'

type Theme = 'system' | 'light' | 'dark'
const navigation = [
  { path: '/', name: 'Overview', icon: Activity },
  { path: '/datasets', name: 'Datasets', icon: Database },
  { path: '/coverage', name: 'Coverage', icon: Globe2 },
  { path: '/keys', name: 'API keys', icon: KeyRound },
  { path: '/access', name: 'Access', icon: Shield },
  { path: '/system', name: 'System', icon: Server },
] as const

function ThemeButton() {
  const [theme, setTheme] = useState<Theme>(() => (localStorage.getItem('meridian-theme') as Theme | null) ?? 'system')
  useEffect(() => {
    const media = matchMedia('(prefers-color-scheme: dark)')
    const apply = () => document.documentElement.classList.toggle('dark', theme === 'dark' || theme === 'system' && media.matches)
    apply()
    media.addEventListener('change', apply)
    localStorage.setItem('meridian-theme', theme)
    return () => media.removeEventListener('change', apply)
  }, [theme])
  const next = { system: 'light', light: 'dark', dark: 'system' } as const
  const Icon = theme === 'system' ? Monitor : theme === 'light' ? Sun : Moon
  return <button aria-label={`Theme: ${theme}. Switch to ${next[theme]}`} title={`Theme: ${theme}`} onClick={() => setTheme(next[theme])}><Icon size={15} /></button>
}

function Footer() {
  const health = useQuery({ queryKey:['health'], queryFn:() => request<Health>('/healthz'), retry:false })
  return <footer><span>© {new Date().getFullYear()} Jeff Clement</span><code>{health.data?.version ?? 'meridian'}</code><a href="/AGENTS.md">API guide <ChevronRight size={12} /></a></footer>
}

function Shell() {
  const session = useAdmin<{ username: string }>('/session')
  const queries = useQueryClient()
  const [logoutError, setLogoutError] = useState<unknown>()
  if (session.isPending) return <main className="login-view"><div className="loading">Connecting to meridian…</div></main>
  if (session.error instanceof RequestError && session.error.status === 401) {
    return <Login onSuccess={() => { void queries.invalidateQueries({ queryKey:['/session'] }) }} />
  }
  if (session.error) return <main className="login-view"><ErrorText error={session.error} /><button onClick={() => void session.refetch()}>Retry</button></main>

  async function logout() {
    try { await admin('/logout','POST'); queries.clear(); await session.refetch() }
    catch (err) { setLogoutError(err) }
  }
  return <div className="shell">
    <header className="topbar"><Link to="/" className="brand"><MapPinned size={18} />meridian</Link>
      <span className="topbar-divider" /><span className="console-label">Operator console</span>
      <div className="topbar-actions"><ThemeButton /><button onClick={() => void logout()} aria-label="Sign out" title="Sign out"><LogOut size={15} /></button></div>
    </header>
    <nav aria-label="Operator navigation" className="sidebar">
      {navigation.map(({path,name,icon: Icon}) => <Link to={path} key={path} activeOptions={{ exact: path === '/' }}>
        <Icon size={16} /><span>{name}</span>
      </Link>)}
    </nav>
    <main className="workspace"><ErrorText error={logoutError} /><Outlet /><Footer /></main>
  </div>
}

function Landing() {
  return <main className="landing">
    <header className="topbar"><a className="brand" href="/"><MapPinned size={18} />meridian</a><div className="topbar-actions"><a href="/AGENTS.md">API guide</a><a href="/admin/">Admin</a><ThemeButton /></div></header>
    <div className="landing-body"><h1>meridian</h1><p>Vector tiles, routing and elevation.</p><MapPanel label="Public map coverage" publicMap /><Footer /></div>
  </main>
}

const root = createRootRoute({ component: Shell, notFoundComponent: () => <section className="empty"><h1>Page not found</h1><Link to="/">Back to overview</Link></section> })
const children = [
  createRoute({ getParentRoute: () => root, path: '/', component: Dashboard }),
  createRoute({ getParentRoute: () => root, path: '/datasets', component: Datasets }),
  createRoute({ getParentRoute: () => root, path: '/coverage', component: Coverage }),
  createRoute({ getParentRoute: () => root, path: '/keys', component: Keys }),
  createRoute({ getParentRoute: () => root, path: '/access', component: AccessPage }),
  createRoute({ getParentRoute: () => root, path: '/system', component: System }),
]
const router = createRouter({ routeTree: root.addChildren(children), basepath: '/admin' })
const client = new QueryClient({ defaultOptions: { queries: { staleTime: 2000 } } })
createRoot(document.getElementById('root')!).render(<QueryClientProvider client={client}>
  {location.pathname.startsWith('/admin') ? <RouterProvider router={router} /> : <Landing />}
</QueryClientProvider>)

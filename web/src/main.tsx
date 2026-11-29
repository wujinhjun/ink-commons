import { useCallback, useEffect, useState } from 'react'
import type { FormEvent } from 'react'
import { createRoot } from 'react-dom/client'
import { useSnapshot } from './api'
import { Board, Drawer } from './board'
import type { Config, Detail, Meta, Overview, Push, Repository, Runtime, Work, Workspaces } from './types'
import { Badge, QueryContent, datetime } from './ui'
import { PushesView, RepositoriesView, RuntimeView, WorkspacesView } from './views'
import './style.css'

const pages = [
  {id: 'board', title: 'Pull requests', nav: 'PR board', icon: 'board'},
  {id: 'repositories', title: 'Repositories & config', nav: 'Repositories', icon: 'repositories'},
  {id: 'workspaces', title: 'Workspaces', nav: 'Workspaces', icon: 'workspaces'},
  {id: 'pushes', title: 'Pushes', nav: 'Pushes', icon: 'pushes'},
  {id: 'runtime', title: 'Runtime & providers', nav: 'Runtime', icon: 'runtime'},
] as const

type Page = typeof pages[number]['id']

const icons: Record<string, string> = {
  board: 'M3 4h18v16H3z M9 4v16 M15 4v16',
  repositories: 'M4 19V5a2 2 0 0 1 2-2h13v16H6a2 2 0 0 0 0 4h13 M8 8h7',
  workspaces: 'M3 5h18v14H3z M3 10h18 M12 10v9',
  pushes: 'M12 20V4 M6 10l6-6 6 6 M4 20h16',
  runtime: 'M2 12h5l3-7 4 14 3-7h5',
  refresh: 'M20 8a8 8 0 1 0 1 7 M20 3v5h-5',
}

function Icon({name}: {name: string}) {
  return <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor"
    strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round"><path d={icons[name]} /></svg>
}

function Brand() {
  return <div className="brand"><span className="brand-mark" aria-hidden="true"><i /><i /><i /></span>
    <strong>Ink Commons</strong></div>
}

function Login({reload}: {reload: () => void}) {
  const [token, setToken] = useState('')
  const [pending, setPending] = useState(false)
  const [error, setError] = useState('')
  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    setPending(true)
    setError('')
    try {
      const response = await fetch('/api/v1/auth/login', {
        method: 'POST',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({token}),
      })
      if (!response.ok) {
        const data = await response.json()
        setError(data.error || 'Sign-in failed.')
        return
      }
      setToken('')
      reload()
    } catch {
      setError('Could not reach the dashboard.')
    } finally {
      setPending(false)
    }
  }
  return <main className="login-layout">
    <section className="login-card">
      <Brand />
      <h1>Sign in to the dashboard</h1>
      <form onSubmit={event => void submit(event)}>
        <label htmlFor="token">Access token</label>
        <input id="token" type="password" autoComplete="current-password" required
          value={token} onChange={event => setToken(event.currentTarget.value)} />
        {error && <p className="notice error" role="alert">{error}</p>}
        <button className="button primary" type="submit" disabled={pending}>{pending ? 'Signing in…' : 'Sign in'}</button>
      </form>
    </section>
  </main>
}

function Dashboard({meta, reload}: {meta: Meta; reload: () => void}) {
  const [page, setPage] = useState<Page>('board')
  const [repo, setRepo] = useState('')
  const [automatic, setAutomatic] = useState(true)
  const [inactive, setInactive] = useState(false)
  const [effective, setEffective] = useState(true)
  const [refresh, setRefresh] = useState(0)
  const [selected, setSelected] = useState<Work | null>(null)
  const [authError, setAuthError] = useState('')
  const refreshNow = useCallback(() => setRefresh(value => value + 1), [])

  useEffect(() => {
    if (!automatic) return
    const ifVisible = () => {
      if (document.visibilityState === 'visible') refreshNow()
    }
    const timer = window.setInterval(ifVisible, 10_000)
    document.addEventListener('visibilitychange', ifVisible)
    return () => {
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', ifVisible)
    }
  }, [automatic, refreshNow])

  const overview = useSnapshot<Overview>('/api/v1/overview', refresh, reload)
  const repositories = useSnapshot<Repository[]>(page === 'repositories' ? '/api/v1/repositories' : null, refresh, reload)
  const workspace = useSnapshot<Workspaces>(page === 'workspaces' ? '/api/v1/workspaces' : null, refresh, reload)
  const pushesPath = '/api/v1/pushes?' + new URLSearchParams({repo}).toString()
  const pushes = useSnapshot<Push[]>(page === 'pushes' ? pushesPath : null, refresh, reload)
  const runtime = useSnapshot<Runtime>(page === 'runtime' ? '/api/v1/runtime' : null, refresh, reload)
  const configPath = '/api/v1/config?' + new URLSearchParams({repo, effective: String(effective)}).toString()
  const configuration = useSnapshot<Config>(page === 'repositories' ? configPath : null, refresh, reload)
  const detailPath = selected
    ? '/api/v1/work/' + selected.repo.split('/').map(encodeURIComponent).join('/') + '/' + selected.number
    : null
  const detail = useSnapshot<Detail>(detailPath, refresh, reload)

  const health = overview.data?.health
  const reachable = overview.reachable ?? meta.daemon_reachable
  const repoOptions = new Set((overview.data?.repositories ?? []).map(item => item.repo))
  overview.data?.work.forEach(work => repoOptions.add(work.repo))
  if (repo) repoOptions.add(repo)
  const title = pages.find(item => item.id === page)?.title

  async function logout() {
    try {
      const response = await fetch('/api/v1/auth/logout', {
        method: 'POST', headers: {'X-CSRF-Token': meta.csrf_token || ''},
      })
      if (response.ok || response.status === 401) reload()
      else setAuthError('Could not sign out.')
    } catch {
      setAuthError('Could not reach the dashboard.')
    }
  }

  return <div className="app">
    <a className="skip" href="#dashboard-content">Skip to content</a>
    <aside className="sidebar">
      <Brand />
      <nav aria-label="Dashboard">
        {pages.map(item => <button key={item.id} aria-current={page === item.id ? 'page' : undefined}
          className={page === item.id ? 'nav-link selected' : 'nav-link'}
          onClick={() => { setPage(item.id); setSelected(null) }}>
          <Icon name={item.icon} /><span>{item.nav}</span>
        </button>)}
      </nav>
      <div className="sidebar-footer">
        <Badge>Read only</Badge>
        <code>{meta.web_version}</code>
        {meta.auth_required && <button className="button quiet" onClick={() => void logout()}>Sign out</button>}
      </div>
    </aside>
    <main className="main" id="dashboard-content">
      <header className="global-bar">
        <div className="global-health">
          <span className={reachable ? 'health healthy' : 'health unhealthy'} role="status">
            <span className="dot" aria-hidden="true" />{overview.loading ? 'Connecting…'
              : reachable && health?.status === 'ok' ? 'Daemon online'
              : reachable ? 'Daemon reachable' : 'Daemon offline'}
          </span>
          {health && <>
            <span className="health-detail"><span>Gate</span> {health.gate}</span>
            <span className="health-detail"><span>Last poll</span> {datetime(health.last_poll)}</span>
            <span className="health-detail"><span>GitHub OK</span> {datetime(health.last_github_ok)}</span>
          </>}
        </div>
        <div className="global-actions">
          <label className="toggle"><input type="checkbox" checked={automatic}
            onChange={event => setAutomatic(event.currentTarget.checked)} /> Auto-refresh</label>
          <button className="button" onClick={refreshNow}><Icon name="refresh" />Refresh</button>
        </div>
      </header>
      <div className="content">
        <div className="page-heading">
          <h1>{title}</h1>
          <div className="repository-filter">
            <label htmlFor="repo-filter">Repository</label>
            <select id="repo-filter" value={repo} onChange={event => setRepo(event.currentTarget.value)}>
              <option value="">All repositories</option>
              {[...repoOptions].sort().map(name => <option key={name} value={name}>{name}</option>)}
            </select>
          </div>
        </div>
        {authError && <p className="notice error" role="alert">{authError}</p>}
        {!reachable && !overview.loading && <p className="notice error" role="status">
          Ink daemon is offline or unreachable. Dashboard data will return when it reconnects.
        </p>}
        {(overview.data?.unavailable?.length ?? 0) > 0 && <p className="notice error" role="status">
          Could not load {overview.data?.unavailable?.join(', ')}.
        </p>}
        {page === 'board' && (reachable || overview.loading) && <QueryContent query={overview}>{data =>
          !data.unavailable?.includes('work') && <Board work={data.work.filter(item => !repo || item.repo === repo)}
            inactive={inactive} setInactive={setInactive} open={setSelected} />
        }</QueryContent>}
        {page === 'repositories' && <RepositoriesView
          repositories={{...repositories, data: repositories.data?.filter(item => !repo || item.repo === repo)}}
          configuration={configuration} effective={effective} setEffective={setEffective} />}
        {page === 'workspaces' && <WorkspacesView query={workspace} repo={repo} />}
        {page === 'pushes' && <PushesView query={pushes} />}
        {page === 'runtime' && <RuntimeView query={runtime} meta={meta} unauthorized={reload} />}
      </div>
    </main>
    {selected && <Drawer selected={selected} query={detail} close={() => setSelected(null)} />}
  </div>
}

function App() {
  const [version, setVersion] = useState(0)
  const [meta, setMeta] = useState<Meta | null>(null)
  const [error, setError] = useState('')
  const reload = useCallback(() => setVersion(value => value + 1), [])
  useEffect(() => {
    const controller = new AbortController()
    async function load() {
      try {
        const response = await fetch('/api/v1/meta', {signal: controller.signal})
        if (!response.ok) throw new Error()
        const value = await response.json() as Meta
        if (controller.signal.aborted) return
        setMeta(value)
        setError('')
      } catch {
        if (!controller.signal.aborted) setError('Could not load the dashboard.')
      }
    }
    void load()
    return () => controller.abort()
  }, [version, reload])

  if (error || !meta) return <main className="login-layout">
    <div className="login-card">
      <Brand />
      <p role="status">{error || 'Connecting…'}</p>
      {error && <button className="button primary" onClick={reload}>Try again</button>}
    </div>
  </main>
  return meta.authenticated ? <Dashboard meta={meta} reload={reload} /> : <Login reload={reload} />
}

const root = document.getElementById('root')
if (root) createRoot(root).render(<App />)

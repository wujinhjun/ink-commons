import { useCallback, useEffect, useState } from 'react'
import type { FormEvent } from 'react'
import { createRoot } from 'react-dom/client'
import { postSameOrigin, useSnapshot } from './api'
import { Board, Drawer } from './board'
import type { Config, Detail, Meta, Overview, Push, Repository, Runtime, Work, Workspaces } from './types'
import { Badge, QueryContent, datetime, label } from './ui'
import { PushesView, RepositoriesView, RuntimeView, WorkspacesView } from './views'
import './style.css'

const pages = [
  {id: 'board', title: 'PR 看板', nav: 'PR 看板', icon: 'board'},
  {id: 'repositories', title: '仓库与配置', nav: '仓库与配置', icon: 'repositories'},
  {id: 'workspaces', title: '工作区池', nav: '工作区池', icon: 'workspaces'},
  {id: 'pushes', title: 'Push 来源记录', nav: 'Push 记录', icon: 'pushes'},
  {id: 'runtime', title: '运行态与执行端', nav: '运行态', icon: 'runtime'},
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

const sectionNames: Record<string, string> = {
  health: '健康状态',
  work: 'PR 工作项',
  repositories: '仓库列表',
}

function Icon({name}: {name: string}) {
  return <svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor"
    strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round"><path d={icons[name]} /></svg>
}

function Brand() {
  return <div className="brand"><span className="brand-mark" aria-hidden="true"><i /><i /><i /></span>
    <strong>同砚 Ink</strong></div>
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
      const response = await postSameOrigin('/api/v1/auth/login', {
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({token}),
      })
      if (!response.ok) {
        const data = await response.json()
        setError(data.error || '登录失败，请检查访问口令。')
        return
      }
      setToken('')
      reload()
    } catch {
      setError('无法连接到看板服务。')
    } finally {
      setPending(false)
    }
  }
  return <main className="login-layout">
    <section className="login-card">
      <Brand />
      <h1>登录同砚看板</h1>
      <form onSubmit={event => void submit(event)}>
        <label htmlFor="token">访问口令（Access Token）</label>
        <input id="token" type="password" autoComplete="current-password" required
          value={token} onChange={event => setToken(event.currentTarget.value)} />
        {error && <p className="notice error" role="alert">{error}</p>}
        <button className="button primary" type="submit" disabled={pending}>{pending ? '登录中…' : '登录'}</button>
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
      const response = await postSameOrigin('/api/v1/auth/logout', {
        headers: {'X-CSRF-Token': meta.csrf_token || ''},
      })
      if (response.ok || response.status === 401) reload()
      else setAuthError('退出登录失败。')
    } catch {
      setAuthError('无法连接到看板服务。')
    }
  }

  return <div className="app">
    <a className="skip" href="#dashboard-content">跳至正文</a>
    <aside className="sidebar">
      <Brand />
      <nav aria-label="主导航">
        {pages.map(item => <button key={item.id} aria-current={page === item.id ? 'page' : undefined}
          className={page === item.id ? 'nav-link selected' : 'nav-link'}
          onClick={() => { setPage(item.id); setSelected(null) }}>
          <Icon name={item.icon} /><span>{item.nav}</span>
        </button>)}
      </nav>
      <div className="sidebar-footer">
        <Badge>只读模式</Badge>
        <code>{meta.web_version}</code>
        {meta.auth_required && <button className="button quiet" onClick={() => void logout()}>退出</button>}
      </div>
    </aside>
    <main className="main" id="dashboard-content">
      <header className="global-bar">
        <div className="global-health">
          <span className={reachable ? 'health healthy' : 'health unhealthy'} role="status">
            <span className="dot" aria-hidden="true" />{overview.loading ? '连接中…'
              : reachable && health?.status === 'ok' ? '守护进程在线'
              : reachable ? '守护进程可达' : '守护进程离线'}
          </span>
          {health && <>
            <span className="health-detail"><span>轮询门控</span> {label(health.gate)}</span>
            <span className="health-detail"><span>最近轮询</span> {datetime(health.last_poll)}</span>
            <span className="health-detail"><span>GitHub 正常</span> {datetime(health.last_github_ok)}</span>
          </>}
        </div>
        <div className="global-actions">
          <label className="toggle"><input type="checkbox" checked={automatic}
            onChange={event => setAutomatic(event.currentTarget.checked)} /> 自动刷新</label>
          <button className="button" onClick={refreshNow}><Icon name="refresh" />刷新</button>
        </div>
      </header>
      <div className="content">
        <div className="page-heading">
          <h1>{title}</h1>
          <div className="repository-filter">
            <label htmlFor="repo-filter">仓库</label>
            <select id="repo-filter" value={repo} onChange={event => setRepo(event.currentTarget.value)}>
              <option value="">全部仓库</option>
              {[...repoOptions].sort().map(name => <option key={name} value={name}>{name}</option>)}
            </select>
          </div>
        </div>
        {authError && <p className="notice error" role="alert">{authError}</p>}
        {!reachable && !overview.loading && <p className="notice error" role="status">
          Ink 守护进程离线或不可达，恢复连接后看板数据将自动重新加载。
        </p>}
        {(overview.data?.unavailable?.length ?? 0) > 0 && <p className="notice error" role="status">
          以下数据暂不可用：{overview.data?.unavailable?.map(key => sectionNames[key] || key).join('、')}。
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
        if (!controller.signal.aborted) setError('无法加载看板元信息，请确认服务已启动。')
      }
    }
    void load()
    return () => controller.abort()
  }, [version, reload])

  if (error || !meta) return <main className="login-layout">
    <div className="login-card">
      <Brand />
      <p role="status">{error || '连接中…'}</p>
      {error && <button className="button primary" onClick={reload}>重试</button>}
    </div>
  </main>
  return meta.authenticated ? <Dashboard meta={meta} reload={reload} /> : <Login reload={reload} />
}

const root = document.getElementById('root')
if (root) createRoot(root).render(<App />)

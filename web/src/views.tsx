import { useEffect, useState } from 'react'
import { postSameOrigin } from './api'
import type { Query } from './api'
import type { Config, Meta, Push, Repository, Runtime, Workspaces } from './types'
import { Badge, Fields, QueryContent, Table, datetime, empty, label, short } from './ui'

function configValue(value: unknown) {
  if (value === null) return 'Explicitly cleared'
  if (typeof value === 'boolean') return value ? 'Yes' : 'No'
  if (typeof value === 'object') return <pre>{JSON.stringify(value, null, 2)}</pre>
  return value === '' || value === undefined ? empty : String(value)
}

export function RepositoriesView({repositories, configuration, effective, setEffective}: {
  repositories: Query<Repository[]>
  configuration: Query<Config>
  effective: boolean
  setEffective: (value: boolean) => void
}) {
  return <div className="view-stack">
    <section aria-labelledby="repositories-title">
      <div className="section-heading"><h2 id="repositories-title">Registered repositories</h2></div>
      <QueryContent query={repositories}>{repos => <Table name="Registered repositories"
        headers={['Repository', 'Reviewer', 'Developer', 'Task mode', 'Auto-merge']}
        emptyText="No repositories registered for this selection."
        rows={repos.map(repo => ({id: repo.repo, cells: [
          <strong>{repo.repo}</strong>, repo.reviewer_login || empty, repo.human_developer || empty,
          label(repo.task_mode), <Badge tone={repo.auto_merge?.enabled ? 'merge' : 'neutral'}>
            {repo.auto_merge?.enabled ? label(repo.auto_merge.method || 'merge') : 'Disabled'}
          </Badge>,
        ]}))} />}</QueryContent>
    </section>
    <section aria-labelledby="configuration-title">
      <div className="section-heading">
        <h2 id="configuration-title">Configuration</h2>
        <label className="toggle"><input type="checkbox" checked={effective} onChange={e => setEffective(e.currentTarget.checked)} />
          Effective values
        </label>
      </div>
      <QueryContent query={configuration}>{config => <>
        <p className="context-line">{config.repo || 'Global policy'} <span>·</span> Revision {config.revision}</p>
        <Table name="Configuration values" headers={['Setting', 'Value', 'Source']} emptyText="No explicit values for this scope."
          rows={Object.keys(config.values).sort().map(key => ({id: key, cells: [
            <code>{key}</code>,
            configValue(config.values[key]),
            label(config.sources[key] || (config.effective ? undefined : (config.repo ? 'repository' : 'global'))),
          ]}))} />
      </>}</QueryContent>
    </section>
  </div>
}

export function WorkspacesView({query, repo}: {query: Query<Workspaces>; repo: string}) {
  return <QueryContent query={query}>{data => <>
    <div className="section-heading"><h2>Workspace allocations</h2>
      <Badge tone="review">{data.full_slots} Full slots per clone</Badge>
    </div>
    <Table name="Workspace allocations"
      headers={['Allocation', 'Repository', 'Kind', 'State', 'Branch / ref', 'Head', 'Task', 'Provider']}
      emptyText="No workspace allocations for this selection."
      rows={data.allocations.filter(item => !repo || item.repository === repo).map(item => ({
        id: item.id,
        cells: [
          <code title={item.id}>{short(item.id)}</code>, item.repository || empty, label(item.kind),
          <Badge tone={item.state === 'active' ? 'merge' : 'neutral'}>{label(item.state)}</Badge>,
          <code>{item.branch || item.ref || empty}</code>, <code title={item.head}>{short(item.head)}</code>,
          <code>{item.task_id || empty}</code>, item.provider || empty,
        ],
      }))} />
  </>}</QueryContent>
}

export function PushesView({query}: {query: Query<Push[]>}) {
  return <QueryContent query={query}>{pushes => <>
    <div className="section-heading"><h2>Push observations</h2><Badge>Last 7 days</Badge></div>
    <Table name="Push observations" headers={['Repository', 'Ref', 'Head', 'Observed', 'Provider']}
      emptyText="No push observations for this selection."
      rows={pushes.map((push, index) => ({
        id: `${push.repo}-${push.sha}-${push.at}-${index}`,
        cells: [push.repo, <code>{push.ref}</code>, <code title={push.sha}>{short(push.sha)}</code>,
          datetime(push.at), push.provider || empty],
      }))} />
  </>}</QueryContent>
}

export function RuntimeView({query, meta, unauthorized}: {query: Query<Runtime>; meta: Meta; unauthorized: () => void}) {
  const [check, setCheck] = useState<{running: boolean; outcome?: string; failed?: boolean}>({running: false})
  const [controller, setController] = useState<AbortController | null>(null)
  useEffect(() => () => controller?.abort(), [controller])
  async function runCheck() {
    const request = new AbortController()
    setController(request)
    setCheck({running: true})
    try {
      const response = await postSameOrigin('/api/v1/self-check', {
        headers: {'X-Ink-Self-Check': '1'}, signal: request.signal,
      })
      if (response.status === 401) {
        unauthorized()
        return
      }
      const body = await response.json()
      if (request.signal.aborted) return
      const passed = response.ok && body.data?.status === 'ok'
      setCheck({running: false, failed: !passed, outcome: passed
        ? 'Self-check passed. The daemon verified GitHub read access.'
        : body.error || 'Self-check could not confirm GitHub read access.'})
    } catch {
      if (!request.signal.aborted) setCheck({running: false, failed: true, outcome: 'Could not reach the dashboard.'})
    }
  }
  return <div className="view-stack">
    <QueryContent query={query}>{runtime => <>
      <section className="detail-section runtime-details">
        <h2>Daemon & web</h2>
        <Fields rows={[
          ['Daemon version', runtime.version], ['Daemon revision', <code>{runtime.revision}</code>],
          ['Web version', meta.web_version], ['Web revision', <code>{meta.web_revision}</code>],
          ['Poll interval', `${runtime.poll_seconds}s`], ['Poll gate', runtime.poll_gate_open ? 'Open' : 'Closed'],
          ['Config-only', runtime.config_only ? 'Yes' : 'No'], ['Full slots per clone', runtime.workspace_full_slots],
          ['Delivering now', runtime.delivering_count],
        ]} />
      </section>
      <section aria-labelledby="providers-title">
        <div className="section-heading"><h2 id="providers-title">Providers</h2></div>
        <Table name="Execution providers" headers={['Provider', 'Capabilities', 'Managed', 'Requires ACK']}
          emptyText="No providers loaded."
          rows={(runtime.providers || []).map(provider => ({id: provider.name, cells: [
            <strong>{provider.name}</strong>,
            <div className="work-tags">{(provider.capabilities || []).map(capability => <Badge key={capability}>{label(capability)}</Badge>)}</div>,
            provider.managed ? 'Yes' : 'No', provider.require_ack ? 'Yes' : 'No',
          ]}))} />
      </section>
    </>}</QueryContent>
    <section aria-labelledby="self-check-title">
      <div className="section-heading"><h2 id="self-check-title">Daemon self-check</h2>
        <button className="button primary" onClick={() => void runCheck()} disabled={check.running}>
          {check.running ? 'Checking…' : 'Run self-check'}
        </button>
      </div>
      {check.outcome && <p className={check.failed ? 'notice error' : 'notice success'} role="status">{check.outcome}</p>}
    </section>
  </div>
}

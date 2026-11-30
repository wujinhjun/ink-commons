import { useEffect, useState } from 'react'
import { postSameOrigin } from './api'
import type { Query } from './api'
import type { Config, Meta, Push, Repository, Runtime, Workspaces } from './types'
import { Badge, Fields, QueryContent, Table, datetime, empty, label, short } from './ui'

export const configDescriptions: Record<string, {name: string; description: string}> = {
  auto_merge: {
    name: '自动合入策略',
    description: '控制 PR 获批后是否自动合入，以及合入方式（merge / squash / rebase）与身份策略。',
  },
  'execution.ack_seconds': {
    name: '启动确认超时（秒）',
    description: '受管执行端派发任务后，等待上报 running 启动回执的最长等待时间。',
  },
  'execution.backoff_seconds': {
    name: '失败重试间隔（秒）',
    description: '任务派发或执行失败后，进入下一次重试前的退避等待时长。',
  },
  'execution.execution_seconds': {
    name: '单次执行总超时（秒）',
    description: '单轮执行或协作交接允许的最长耗时，超时将触发异常或逾期告警。',
  },
  'execution.heartbeat_seconds': {
    name: '心跳超时（秒）',
    description: '受管执行端连续未刷新运行状态的最长容忍时间。',
  },
  'execution.max_attempts': {
    name: '最大重试次数',
    description: '同一任务自动重派/重试的次数上限，耗尽后停止自动重试并触发告警。',
  },
  'execution.result_seconds': {
    name: '业务结果等待超时（秒）',
    description: '执行端运行结束后，等待 GitHub 出现正式 review 或新 SHA 的宽限时间。',
  },
  human_developer: {
    name: '默认人类开发者',
    description: '未匹配到 Agent 执行路由时，用于指派人工开发责任人的 GitHub 登录名。',
  },
  post_approval: {
    name: '批准后钩子',
    description: 'PR 获批后异步执行的本地验证或通知命令配置（含超时时间，看板隐藏命令明细）。',
  },
  review: {
    name: '审查协作策略',
    description: '控制同频道审查（require_same_channel）、复用开发线程及审查上下文读取开关。',
  },
  reviewer_command: {
    name: '审查身份凭据命令',
    description: '审查者提交 GitHub review 时使用的本地身份命令（脱敏仅展示是否已配置）。',
  },
  reviewer_login: {
    name: '指定审查者账号',
    description: 'GitHub 登录名；仅该账号对当前 head SHA 提交的正式 review 会推进业务阶段。',
  },
  reviewer_route: {
    name: '审查者执行路由',
    description: '审查任务派发目标（provider / target 及会话分配父频道），空值表示人工审查。',
  },
  task_blocked: {
    name: '任务阻塞通知',
    description: '协作任务主动上报 blocked 时的阻塞通知配置与投递目标。',
  },
  task_mode: {
    name: '任务协作模式',
    description: 'cooperative 为主动 claim/submit 协作交接；legacy 为直接派发或受管执行。',
  },
}

function configValue(value: unknown) {
  if (value === null) return '显式清空（不继承）'
  if (typeof value === 'boolean') return value ? '是' : '否'
  if (typeof value === 'object') return <pre>{JSON.stringify(value, null, 2)}</pre>
  if (typeof value === 'string' && (value === 'cooperative' || value === 'legacy')) return `${label(value)}（${value}）`
  return value === '' || value === undefined ? empty : String(value)
}

function configKeyCell(key: string) {
  const info = configDescriptions[key]
  return <div className="setting-key">
    <div className="setting-head">
      <code>{key}</code>
      {info && <span className="setting-name">{info.name}</span>}
    </div>
    {info && <span className="setting-desc">{info.description}</span>}
  </div>
}

export function RepositoriesView({repositories, configuration, effective, setEffective}: {
  repositories: Query<Repository[]>
  configuration: Query<Config>
  effective: boolean
  setEffective: (value: boolean) => void
}) {
  return <div className="view-stack">
    <section aria-labelledby="repositories-title">
      <div className="section-heading"><h2 id="repositories-title">已注册仓库</h2></div>
      <QueryContent query={repositories}>{repos => <Table name="已注册仓库"
        headers={['仓库', '指定审查者', '默认开发者', '任务模式', '自动合入']}
        emptyText="当前筛选下没有已注册仓库。"
        rows={repos.map(repo => ({id: repo.repo, cells: [
          <strong className="repo-name">{repo.repo}</strong>, repo.reviewer_login || empty, repo.human_developer || empty,
          <span className="nowrap">{label(repo.task_mode)}</span>, <Badge tone={repo.auto_merge?.enabled ? 'merge' : 'neutral'}>
            {repo.auto_merge?.enabled ? label(repo.auto_merge.method || 'merge') : '未启用'}
          </Badge>,
        ]}))} />}</QueryContent>
    </section>
    <section aria-labelledby="configuration-title">
      <div className="section-heading">
        <h2 id="configuration-title">策略配置</h2>
        <label className="toggle"><input type="checkbox" checked={effective} onChange={e => setEffective(e.currentTarget.checked)} />
          显示最终生效值
        </label>
      </div>
      <QueryContent query={configuration}>{config => <>
        <p className="context-line">{config.repo || '全局策略'} <span>·</span> 版本 {config.revision}</p>
        <Table name="策略配置明细" headers={['配置项与含义', '当前值', '来源']} emptyText="该作用域下暂无显式配置项。"
          rows={Object.keys(config.values).sort().map(key => ({id: key, cells: [
            configKeyCell(key),
            configValue(config.values[key]),
            <span className="nowrap">{label(config.sources[key] || (config.effective ? undefined : (config.repo ? 'repository' : 'global')))}</span>,
          ]}))} />
      </>}</QueryContent>
    </section>
  </div>
}

export function WorkspacesView({query, repo}: {query: Query<Workspaces>; repo: string}) {
  return <QueryContent query={query}>{data => <>
    <div className="section-heading"><h2>工作区分配记录</h2>
      <Badge tone="review">每个本地仓库上限 {data.full_slots} 个 Full 槽位</Badge>
    </div>
    <Table name="工作区分配记录"
      headers={['分配 ID', '仓库', '类型', '状态', '分支 / Ref', 'Head', '关联任务', '执行端']}
      emptyText="当前筛选下暂无工作区分配记录。"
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
    <div className="section-heading"><h2>Push 来源观测</h2><Badge>最近 7 天</Badge></div>
    <Table name="Push 来源观测" headers={['仓库', '分支 Ref', 'Head SHA', '观测时间', '执行端']}
      emptyText="当前筛选下暂无 Push 来源记录。"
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
        ? '自检通过：守护进程已验证所有已注册仓库的 GitHub 读取权限。'
        : body.error || '自检未通过：无法确认 GitHub 读取权限。'})
    } catch {
      if (!request.signal.aborted) setCheck({running: false, failed: true, outcome: '无法连接到看板服务。'})
    }
  }
  return <div className="view-stack">
    <QueryContent query={query}>{runtime => <>
      <section className="detail-section runtime-details">
        <h2>守护进程与看板运行态</h2>
        <Fields rows={[
          ['守护进程版本', runtime.version], ['守护进程提交', <code>{runtime.revision}</code>],
          ['看板版本', meta.web_version], ['看板提交', <code>{meta.web_revision}</code>],
          ['轮询间隔', `${runtime.poll_seconds} 秒`], ['轮询门控', runtime.poll_gate_open ? '开启' : '关闭'],
          ['仅配置模式（config-only）', runtime.config_only ? '是' : '否'], ['Full 工作区槽位上限', runtime.workspace_full_slots],
          ['当前正在派发数', runtime.delivering_count],
        ]} />
      </section>
      <section aria-labelledby="providers-title">
        <div className="section-heading"><h2 id="providers-title">已加载执行端（Providers）</h2></div>
        <Table name="已加载执行端" headers={['名称', '支持能力', '受管模式', '通知需 ACK']}
          emptyText="暂未加载任何执行端。"
          rows={(runtime.providers || []).map(provider => ({id: provider.name, cells: [
            <strong>{provider.name}</strong>,
            <div className="work-tags">{(provider.capabilities || []).map(capability => <Badge key={capability}>{label(capability)}</Badge>)}</div>,
            provider.managed ? '是' : '否', provider.require_ack ? '是' : '否',
          ]}))} />
      </section>
    </>}</QueryContent>
    <section aria-labelledby="self-check-title">
      <div className="section-heading"><h2 id="self-check-title">守护进程自检</h2>
        <button className="button primary" onClick={() => void runCheck()} disabled={check.running}>
          {check.running ? '自检中…' : '运行自检'}
        </button>
      </div>
      {check.outcome && <p className={check.failed ? 'notice error' : 'notice success'} role="status">{check.outcome}</p>}
    </section>
  </div>
}

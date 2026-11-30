import type { ReactNode } from 'react'
import type { Query } from './api'
import type { Route } from './types'

export const empty = '—'

const labels: Record<string, string> = {
  // 业务阶段（phase）
  unclaimed: '未关联',
  draft: '草稿',
  review_pending: '待审查',
  changes_requested: '待修改',
  approved: '已批准',
  merged: '已合入',
  closed: '已关闭',

  // 工作流派生状态（workflow.state）
  waiting_human: '等待人工处理',
  waiting_agent: '等待派发 Agent',
  waiting_start: '等待启动回执',
  executing: '执行中',
  execution_unknown: '执行状态未确认',
  waiting_review_result: '等待审查结论',
  waiting_new_sha: '等待新提交',
  waiting_previous_execution: '等待旧执行结束',
  waiting_claim: '等待认领',
  waiting_previous_handoff: '等待旧交接完成',
  waiting_handoff: '处理中（已认领）',
  verifying_handoff: '核验交接中',
  waiting_auto_merge: '等待自动合入',
  needs_attention: '需要关注',

  // 角色与模式
  reviewer: '审查者',
  developer: '开发者',
  cooperative: '协作模式',
  legacy: '传统模式',

  // 派发、交接与执行状态
  manual: '人工处理',
  pending: '等待中',
  accepted: '已受理',
  running: '运行中',
  succeeded: '已成功',
  failed: '失败',
  stopped: '已停止',
  unknown: '状态未知',
  claimed: '已认领',
  submitted: '已提交交接',
  completed: '已完成',
  superseded: '已失效（被取代）',
  blocked: '已阻塞',
  preparing: '准备中',
  prepared: '已就绪',
  waiting: '等待条件',
  sent: '已发送',
  awaiting_ack: '等待确认',
  acknowledged: '已确认',
  unsupported: '不支持',
  observed: '已发现',
  skipped: '已跳过',
  disabled: '未启用',

  // 合入方式与审查结论
  merge: 'Merge 合入',
  squash: 'Squash 合入',
  rebase: 'Rebase 合入',
  dismissed: '已驳回',
  commented: '已评论',

  // 告警码（alert.code）
  handoff_overdue: '交接超时',
  handoff_blocked: '任务上报阻塞',
  task_wake_unresolved: '唤醒失败未解决',
  task_preparation_unknown: '会话准备结果未知',
  auto_merge_unknown: '自动合入结果未确认',
  approval_notification_unresolved: '批准通知未确认',
  merge_notification_unresolved: '合入通知未确认',
  execution_unresolved: '旧执行未确认结束',
  review_preparation_invalid: '审查会话配置无效',
  review_identity_mismatch: '审查身份不匹配',
  review_sha_mismatch: '审查提交到了旧 SHA',
  workflow_result_missing: '执行结束但缺少业务结果',
  attempts_exhausted: '重试次数已耗尽',

  // 时间线事件类型与通知事件
  review: 'GitHub 审查',
  auto_merge: '自动合入',
  notification: '通知回执',
  post_approval: '批准后钩子',
  alert: '系统告警',
  conflict: '合并冲突',
  task: '任务派发',
  attempt: '执行尝试',
  handoff: '协作交接',
  wake: '任务唤醒',
  blocked_notice: '阻塞通知',
  review_approved: '审查已批准通知',
  pr_merged: 'PR 已合入通知',

  // 配置来源
  builtin: '内置默认',
  global: '全局配置',
  repository: '仓库覆盖',
  pr: 'PR 临时覆盖',

  // 工作区类型与状态
  full: 'Full 完整槽位',
  lite: 'Lite 轻量槽位',
  active: '使用中',
  released: '已释放',
  removed: '已移除',

  // Provider 能力
  prepare: '会话准备',
  deliver: '直接派发',
  notify: '消息通知',
  placement: '频道定位',
  conversation_context: '上下文读取',
  status: '状态查询',
  stop: '强制停止',

  // 健康门控
  open: '开启',
}

export function label(value?: string) {
  if (!value) return empty
  const key = value.toLowerCase()
  if (labels[key]) return labels[key]
  const words = key.replaceAll('_', ' ')
  return words[0].toUpperCase() + words.slice(1)
}

export function datetime(value?: string) {
  if (!value || value.startsWith('0001-')) return empty
  const date = new Date(value)
  return Number.isNaN(date.valueOf()) ? empty : date.toLocaleString('zh-CN', {
    month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false,
  })
}

export function short(sha?: string) {
  return sha ? sha.slice(0, 12) : empty
}

export function RouteText({route}: {route?: Route | null}) {
  return route ? <span className="route"><span>{route.provider} / {route.target}</span>
    {route.session_id && <code>{route.session_id}</code>}</span> : empty
}

export function Badge({children, tone = 'neutral'}: {children: ReactNode; tone?: string}) {
  return <span className={`badge tone-${tone}`}>{children}</span>
}

export function QueryContent<T>({query, children}: {query: Query<T>; children: (data: T) => ReactNode}) {
  if (query.loading) return <p className="notice" role="status">加载中…</p>
  if (query.error) return <p className="notice error" role="status">{query.error}</p>
  return query.data === undefined ? null : children(query.data)
}

export function Fields({rows}: {rows: [string, ReactNode][]}) {
  return <dl className="fields">{rows.map(([name, value]) => <div key={name}>
    <dt>{name}</dt><dd>{value ?? empty}</dd>
  </div>)}</dl>
}

export function Table({headers, rows, emptyText, name}: {
  headers: string[]
  rows: {id: string; cells: ReactNode[]}[]
  emptyText: string
  name: string
}) {
  if (!rows.length) return <p className="notice">{emptyText}</p>
  return <div className="table-scroll" tabIndex={0} aria-label={name}>
    <table aria-label={name}>
      <thead><tr>{headers.map(header => <th scope="col" key={header}>{header}</th>)}</tr></thead>
      <tbody>{rows.map(({id, cells}) => <tr key={id}>
        {cells.map((cell, index) => <td key={headers[index]}>{cell}</td>)}
      </tr>)}</tbody>
    </table>
  </div>
}

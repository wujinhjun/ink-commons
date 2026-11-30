import { useEffect, useRef } from 'react'
import type { Query } from './api'
import type { Bucket, Detail, Event, Task, Work } from './types'
import { Badge, Fields, QueryContent, RouteText, datetime, empty, label, short } from './ui'

const buckets: {id: Bucket; title: string}[] = [
  {id: 'attention', title: '需要关注'},
  {id: 'review', title: '审查中'},
  {id: 'dev', title: '开发返工与冲突'},
  {id: 'merge', title: '待合入'},
  {id: 'inactive', title: '非活跃'},
]

function WorkCard({work, open}: {work: Work; open: (work: Work) => void}) {
  return <button className="work-card" onClick={() => open(work)}>
    <span className="work-meta"><code>{work.repo} #{work.number}</code><span aria-hidden="true">↗</span></span>
    <strong>{work.title || `PR #${work.number}`}</strong>
    <span className="work-tags">
      <Badge tone={work.bucket}>{label(work.phase)}</Badge>
      {work.conflict && <Badge tone="dev">合并冲突</Badge>}
      {work.alert_codes.map(code => <Badge tone="attention" key={code}>{label(code)}</Badge>)}
    </span>
    <span className="work-time">{datetime(work.activity_at)}</span>
  </button>
}

export function Board({work, inactive, setInactive, open}: {
  work: Work[]
  inactive: boolean
  setInactive: (value: boolean) => void
  open: (work: Work) => void
}) {
  const grouped = Object.fromEntries(
    buckets.map(({id}) => [id, work.filter(item => item.bucket === id)]),
  ) as Record<Bucket, Work[]>
  return <>
    <div className="metrics" aria-label="PR 状态计数">
      {buckets.map(bucket => <button key={bucket.id}
        className={`metric tone-${bucket.id}`}
        aria-pressed={bucket.id === 'inactive' ? inactive : !inactive}
        onClick={() => {
          setInactive(bucket.id === 'inactive')
          if (bucket.id !== 'inactive' && !inactive) document.getElementById(`lane-${bucket.id}`)?.scrollIntoView({block: 'nearest'})
        }}>
        <span>{bucket.title}</span><strong>{grouped[bucket.id].length}</strong>
      </button>)}
    </div>
    <div className="section-heading"><h2>{inactive ? '非活跃 PR' : '活跃 PR'}</h2>
      <button className="button quiet" onClick={() => setInactive(!inactive)}>
        {inactive ? '查看活跃 PR' : '查看非活跃 PR'}
      </button>
    </div>
    <div className={inactive ? 'lanes inactive-lanes' : 'lanes'}>
      {buckets.filter(({id}) => inactive ? id === 'inactive' : id !== 'inactive').map(bucket =>
        <section className={`lane tone-${bucket.id}`} key={bucket.id} id={`lane-${bucket.id}`} aria-label={bucket.title}>
          <div className="lane-heading"><span className="dot" aria-hidden="true" />
            <h3>{bucket.title}</h3><span className="lane-count">{grouped[bucket.id].length}</span>
          </div>
          <div className="lane-items">
            {grouped[bucket.id].map(item => <WorkCard key={`${item.repo}#${item.number}`} work={item} open={open} />)}
            {!grouped[bucket.id].length && <p className="lane-empty">暂无 PR</p>}
          </div>
        </section>,
      )}
    </div>
  </>
}

function TaskPanel({task}: {task: Task}) {
  return <section className="detail-section">
    <h3>当前任务</h3>
    <Fields rows={[
      ['负责角色', label(task.role)],
      ['任务 ID', task.task_id && <code>{task.task_id}</code>],
      ['派发状态', label(task.delivery)],
      ['派发次数', task.attempts],
      ['交接状态', label(task.handoff_state)],
      ['认领时间', datetime(task.claimed_at)],
      ['提交交接时间', datetime(task.submitted_at)],
      ['完成时间', datetime(task.finished_at)],
      ['核验说明', task.verification],
      ['下次重试', datetime(task.retry_at)],
      ['唤醒次数', task.wake?.attempts],
      ['会话准备', task.wake?.preparation && `${label(task.wake.preparation)} · 已尝试 ${task.wake.preparation_attempts} 次`],
      ['恢复尝试', task.wake?.recovery_attempts],
      ['唤醒受理时间', datetime(task.wake?.accepted_at)],
      ['下次唤醒重试', datetime(task.wake?.retry_at)],
      ['唤醒目标', <RouteText route={task.wake?.route} />],
      ['诊断摘要', [
        task.has_error && '存在任务错误',
        task.wake?.has_error && '存在唤醒或会话分配错误',
        task.attempts_exhausted && '重试次数已耗尽',
        task.preparation_invalid && '会话准备配置无效',
      ].filter(Boolean).join(' · ') || empty],
    ]} />
  </section>
}

function EventRow({event}: {event: Event}) {
  const extra = [
    event.actor,
    event.event && label(event.event),
    event.review_id && `Review #${event.review_id}`,
    event.method && label(event.method),
    event.merge_sha && `合入提交 ${short(event.merge_sha)}`,
    event.attempts && `尝试 ${event.attempts} 次`,
    event.require_ack && '需确认回执',
    event.has_error && '记录到错误',
    datetime(event.retry_at) !== empty && `重试 ${datetime(event.retry_at)}`,
  ].filter(Boolean)
  return <li className="event">
    <time>{datetime(event.at)}</time>
    <div><strong>{event.role && `${label(event.role)} · `}{label(event.kind)}</strong>
      <p>{label(event.state)}{event.kind === 'alert' && (event.active ? ' · 活跃' : ' · 已解除')}</p>
      {!!extra.length && <small>{extra.join(' · ')}</small>}
    </div>
  </li>
}

export function Drawer({selected, query, close}: {selected: Work; query: Query<Detail>; close: () => void}) {
  const dialog = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const node = dialog.current
    node?.showModal()
    return () => { node?.close() }
  }, [])
  const repo = selected.repo.split('/').map(encodeURIComponent).join('/')
  return <dialog ref={dialog} className="drawer" aria-labelledby="detail-title" onCancel={event => {
    event.preventDefault()
    close()
  }} onClick={event => { if (event.target === dialog.current) close() }}>
    <div className="drawer-inner">
      <header className="drawer-header">
        <div>
          <code>{selected.repo} #{selected.number}</code>
          <h2 id="detail-title">{selected.title || `PR #${selected.number}`}</h2>
        </div>
        <button className="button square" onClick={close} aria-label="关闭 PR 详情">×</button>
      </header>
      <div className="drawer-body">
        <QueryContent query={query}>{detail => <>
          <div className="detail-status">
            <Badge tone={detail.bucket}>{label(detail.phase)}</Badge>
            {detail.conflict && <Badge tone="dev">合并冲突</Badge>}
            <a href={`https://github.com/${repo}/pull/${selected.number}`} target="_blank" rel="noreferrer">在 GitHub 查看 ↗</a>
          </div>
          <Fields rows={[
            ['分支方向', <code>{detail.head_ref || empty} → {detail.base_ref || empty}</code>],
            ['当前 Head', <code title={detail.head_sha}>{short(detail.head_sha)}</code>],
            ['工作流状态', label(detail.workflow)],
            ['任务模式', label(detail.task_mode)],
            ['开发者', detail.developer.github_login || <RouteText route={detail.developer.route} />],
            ['审查者', detail.reviewer.github_login || <RouteText route={detail.reviewer.route} />],
          ]} />
          {detail.alerts?.some(alert => alert.active) && <section className="detail-section">
            <h3>活跃告警</h3>
            <ul className="alerts">{detail.alerts.filter(alert => alert.active).map((alert, index) =>
              <li key={`${alert.code}-${index}`}>{label(alert.code)} <span>{datetime(alert.created_at)}</span></li>
            )}</ul>
          </section>}
          {detail.task && <TaskPanel task={detail.task} />}
          <section className="detail-section">
            <h3>开发 ↔ 审查时间线</h3>
            {detail.rounds.map(round => <section key={round.number} className="timeline-round">
              <header><h4>{round.head_sha ? `第 ${round.number} 轮` : '未关联具体提交'}</h4>{round.head_sha && <code>{short(round.head_sha)}</code>}
                {round.current && <Badge tone="review">当前 Head</Badge>}
              </header>
              {round.events.length ? <ol className="events">{round.events.map((event, index) =>
                <EventRow key={`${event.kind}-${event.at}-${index}`} event={event} />,
              )}</ol> : <p className="muted">该提交暂无事件记录。</p>}
            </section>)}
          </section>
        </>}</QueryContent>
      </div>
    </div>
  </dialog>
}

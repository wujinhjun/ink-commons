import { useEffect, useRef } from 'react'
import type { Query } from './api'
import type { Bucket, Detail, Event, Task, Work } from './types'
import { Badge, Fields, QueryContent, RouteText, datetime, empty, label, short } from './ui'

const buckets: {id: Bucket; title: string}[] = [
  {id: 'attention', title: 'Needs attention'},
  {id: 'review', title: 'In review'},
  {id: 'dev', title: 'Dev rework & conflicts'},
  {id: 'merge', title: 'Ready to merge'},
  {id: 'inactive', title: 'Inactive'},
]

function WorkCard({work, open}: {work: Work; open: (work: Work) => void}) {
  return <button className="work-card" onClick={() => open(work)}>
    <span className="work-meta"><code>{work.repo} #{work.number}</code><span aria-hidden="true">↗</span></span>
    <strong>{work.title || `Pull request #${work.number}`}</strong>
    <span className="work-tags">
      <Badge tone={work.bucket}>{label(work.phase)}</Badge>
      {work.conflict && <Badge tone="dev">Merge conflict</Badge>}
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
    <div className="metrics" aria-label="Pull request counts">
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
    <div className="section-heading"><h2>{inactive ? 'Inactive pull requests' : 'Active pull requests'}</h2>
      <button className="button quiet" onClick={() => setInactive(!inactive)}>
        {inactive ? 'Show active' : 'Show inactive'}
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
            {!grouped[bucket.id].length && <p className="lane-empty">No pull requests</p>}
          </div>
        </section>,
      )}
    </div>
  </>
}

function TaskPanel({task}: {task: Task}) {
  return <section className="detail-section">
    <h3>Current task</h3>
    <Fields rows={[
      ['Role', label(task.role)],
      ['Task ID', task.task_id && <code>{task.task_id}</code>],
      ['Delivery', label(task.delivery)],
      ['Attempts', task.attempts],
      ['Handoff', label(task.handoff_state)],
      ['Claimed', datetime(task.claimed_at)],
      ['Submitted', datetime(task.submitted_at)],
      ['Finished', datetime(task.finished_at)],
      ['Verification', task.verification],
      ['Retry at', datetime(task.retry_at)],
      ['Wake attempts', task.wake?.attempts],
      ['Preparation', task.wake?.preparation && `${label(task.wake.preparation)} · ${task.wake.preparation_attempts} attempts`],
      ['Recovery attempts', task.wake?.recovery_attempts],
      ['Wake accepted', datetime(task.wake?.accepted_at)],
      ['Wake retry', datetime(task.wake?.retry_at)],
      ['Wake destination', <RouteText route={task.wake?.route} />],
      ['Diagnostics', [
        task.has_error && 'Task error recorded',
        task.wake?.has_error && 'Wake or allocation error recorded',
        task.attempts_exhausted && 'Attempts exhausted',
        task.preparation_invalid && 'Invalid preparation',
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
    event.merge_sha && `Merge ${short(event.merge_sha)}`,
    event.attempts && `Attempts ${event.attempts}`,
    event.require_ack && 'ACK required',
    event.has_error && 'Error recorded',
    datetime(event.retry_at) !== empty && `Retry ${datetime(event.retry_at)}`,
  ].filter(Boolean)
  return <li className="event">
    <time>{datetime(event.at)}</time>
    <div><strong>{event.role && `${label(event.role)} · `}{label(event.kind)}</strong>
      <p>{label(event.state)}{event.kind === 'alert' && (event.active ? ' · Active' : ' · Resolved')}</p>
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
          <h2 id="detail-title">{selected.title || `Pull request #${selected.number}`}</h2>
        </div>
        <button className="button square" onClick={close} aria-label="Close pull request details">×</button>
      </header>
      <div className="drawer-body">
        <QueryContent query={query}>{detail => <>
          <div className="detail-status">
            <Badge tone={detail.bucket}>{label(detail.phase)}</Badge>
            {detail.conflict && <Badge tone="dev">Merge conflict</Badge>}
            <a href={`https://github.com/${repo}/pull/${selected.number}`} target="_blank" rel="noreferrer">Open on GitHub ↗</a>
          </div>
          <Fields rows={[
            ['Branches', <code>{detail.head_ref || empty} → {detail.base_ref || empty}</code>],
            ['Head', <code title={detail.head_sha}>{short(detail.head_sha)}</code>],
            ['Workflow', label(detail.workflow)],
            ['Task mode', label(detail.task_mode)],
            ['Developer', detail.developer.github_login || <RouteText route={detail.developer.route} />],
            ['Reviewer', detail.reviewer.github_login || <RouteText route={detail.reviewer.route} />],
          ]} />
          {detail.alerts?.some(alert => alert.active) && <section className="detail-section">
            <h3>Active alerts</h3>
            <ul className="alerts">{detail.alerts.filter(alert => alert.active).map((alert, index) =>
              <li key={`${alert.code}-${index}`}>{label(alert.code)} <span>{datetime(alert.created_at)}</span></li>
            )}</ul>
          </section>}
          {detail.task && <TaskPanel task={detail.task} />}
          <section className="detail-section">
            <h3>Dev ↔ Review timeline</h3>
            {detail.rounds.map(round => <section key={round.number} className="timeline-round">
              <header><h4>{round.head_sha ? `Round ${round.number}` : 'Unknown head'}</h4>{round.head_sha && <code>{short(round.head_sha)}</code>}
                {round.current && <Badge tone="review">Current head</Badge>}
              </header>
              {round.events.length ? <ol className="events">{round.events.map((event, index) =>
                <EventRow key={`${event.kind}-${event.at}-${index}`} event={event} />,
              )}</ol> : <p className="muted">No activity recorded for this head.</p>}
            </section>)}
          </section>
        </>}</QueryContent>
      </div>
    </div>
  </dialog>
}

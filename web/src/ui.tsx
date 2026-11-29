import type { ReactNode } from 'react'
import type { Query } from './api'
import type { Route } from './types'

export const empty = '—'

export function label(value?: string) {
  if (!value) return empty
  const words = value.toLowerCase().replaceAll('_', ' ')
  return words[0].toUpperCase() + words.slice(1)
}

export function datetime(value?: string) {
  if (!value || value.startsWith('0001-')) return empty
  const date = new Date(value)
  return Number.isNaN(date.valueOf()) ? empty : date.toLocaleString(undefined, {
    month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit',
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
  if (query.loading) return <p className="notice" role="status">Loading…</p>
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

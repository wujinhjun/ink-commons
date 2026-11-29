import { useEffect, useRef, useState } from 'react'
import type { Envelope } from './types'

export function postSameOrigin(path: string, options: Omit<RequestInit, 'method' | 'mode' | 'referrerPolicy'>) {
  // WebKit can omit the Origin header on POST under the page's no-referrer policy.
  return fetch(path, {...options, method: 'POST', mode: 'same-origin', referrerPolicy: 'same-origin'})
}

type Snapshot<T> = { path: string; etag: string | null; value: Envelope<T> }

export type Query<T> = {data?: T; error?: string; reachable?: boolean; loading: boolean}

export function useSnapshot<T>(path: string | null, refresh: number, unauthorized: () => void): Query<T> {
  const saved = useRef<Snapshot<T> | null>(null)
  const [result, setResult] = useState<{path: string; query: Query<T>} | null>(null)

  useEffect(() => {
    if (!path) return
    const controller = new AbortController()
    const previous = saved.current?.path === path ? saved.current : null
    const load = async () => {
      try {
        const headers = new Headers()
        if (previous?.etag) headers.set('If-None-Match', previous.etag)
        const response = await fetch(path, {headers, signal: controller.signal})
        if (response.status === 401) {
          unauthorized()
          return
        }
        const value = response.status === 304 && previous
          ? previous.value
          : await response.json() as Envelope<T>
        if (controller.signal.aborted) return
        if (response.ok) {
          saved.current = {path, etag: response.headers.get('ETag'), value}
        }
        setResult({path, query: {
          data: value.data,
          error: value.error,
          reachable: value.daemon_reachable,
          loading: false,
        }})
      } catch {
        if (!controller.signal.aborted) {
          setResult({path, query: {error: 'Could not reach the dashboard.', reachable: false, loading: false}})
        }
      }
    }
    void load()
    return () => controller.abort()
  }, [path, refresh, unauthorized])

  return path && result?.path === path ? result.query : {loading: path !== null}
}

export type Meta = {
  writable: boolean
  auth_required: boolean
  authenticated: boolean
  daemon_reachable: boolean
  web_version: string
  web_revision: string
  csrf_token?: string
}

export type Envelope<T> = {
  daemon_reachable: boolean
  data?: T
  error?: string
}

export type Health = {
  status: string
  gate: string
  last_poll: string
  last_github_ok: string
}

export type Runtime = {
  version: string
  revision: string
  poll_seconds: number
  config_only: boolean
  poll_gate_open: boolean
  workspace_full_slots: number
  delivering_count: number
  providers: {name: string; capabilities: string[]; managed: boolean; require_ack: boolean}[]
}

export type Repository = {
  repo: string
  reviewer_login: string
  human_developer?: string
  task_mode?: string
  auto_merge?: {enabled: boolean; method?: string}
}

export type Bucket = 'attention' | 'review' | 'dev' | 'merge' | 'inactive'

export type Work = {
  repo: string
  number: number
  title: string
  phase: string
  workflow: string
  bucket: Bucket
  activity_at?: string
  alert_codes: string[]
  conflict: boolean
}

export type Overview = {
  health: Health | null
  runtime: Runtime | null
  work: Work[]
  counts: Record<Bucket, number>
  repositories: Repository[]
  unavailable?: string[]
}

export type Route = {provider: string; target: string; session_id?: string}
export type Assignee = {github_login: string; route?: Route}

export type Task = {
  task_id?: string
  role: string
  sha: string
  delivery: string
  attempts: number
  retry_at?: string
  has_error: boolean
  attempts_exhausted?: boolean
  preparation_invalid?: boolean
  handoff_state?: string
  verification?: string
  claimed_at?: string
  submitted_at?: string
  finished_at?: string
  wake?: {
    preparation?: string
    preparation_attempts: number
    recovery_attempts: number
    attempts: number
    accepted_at?: string
    retry_at?: string
    has_error: boolean
    route?: Route
  }
}

export type Event = {
  at: string
  kind: string
  state: string
  role?: string
  actor?: string
  task_id?: string
  review_id?: number
  method?: string
  merge_sha?: string
  event?: string
  attempts?: number
  retry_at?: string
  require_ack?: boolean
  has_error?: boolean
  active?: boolean
}

export type Detail = Work & {
  head_sha: string
  head_ref: string
  base_ref: string
  task_mode: string
  developer: Assignee
  reviewer: Assignee
  task?: Task
  rounds: {number: number; head_sha?: string; current: boolean; events: Event[]}[]
  alerts: {code: string; active: boolean; created_at: string}[] | null
}

export type Config = {
  repo?: string
  effective: boolean
  values: Record<string, unknown>
  sources: Record<string, string>
  revision: number
}

export type Workspaces = {
  full_slots: number
  allocations: {
    id: string
    repository?: string
    kind: string
    state: string
    ref?: string
    branch?: string
    head: string
    task_id?: string
    provider?: string
  }[]
}

export type Push = {repo: string; ref: string; sha: string; at: string; provider?: string}

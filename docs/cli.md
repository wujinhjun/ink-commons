# Ink CLI reference

Run `ink --help` or append `--help` to any command for its flags. Use double-dash flags. Flags can appear before or after positional arguments. Quote work references such as `'owner/repo#42'` in shell commands.

`--data DIR` is a persistent flag. It selects the state directory and Unix socket for local operations. Without it, Ink uses `INK_DATA_DIR`, then `${XDG_STATE_HOME:-$HOME/.local/state}/ink-commons`. Local daemon commands run as the UID that owns the private socket.

Use `--json` for automation. Success writes one JSON document to stdout. Errors exit nonzero and write an object with an `error` string to stderr. Tooling should use the exit code and named JSON fields. Work, repository, task, notification, workspace, and configuration commands return the corresponding local API object or array. Task, notification, context, and config export also use JSON by default. API results can contain private operational data, including routes, worktree paths and conversation history.

## Work items

Work commands accept a GitHub PR URL or an `OWNER/REPO#NUMBER` reference. For registered repositories, `ink review` and `ink work link` fetch a missing PR directly from GitHub. `ink work show` reads the local snapshot.

```sh
ink work list --json
ink work show 'owner/repo#42'
ink work link 'owner/repo#42' --human --github-login developer
ink work link 'owner/repo#43' --github-login developer-bot \
  --provider dev --target dev-project --session dev-session
ink work assign 'owner/repo#42' --role reviewer --github-login reviewer-bot \
  --provider reviews --target review-project --session review-session
ink work assign 'owner/repo#42' --role developer --human --github-login new-developer
ink review 'owner/repo#42'
ink review 'owner/repo#42' --human --github-login human-reviewer
ink work retry 'owner/repo#42'
ink work confirm-stopped 'owner/repo#42' --task TASK_ID --attempt ATTEMPT_ID \
  --stopped --reason 'Verified the executor and delayed delivery have stopped'
```

- `list` and `show` read the stored GitHub snapshot and workflow state. JSON includes the task and attempt details needed for follow-up.
- `link` records the developer's origin. For an agent, supply all of `--provider`, `--target` and `--session` together. With none of those flags, Ink reads `INK_PROVIDER`, `INK_TARGET` and `INK_SESSION`. Repeating the same link preserves the active task. Use `assign --role developer` to update the developer.
- `assign` replaces the full assignment for the role. Agent assignments require explicit `--provider` and `--target`. Use `--session` to bind an existing session or `--parent` to specify a parent for allocation. Reviewers also require `--github-login`.
- Repeating the same reviewer assignment without `--parent` preserves its bound session and task. When allocating a session for the configured reviewer on its configured provider and target, omitting `--parent` uses the effective `reviewer_route.parent`. Pass a different `--parent` to move the review to another channel.
- Human assignments require `--human` and `--github-login`. Use route flags and `--github-command` only for agent assignments.
- `retry` resets a retryable legacy task after earlier executions are settled. Cooperative tasks use `ink task retry` with the original claim credential.
- `confirm-stopped` records a verified attempt outcome. Confirm the executor has stopped and cannot restart delayed delivery before recording it.

`ink review PR_URL|OWNER/REPO#NUMBER` submits the PR using its existing reviewer override or the repository's `reviewer_login`, `reviewer_command`, and `reviewer_route`. If you supply any reviewer flags (`--human`, `--github-login`, `--github-command`, `--provider`, `--target`, `--session`, `--parent`), follow the same rules as `ink work assign --role reviewer`.

- On an unlinked PR, Ink can record the developer origin from `INK_PROVIDER`, `INK_TARGET`, and `INK_SESSION` when all three are set. For a PR that is already linked, Ink uses the recorded developer.
- To specify the developer explicitly, use `--developer-human --developer-login LOGIN` or provide all of `--developer-provider`, `--developer-target`, and `--developer-session`. Agent developers also accept `--developer-login` and `--developer-command`. An explicit source takes precedence over the environment. If it conflicts with the recorded developer, use `ink work assign --role developer` to make the change.
- If the PR has no recorded developer and you have neither a complete environment route nor an explicit developer, the daemon returns HTTP 409. If no reviewer is available, it returns HTTP 400.

## Repositories and configuration

```sh
ink repo list --json
ink repo add owner/repo --github-login reviewer-bot \
  --provider reviews --target review-project --parent review-channel
ink repo update owner/repo --values '{"reviewer_login":"new-reviewer","post_approval":null}'
ink config get reviewer_login --repo owner/repo --effective --json
ink config unset post_approval --repo owner/repo
ink repo remove owner/repo --json
```

- `repo add` and `register` share flags and registration semantics. With no repository argument, they read the current checkout's remote. Pass `--remote NAME` to select another remote. Explicit route flags require both `--provider` and `--target`. When supplying `--github-command`, include a route or configure an inherited `reviewer_route`. Human reviewers can register with just `--github-login`.
- `repo update --values JSON` applies an atomic patch of explicit override values. Use dotted names for execution settings, such as `execution.max_attempts`. Use `config unset` to restore inheritance for a key.
- In text mode, `register`, `repo add`, and `repo update` warn when a cooperative repository lacks a reviewer route or the route lacks placement. Set `--parent` to allocate a new session or `--session` to reuse an existing one. A policy that reuses the development thread or requires the same channel can supply placement.
- `repo remove` deletes registration and queued push provenance, retires unstarted tasks, and keeps work history and receipts readable. A conflict provides the reason to settle before retrying. See [repository removal](configuration.md#仓库注销) for the safety conditions.
- `config get|set|unset|list` require either `--global` or `--repo OWNER/REPO`. `get` and `list` support `--effective` and, for PR assignments, `--pr NUMBER`. `config export` returns explicit global and repository policy from a single SQLite snapshot.

## Health, state, and setup

| Command | Operation |
| --- | --- |
| `ink doctor [--config FILE] [--checkout DIR]` | Reports `state`, `config`, `healthz`, `self_check`, and `reviewer_route` under `checks`. An explicit `--checkout` adds a `hook` check. An installed hook reports `ok`. A hijacked, missing, or unmanaged hook reports a warning with an install command. Warnings leave the result healthy. A failed check sets JSON `ok` to false and exits nonzero after emitting the report. Config validation uses the local environment and defaults to `config.json` when present. |
| `ink serve [--config FILE] [--config-only] [--poll-gate FILE]` | Runs the daemon. Config-only mode permits selected local operations while the polling gate is closed. With `--poll-gate`, polling waits until the specified file exists. With `--json`, a clean shutdown emits a stopped receipt. Daemon logs go to stderr. |
| `ink state init` | Creates a state database in a fresh directory. |
| `ink state backup --output FILE` | Writes a SQLite snapshot while the daemon is stopped. |
| `ink state export --output FILE` | Writes a JSON ledger snapshot while the daemon is stopped. |
| `ink init [--check] [--skills-dir DIR]` | Installs or verifies the workflow skill for the current user. `skills` is an alias. An explicit `--data DIR` stores the skill bundle under `DIR/skills`. |
| `ink hook install [--checkout DIR] [--json]` | Installs or reattaches the optional pre-push provenance hook. |
| `ink hook status [--checkout DIR] [--repo OWNER/REPO] [--json]` | Reports `installed`, `missing`, `unmanaged`, `hijacked`, or `unknown` when the checkout's origin push URLs do not match `--repo`. JSON also reports the mode and hook paths when available. |
| `ink hook uninstall [--checkout DIR] [--json]` | Removes the Ink hook, restores a backed-up pre-push hook or the original hooks configuration, and removes Ink's dispatcher entries. |
| `ink version` | Prints the commit revision. JSON includes `version` and `revision`. |

Hook installation defaults to the current checkout. With Git's default hooks path, Ink installs directly or backs up an existing pre-push hook as `pre-push.ink-legacy`. With a custom `core.hooksPath` such as Husky's `.husky/_`, Ink installs a shared dispatcher under the Git common directory and forwards hooks to the upstream path. A checkout with a worktree-scoped override gets its own dispatcher and keeps its upstream in worktree config. Relative upstream paths resolve in the worktree running the hook. The upstream pre-push hook gets the original arguments and complete push input first. Its exit status controls whether the push continues, and an Ink registration failure allows the push to continue.

A `hijacked` status means the checkout now uses another hooks path. This can happen when Husky's prepare script runs again. Rerun `ink hook install --checkout DIR` to reattach the dispatcher. When the new path replaces the dispatcher at the same scope, Ink records it as the upstream. Uninstall preserves a replacement hooks path and removes Ink's dispatcher and metadata.

## Agent handoff and workspaces

| Command | Operation |
| --- | --- |
| `ink task claim --task TASK_ID [--claim-file FILE]` | Claims a cooperative task. Agent route flags `--provider`, `--target`, and `--session` must be supplied together. With no identity flags, Ink reads `INK_PROVIDER`, `INK_TARGET`, and `INK_SESSION`. For a human task, use `--github-login LOGIN` as the identity flag. `--replace-route` requires all three route flags. |
| `ink task status --task TASK_ID` | Reads the task, delivery and verification status. |
| `ink task submit --task TASK_ID --handoff --request-id ID [--claim-file FILE]` | Hand off with exactly one of `--new-sha SHA`, `--review-id ID --outcome APPROVED` (or `CHANGES_REQUESTED`), or `--outcome blocked --reason REASON`. |
| `ink task retry --task TASK_ID [--claim-file FILE]` | Retries a blocked cooperative task using the original credential. |
| `ink notification status --event EVENT_ID` | Reads the notification and current merge status. |
| `ink notification ack --event EVENT_ID` | Claims an ACK. Only `first:true` represents a new receipt. |
| `ink context --sha SHA [--before CURSOR] PR_REF` | Reads paginated review context for a PR URL or `OWNER/REPO#NUMBER` when policy and the exact task snapshot permit it. |
| `ink workspace list --repo DIR` | Lists worktrees and daemon allocations for a local checkout. |
| `ink workspace acquire --repo DIR --request-id ID` | Acquires a Full or Lite worktree. See `--kind`, `--ref`, `--branch`, and `--task`. Use `--claim-file` with `--task` to select a custom credential. |
| `ink workspace release --id ID` | Releases a workspace after its safety checks pass. |
| `ink workspace remove --id ID` | Removes an allocation using the existing workspace safety checks. |

See [handoff](handoff.md) for the Agent protocol and [configuration](configuration.md) for policy and rollout details.

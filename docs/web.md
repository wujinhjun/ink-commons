# Ink Commons Dashboard

`ink-web` is an optional read-only dashboard for Linux and macOS. It reads the daemon's private `ink.sock` and serves its embedded frontend from a single binary. The `ink-web_*` release archive contains the dashboard. Building from source requires Go and Node.js 20.19+ or 22.12+ on their supported release lines.

```sh
make build-web
bin/ink-web --data /absolute/path/to/ink-commons
```

Open `http://127.0.0.1:8790`. The data directory follows the CLI precedence: `--data`, `INK_DATA_DIR`, then `${XDG_STATE_HOME:-$HOME/.local/state}/ink-commons`. Run the dashboard as the user that has access to the daemon socket. Core builds and Go tests work without Node.js or the frontend assets.

Set `INK_WEB_TOKEN` in the process environment to require a token login. The dashboard requires a token for non-loopback listen addresses and accepts a custom environment variable name via `--auth-token-env`. For HTTPS termination at a reverse proxy, use `--secure-cookie`. To use a loopback listener through a trusted proxy with a public Host header and no token, set `--trusted-host` to the exact header value and enforce access at the proxy.

The PR board starts with active work. Use **Show inactive** for draft, unclaimed, merged, or closed PRs. The PR drawer groups task, review, and automation events by head revision. The repository filter applies to the board, repository policy, workspaces, and pushes. Refresh runs every ten seconds while the page is visible and can be paused. **Run self-check** in Runtime asks the daemon to verify GitHub read access on demand.

The dashboard displays only whitelisted fields. Workspace rows show allocation IDs and task bindings. Route sessions appear as opaque identifiers that change when the web process restarts. The CLI and daemon logs provide local diagnostic details.

## Daemon observation endpoints

Query these over the private Unix socket, for example with `curl --unix-socket "$INK_DATA_DIR/ink.sock" http://ink/v1/runtime`.

| Endpoint | Data |
| --- | --- |
| `GET /v1/workspaces` | Latest allocation per path, excluding removed paths, and the Full slot limit per clone. The existing `?repo=DIR` variant also inspects the local Git repository. |
| `GET /v1/pushes` | Push observations inside the seven-day matching window, newest first. Use `?repo=owner/repo` to narrow the results. |
| `GET /v1/runtime` | Build version and revision, poll gate and interval, workspace limit, active deliveries, and provider capability flags. |

# Ink Commons Dashboard

`ink-web` is an optional read-only dashboard for Linux and macOS. It reads the daemon's private `ink.sock` and serves its embedded frontend from a single binary. The `ink-web_*` release archive contains the dashboard. Building from source requires Go and Node.js 20.19+ or 22.12+ on their supported release lines.

```sh
make build-web
bin/ink-web --data /absolute/path/to/ink-commons
```

Open `http://127.0.0.1:8790`. The data directory follows the CLI precedence: `--data`, `INK_DATA_DIR`, then `${XDG_STATE_HOME:-$HOME/.local/state}/ink-commons`. Run the dashboard as the user that has access to the daemon socket. Core builds and Go tests work without Node.js or the frontend assets.

When upgrading, update the daemon before `ink-web` so the PR board can request compact work summaries. Older daemons return full Work records, including history. The dashboard reads and summarizes them one at a time, so the combined response can exceed 32 MiB. The work list has a ten-second deadline and accepts up to 10,000 records of at most 4 MiB each. If it exceeds a limit, the overview marks it unavailable and still shows the other data it received.

Set `INK_WEB_TOKEN` in the process environment to require a token login. Use `--auth-token-env NAME` to read the token from a different variable. A non-loopback address requires a token plus a PEM certificate and key. The dashboard serves HTTPS directly and marks session cookies Secure.

```sh
bin/ink-web --listen 0.0.0.0:8790 --tls-cert /path/to/cert.pem --tls-key /path/to/key.pem
```

For HTTPS termination at a reverse proxy such as Tailscale Serve, keep the listener on loopback and use `--secure-cookie`. Set `--trusted-host` to the exact public Host header, including the port if the proxy sends one. If you disable token login, enforce access at the proxy.

The PR board starts with active work. Active alerts stay in **Needs attention** even after a PR is merged or closed. Use **Show inactive** to see draft, unclaimed, merged, or closed PRs without active alerts. The PR drawer groups task, review, and automation events by head revision. Older alerts that lack a recorded association appear under **Unknown head**. The repository filter applies to the board, repository policy, workspaces, and pushes. Refresh runs every ten seconds while the page is visible and can be paused. **Run self-check** in Runtime asks the daemon to verify GitHub read access on demand. The dashboard allows one check at a time and applies a 12-second cooldown.

The dashboard displays only whitelisted fields. Workspace rows show allocation IDs and task bindings. Route sessions appear as opaque identifiers that change when the web process restarts. The CLI and daemon logs provide local diagnostic details.

For a local release snapshot, run `make release-snapshot`. To package prebuilt frontend assets on a machine without Node.js, place them in `web/dist` and run `goreleaser release --snapshot --clean`. Tagged releases build and hash the asset archive in a read-only CI job. The publishing job verifies its SHA-256 before extracting the assets and running GoReleaser.

## Daemon observation endpoints

Query these over the private Unix socket, for example with `curl --unix-socket "$INK_DATA_DIR/ink.sock" http://ink/v1/runtime`.

| Endpoint | Data |
| --- | --- |
| `GET /v1/work?view=summary` | Board fields, active alert codes and last activity. The daemon updates the summary in the same transaction as each work item and backfills it when opening older ledgers. The unfiltered work list and per-PR endpoint return full work records. |
| `GET /v1/workspaces` | Latest allocation per path, excluding removed paths, with the provider name and Full slot limit per clone. Use `?repo=DIR` for local Git and allocation diagnostics. |
| `GET /v1/pushes` | Push observations inside the seven-day matching window, newest first, with provider names. Use `?repo=owner/repo` to narrow the results. |
| `GET /v1/runtime` | Build version and revision, poll gate and interval, workspace limit, active deliveries, and provider capability flags. |

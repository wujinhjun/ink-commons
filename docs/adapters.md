# Configure and run HTTP adapters

Add each adapter to the daemon's static `providers` map. Use its name in a
repository policy, PR assignment or developer session. Multiple named providers
can point to separate processes and use different credentials:

```json
{
  "providers": {
    "webhook": {
      "url": "http://127.0.0.1:8790/v1/execute",
      "token_env": "WEBHOOK_ADAPTER_TOKEN",
      "capabilities": ["prepare", "prepare_stateless", "deliver", "wake", "notify", "blocked_notice"],
      "require_ack": true
    },
    "local-demo": {
      "url": "http://127.0.0.1:8789/v1/execute",
      "capabilities": ["prepare", "deliver"]
    }
  }
}
```

With an active daemon, select a route using the same name:

```sh
ink config set reviewer_route '{"provider":"webhook","target":"reviewer-project"}' --repo owner/repo
ink review --github-login 'reviewer[bot]' --provider webhook --target reviewer-project PR_URL
```

Set `task_mode` to `cooperative` for claim-based workflows. Configure `wake`
on the recipient's provider, or `deliver` for direct execution. Existing
developer sessions used by the Git hook set `INK_PROVIDER`, `INK_TARGET`
and `INK_SESSION`. A runtime that supplies its own environment variable names
can translate them in the launch or hook environment. The claim command in
a wake request carries the route flags explicitly.

## Run the Webhook adapter

Build the standalone process with `make build` on Linux or macOS. Configure
`INK_ADAPTER_TOKEN` for inbound requests and `INK_WEBHOOK_URL` for the receiving
webhook. The endpoint must use loopback HTTP or HTTPS with `INK_WEBHOOK_TOKEN`.
The adapter sends the outbound token as a Bearer token when configured and
rejects redirects.

```sh
bin/ink-adapter-webhook --provider webhook --listen 127.0.0.1:8790
```

The binary defaults to `127.0.0.1:8788`. The service templates use
`127.0.0.1:8790` as shown above. Match `--provider` to the daemon's
provider name and configure its `url` as `http://127.0.0.1:8790/v1/execute`
for this example. Set its `token_env` to the name of a daemon environment
variable with the same value as the adapter's `INK_ADAPTER_TOKEN`. Declare
`["prepare", "prepare_stateless", "wake", "deliver", "notify", "blocked_notice"]` or the subset you
use. Leave `managed` off. Use `require_ack: true` if the notification recipient
will acknowledge events through Ink.

With an empty Reviewer `route.session`, `prepare` returns
`ink-review:<repository>#<pull_number>` without contacting the webhook.
Re-reviews of that PR reuse the same identifier. Declare both `prepare` and
`prepare_stateless` to let cooperative wakes retry temporary preparation failures
within the configured attempt limit. For reviewer routes with neither a session
nor a parent, `ink doctor`, `ink register`, and `ink repo update` check for
both declarations and require that the provider omit `placement` to recognize
parentless preparation. A fixed session can also be
configured directly. Turn off `review.require_same_channel`,
`review.reuse_development_thread` and `review.context.thread_history` for
repositories using this provider.

Each webhook POST carries `X-Ink-Event` and `X-Ink-Delivery`. The event is
`ink-commons:task-wake` for wake, `ink-commons:<role>` for deliver,
`ink-commons:<notification.event>` for notify and `ink-commons:task-blocked`
for blocked notices. The JSON body contains `event`, `operation`,
`route` (`provider`, `target` and `session`), `agent_id` (target),
`external_id` (session), `prompt` and `protocol`. It also includes the
applicable `task`, `notification`, `require_ack` or `reason`. The delivery
key hashes the stable attempt, event or task ID together with the encoded
payload. Changes to the route, prompt or structured fields produce a new key.
A send without a stable ID uses a UUID.

For Craftworks, configure the webhook route with
`type_header: X-Ink-Event` and `dedup_header: X-Ink-Delivery`. An
`external_binding` Trigger can use the `agent_id` and `external_id` fields
to route work to the PR's Reviewer session. The receiver confirms transport
acceptance with HTTP 200 and `{"status":"accepted"}`, or HTTP 200/202 with a
JSON object containing a nonblank string `id`.

### Override the prompt

The adapter renders `Protocol.Instructions` by default. Older senders that
omit `protocol` receive instructions from Ink's shared prompt builder.
Set `--prompt-append` or `INK_WEBHOOK_PROMPT_APPEND` to add text after the
default instructions.

To replace the prompt, pass `--prompt-template /path/to/prompt.tmpl` or set
`INK_WEBHOOK_PROMPT_TEMPLATE` to that path. Flags take precedence over
environment values. The adapter parses the Go `text/template` file at startup
with `missingkey=error`. The template takes precedence over append and can
read `.Event`, `.Operation`, `.Route`, `.Task`, `.Notification`,
`.RequireACK`, `.Reason` and `.Protocol`. Guard optional fields before
reading their members. The original `protocol` remains included in the
webhook payload.

```gotemplate
{{.Protocol.Instructions}}
{{with .Task}}
Apply the review checklist for {{.Repository}} to PR #{{.Number}}.
{{end}}
```

## Implement an adapter

Start with the [standalone HTTP demo](../examples/http-executor/README.md) and
the [wire contract](adapter-http-v1.md). Declare the operations you implement
and choose a unique provider name. Treat preparation, wake, direct execution
and informational notifications as separate operations. Implement the
durability and termination guarantees before enabling managed operation.
The repository's SQLite executor ledger is internal to Ink Commons.

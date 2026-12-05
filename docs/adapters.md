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
webhook. Loopback HTTP may omit outbound authentication. HTTPS requires at
least one of `INK_WEBHOOK_TOKEN` (Bearer token) and `INK_WEBHOOK_SECRET` (HMAC
signing key). Both can be configured together. The adapter rejects redirects
and URLs with query parameters or embedded credentials.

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

With an empty reviewer `route.session`, `prepare` computes the deterministic
PR session identifier `ink-review:<repository>#<pull_number>` locally.
Re-reviews of that PR reuse the same identifier. Declare both `prepare` and
`prepare_stateless` to let cooperative wakes retry temporary preparation failures
within the configured attempt limit. For reviewer routes with neither a session
nor a parent, `ink doctor`, `ink register`, and `ink repo update` check for
both declarations and require that the provider omit `placement` to recognize
parentless preparation. A fixed session can also be
configured directly. Turn off `review.require_same_channel`,
`review.reuse_development_thread` and `review.context.thread_history` for
repositories using this provider.

### Receive Outbound Webhook v1

Outbound Webhook v1 is a breaking change for existing receivers. Read
`route.provider`, `route.target` and `route.session` from the versioned JSON
envelope. Match the operation using `X-Ink-Event` or the identical body
`event`. To acknowledge transport acceptance, return any 2xx status, such as
204 with an empty body. Use `X-Ink-Delivery` to deduplicate retries and see the
[Outbound Webhook v1 contract](adapter-http-v1.md#outbound-webhook-v1) for all
fields, headers and response statuses.

For a signed endpoint, pass the raw POST bytes and request headers to this
Python handler before parsing JSON. The receiver shares the adapter's
`INK_WEBHOOK_SECRET` and accepts timestamps within five minutes.

```python
import hmac
import json
import os
import time


def receive(headers, raw_body, enqueue_once):
    timestamp = headers.get("X-Ink-Timestamp", "")
    if not timestamp.isascii() or not timestamp.isdecimal():
        return 400
    if abs(int(time.time()) - int(timestamp)) > 300:
        return 403
    secret = os.environ["INK_WEBHOOK_SECRET"].encode("utf-8")
    signed_bytes = timestamp.encode("ascii") + b"." + raw_body
    expected = b"sha256=" + hmac.digest(secret, signed_bytes, "sha256").hex().encode("ascii")
    signature = headers.get("X-Ink-Signature-256", "").encode("utf-8")
    if not hmac.compare_digest(expected, signature):
        return 403

    try:
        payload = json.loads(raw_body)
    except (ValueError, UnicodeError):
        return 400
    delivery = headers.get("X-Ink-Delivery")
    if not delivery or not isinstance(payload, dict) or payload.get("version") != 1:
        return 400
    enqueue_once(delivery, payload)  # Persist and deduplicate by delivery ID.
    return 204
```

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
reading their members. Template `.Task` and the outbound `task` omit the same
internal placement and context fields. The webhook payload includes `protocol`.
For deliveries with a history cutoff or context command, the adapter rebuilds
the protocol from the trimmed task before rendering the prompt.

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

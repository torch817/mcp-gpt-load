# mcp-gpt-load

A standalone [Model Context Protocol](https://modelcontextprotocol.io) server for the
GPT Load control API. One Go binary, stdio transport, typed tools, and an explicit
model of what it does *not* know.

* **Unofficial.** This project is not affiliated with, endorsed by or supported by the
  GPT Load authors. It talks to GPT Load only through its public HTTP API.
* **Pinned surface.** The route table is transcribed from GPT Load `v2.0.0-rc.67`
  (commit `92571e687fd7ce31f5f3a7cdb667c26181bc2499`). An upstream version that is not
  in the matrix blocks writes, probes and secret operations; reads stay available.
* **No secrets in model context.** The `AUTH_KEY` is read from an environment variable
  or a `0600` file. Reveal/download operations write to owner-only artifacts that only
  the local CLI can open.
* **No hidden side channels.** No shell, no database access, no service restarts, no
  browser automation, no implicit background jobs. Every network call is a documented
  GPT Load route and is labelled with its effect.

## Status

| Area | State |
|---|---|
| Transport | stdio (newline-delimited JSON-RPC; MCP `2024-11-05` … `2025-11-25` negotiated, newest served `2025-11-25`) |
| Verified upstream | GPT Load `2.0.0-rc.67` |
| Tools | 115 typed tools over 93 control routes + the process health route |
| Tests | unit + integration against a local fake API, `go test ./...`, `-race` clean |
| License | MIT |

This is a working implementation, not a production certification. See
[docs/compatibility.md](docs/compatibility.md) for the exact coverage and the
honest gaps.

## Install

```bash
go build -trimpath -o dist/gpt-load-mcp ./cmd/gpt-load-mcp
dist/gpt-load-mcp version
```

Requires Go 1.25+ to build; the binary has no runtime dependencies.

## Configure

```json
{
  "instances": [
    {
      "id": "prod",
      "base_url": "https://gpt-load.internal.example",
      "auth_key_env": "GPTLOAD_AUTH_KEY",
      "default": true
    }
  ],
  "policy": {
    "role": "operator",
    "allowed_probe_targets": ["127.0.0.1", "10.0.0.0/8"]
  },
  "limits": { "max_page_size": 100, "max_batch": 20 },
  "state_dir": "/var/lib/gpt-load-mcp",
  "artifacts": { "root": "/var/lib/gpt-load-mcp/artifacts", "ttl_hours": 24 },
  "journal": { "max_plans": 128, "max_plan_bytes": 262144, "max_journal_bytes": 8388608, "evidence_retention_hours": 168 }
}
```

Rules the server enforces at startup:

* exactly one of `auth_key_env` / `auth_key_file` per instance, and a key file must not
  be group/world readable;
* `http://` base URLs need `allow_insecure_http: true` (localhost development only);
* no tool ever accepts a base URL or token from the model;
* `policy.role` is `observer`, `operator`, `admin` or `secret-operator`.

Unknown config keys are rejected — a typo cannot silently disable a safety setting.

`journal` bounds the server's own state: at most `max_plans` plan files of at most
`max_plan_bytes` each, an append-only journal of at most `max_journal_bytes`, and
`evidence_retention_hours` after a plan's expiry before a settled plan file is
deleted. Admission fails closed at the cap; a plan that is still in flight or has an
unknown step is never evicted. The defaults are the values shown above.

### MCP client entry (example)

```json
{
  "mcpServers": {
    "gpt-load": {
      "command": "/opt/gpt-load-mcp/gpt-load-mcp",
      "args": ["serve", "--config", "/etc/gpt-load-mcp/config.json"],
      "env": { "GPTLOAD_AUTH_KEY": "…" }
    }
  }
}
```

## Tools, roles and effects

Every tool returns the same envelope: `instance_id`, `operation`, `observed_at`,
`upstream_version`, `provenance`, `effect`, `data`, optional `pagination`,
`completeness`, `readback`, `artifact`, `warnings`. Business failures are MCP tool
errors (`isError: true`) with a stable code such as `ROLE_DENIED`,
`UPSTREAM_VERSION_UNVERIFIED`, `APPROVAL_REQUIRED`, `PRECONDITION_FAILED`.

| Role | Can do |
|---|---|
| `observer` | reads (`GET`-class operations, route inspect, usage, logs without bodies) |
| `operator` | + non-destructive mutations, external probes, change-set preview/apply when approved |
| `admin` | + destructive mutations (group/credential/proxy/price deletion, settings, channel change) |
| `secret-operator` | + reveal/download of credentials, access keys and proxies into artifacts |

These roles are enforced by this server only. GPT Load sees one shared `AUTH_KEY`
and cannot attribute an action to an MCP actor; the MCP journal is the closest
audit trail and it is not the GPT Load audit log.

Effects are labelled per call:

* `read` — no upstream state change;
* `upstream_mutation` / `upstream_destructive` — writes, with readback where a read
  route exists (readback is observation, not an atomic verification);
* `external_probe` — may reach a provider and spend quota (credential test/refresh,
  model discovery, price sync, proxy test);
* `secret_export` — the payload never enters the model context.

Tool families: server/instance info and health, groups, channels, model discovery,
client catalog and profiles, model prices, proxies, credentials and staged OAuth,
access keys, global settings and redaction, request logs, usage analytics, artifacts,
change sets, clone/migration/drift.

`gpt-load-mcp catalog` prints the route→tool coverage table; the same table is in
[docs/coverage.md](docs/coverage.md).

## Examples

Read a group and its credentials:

```text
gptload_groups_list {"page":1,"page_size":20}
gptload_group_settings_get {"group_id":7}
gptload_credentials_list {"group_id":7,"page_size":50}
```

Explain a routing decision (current snapshot, not a simulator):

```text
gptload_route_inspect {"protocol":"openai-completions","external_model":"gpt-4.1","access_key_id":3}
```

Cost review with honest data quality:

```text
gptload_usage_summary {"from_ms":1733000000000,"to_ms":1733086400000}
gptload_usage_compare {"from_ms":1733000000000,"to_ms":1733086400000}
```

Change with approval:

```text
gptload_change_preview {"summary":"disable noisy group","steps":[{"op":"group_settings_update","group_id":7,"enabled":false}]}
# operator on the host: gpt-load-mcp approve <plan-id>
gptload_change_apply {"plan_id":"<plan-id>"}
gptload_operation_reconcile {"plan_id":"<plan-id>"}
```

A boolean `confirmed=true` or a token repeated by the model is not approval. The
approval is a local CLI action on the host that owns the journal, or an explicit
`policy.allow_unapproved_apply` delegation for headless automation.

## Secrets and artifacts

* `AUTH_KEY` never appears in tool output, logs or errors.
* Never returned to the model: credential values (reveal/download/download-all),
  proxy URLs with credentials, access key secrets (create/rotate/reveal), OAuth
  callback URLs and stage material.
* Those go to `artifacts.root` as `0600` files in a `0700` directory, with TTL, size
  limits, checksums and no symlink following. Read them locally:

```bash
gpt-load-mcp artifact list --config config.json
gpt-load-mcp artifact get <artifact-id> --config config.json
```

* Artifact contents are **not** exposed through MCP resources or tools.
* Secret artifact existence is metadata; treat the artifact root as a secret store.

## What this server does not do

* No channel create/delete (rc.67 exposes only `GET /api/channels`).
* No generic task API, no database restore, no cross-resource transaction, no atomic
  rollback.
* No future-route simulation: `route/inspect` explains the current snapshot only.
* No full leaderboard or latency percentiles: `/api/usage` returns top-5 plus an
  `Other` aggregate and does not expose raw latency distributions.
* No remote human-approval channel; approval is local (or explicitly delegated).
* No automatic config import: rc.67 has no whole-configuration import route, so the
  import tool is a diff/preview with typed per-change plans.
* No systemd/Docker management, no update installation, no shell.

## Development

```bash
make test        # go test ./...
make race        # go test -race ./...
make vet
make build
make catalog     # regenerate docs/coverage.md
```

The test suite uses `internal/fakeapi`, a local stand-in for the GPT Load control API
that implements the rc.67 envelope, strict query allowlists, the seven
Idempotency-Key routes and failure injection (including timeout-after-commit). No test
contacts a real GPT Load instance or a real provider.

## Compatibility policy

The route table, DTO shapes and idempotency rules are pinned per release. A new
upstream release requires a re-audit and a new adapter entry; until then the server
reports `unknown` and refuses writes. See [docs/compatibility.md](docs/compatibility.md).

## Security

Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md). The
residual risks (shared AUTH_KEY attribution, last-write-wins settings, DNS rebinding
in destination checks, model-visible log text) are listed in
[docs/security.md](docs/security.md) rather than hidden.

## License

MIT — see [LICENSE](LICENSE). Compiled binaries include third-party Go modules under
their own licenses; the verified notices and full license texts are in
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) and [LICENSES/](LICENSES/).

Русская версия: [README.ru.md](README.ru.md).

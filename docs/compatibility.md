# Compatibility — GPT Load rc.67 / rc.68 / rc.69

## Pinned releases

| Item | Value |
|---|---|
| Project | https://github.com/tbphp/gpt-load |
| Tag (transcribed table) | `v2.0.0-rc.67` |
| Commit (transcribed table) | `92571e687fd7ce31f5f3a7cdb667c26181bc2499` |
| Accepted additive release | `v2.0.0-rc.68` |
| Commit (rc.68) | `eed3d7cb2d7f7f07c7b5592ebcec69f679853076` |
| Accepted additive release (latest) | `v2.0.0-rc.69` |
| Commit (rc.69) | `55b7f69ba1c5ebda235cb80186dd881c78aa110f` |
| Control routes | 93 registered `controlRoute(` entries (one is the retired 404) at all three SHAs |
| Process routes | 1 unauthenticated `GET /health` |

rc.68 is accepted because `internal/control/http_routes.go` is byte-identical to rc.67
(sha256 `d9e69058cc969574279a9159ac186c7679629fcc4e49aab5fd711a042e8d3426`, 93 routes at
both commits). The control-plane delta is additive: `HeaderRulesResponse` gains
`default map[string]string` in `/api/settings` and the group effective config, the same
key is accepted on settings/group writes, and `UPSTREAM_USER_AGENT_FALLBACK` is removed
from process config. Our settings allowlist is top-level only, so `header_rules.default`
is forwarded verbatim; the read path preserves it because unknown fields survive in
`data`. No local decoder blocks rc.68.

rc.69 is accepted on the same evidence: `internal/control/http_routes.go` still has that
sha256, still 93 route entries, and the 66-file rc.68→rc.69 diff contains **no non-test
file under `internal/control/`** (the only file there is `proxies_routes_test.go`). The
control-plane delta is one additive *input*: `https://` becomes a valid outbound proxy
scheme. No route, DTO decoder, error code, idempotency rule, auth/scope or usage/quota
payload moved. See [rc.69 additive surface](#rc69-additive-surface-https-outbound-proxies).

Note on counts: `grep -c 'controlRoute(' internal/control/http_routes.go` returns 94
because it also matches the `func controlRoute(` helper definition. The actual route
entries are 93, one of which (`PUT /api/groups/:id`) is a registered 404. This server
therefore audits **93 control route entries** and refuses the retired one locally.

## How compatibility is decided

The server reads `GET /api/system/info` and compares `version` with the entries in
`compat.SupportedReleases`: `2.0.0-rc.67` (the transcribed table), `2.0.0-rc.68` and
`2.0.0-rc.69` (both accepted on the identical-route evidence above). A `v` prefix and
non-empty build metadata after `+` are accepted. Status is one of:

| Status | Behaviour |
|---|---|
| `supported` | full surface according to the role |
| `unknown` | reads only; writes, probes and secret operations return `UPSTREAM_VERSION_UNVERIFIED` |
| `missing` | same as `unknown`; the probe error is reported as a warning |

The status is cached for 60 seconds per instance. There is no "assume latest" mode and
no silent route probing: a new release requires a maintainer to add its own audit entry
with its own evidence. `2.0.0-rc.70` and later, a near miss such as `2.0.0-rc.69x` and
`2.0.0-rc.69.1`, a bare `2.0.0-rc.69+` with no metadata, and any range or wildcard string
are unknown and stay blocked; the rule is exact match (plus non-empty `+build`), not a
prefix or range. The audit procedure that decides an entry is the
[compatibility runbook](compatibility-runbook.md).

## Route coverage

`gpt-load-mcp catalog` prints the authoritative table and fails if a route has neither a
tool nor an explicit internal-only reason. The generated snapshot lives in
[docs/coverage.md](coverage.md).

Internal-only entries (no tool):

| Route | Reason |
|---|---|
| `PUT /api/groups/:id` | retired in rc.67, always 404; use settings/channel/models subroutes |
| `GET /api/modern/groups` | modern UI projection superseded by `control.groups.list` |
| `GET /api/modern/access-keys` | superseded by `control.access-keys.list` |
| `GET /api/modern/groups/usage` | superseded by `/api/usage` + `gptload_usage_summary` |
| `GET /api/modern/groups/:id/credentials` | duplicates the classic collection; canonical tool uses the classic contract |
| `GET /api/modern/groups/:id/credentials/:cid` | duplicates the classic detail route |

Modern routes that add unique data are exposed: credential filter options and
credential/access-key RPM peaks.

## Idempotency

Only these seven routes accept `Idempotency-Key` (canonical lowercase UUID v4;
`428` when missing, `409` on key reuse with a different payload):

| Route | Operation kind |
|---|---|
| `POST /api/groups` | group_create |
| `POST /api/groups/:id/credentials/import` | credential_import |
| `POST /api/groups/:id/credentials/connect` | credential_import (connect) |
| `POST /api/groups/:id/credentials/reset-credits/consume` | reset-credit |
| `POST /api/access-keys` | access_key_create |
| `POST /api/access-keys/:id/rotate` | access_key_rotate |
| `PUT /api/access-keys/:id` | access_key_update |

Every other mutation is sent at most once by this server. The header is dropped on
routes that do not document it, because sending it would imply a guarantee that does
not exist. Batch and change-set results report per-step status; a partial result is
never reported as success.

## Required input fields (verified rc.67)

The tool schemas encode most of what rc.67 enforces; a request that violates them is
refused before any upstream call. The go-sdk reports an input-schema violation as a
normal `tools/call` result that sets `isError: true` and carries a text message such as
`validating "arguments": validating root: required: missing properties: ["models"]`;
it is not a JSON-RPC `error` object and has no JSON-RPC error code.
Handler-level violations are also `isError: true`, with a JSON body carrying a stable
code such as `INVALID_PARAMETER`. Either way the request never reaches upstream. Both
surfaces are pinned for `gptload_group_models_update` by
`tests/stdio.TestGroupModelsUpdateErrorEnvelope`.

* `POST /api/groups` (`gptload_group_create`)
  * `models` is **required** and must be a non-null array (an empty array is valid).
    The emitted schema types it as `["null","array"]` because the Go field is a
    slice, so `null` passes schema validation and is refused by the handler with
    `INVALID_PARAMETER`. rc.67 rejects a body without it
    (`internal/control/group_create.go`).
  * Every model entry requires a non-empty `id` and an explicit `alias_enabled`
    boolean; unknown entry fields are rejected. When `alias_enabled` is true the
    `alias` must be non-empty (`internal/control/group_write.go`).
  * `connection_type` is `api_key` or `subscription` — never `api` — and must match
    the single connection type declared by the channel (`gptload_group_options`
    lists the values).
  * `priority` is optional; rc.67 stores `0` when it is omitted and rejects `null`
    or a non-integer. See [priority normalization](#priority-normalization).
  * `name` is optional upstream (a channel-derived default is used); this server
    asks for it explicitly so the created group is addressable.
* `PUT /api/groups/:id/models` (`gptload_group_models_update`)
  * `models` is the **full replacement document** and is required; it must be a
    non-null array (an empty array clears the document). The emitted schema types it
    as `["null","array"]` because the Go field is a slice, so `null` passes schema
    validation and is refused by the handler with `INVALID_PARAMETER`. rc.67 rejects
    a missing or `null` value (`internal/control/group_write.go`, `group_models.go`).
  * Each entry is decoded with unknown fields disallowed and must carry a non-empty
    `id` and an explicit `alias_enabled`. When `alias_enabled` is true, `alias`
    must be non-empty; when it is false, `alias` is dropped, not stored.
  * `id` and `alias` are trimmed. Duplicate `(client_model, id)` pairs are collapsed
    by rc.67; this server forwards the document unchanged otherwise and reports the
    deduplicated result in the readback.
  * The response is `{items, total, pending}` where each item carries `id`, `alias`,
    `alias_enabled` (derived from a non-empty alias), `client_model` (the alias when
    enabled, otherwise the id) and `pricing_status`. The readback is a separate
    `GET`, not an atomic verification.
  * This route takes no `Idempotency-Key` in rc.67; a retry re-sends the document.
* `POST /api/route/inspect` (`gptload_route_inspect`)
  * `access_key_id` is **required and non-zero**; rc.67 returns `VALIDATION_FAILED`
    for a zero id (`internal/control/route_inspect.go`).
  * `protocol` must be a data-plane protocol and `external_model` must be a valid
    model name.
  * `gptload_route_matrix` therefore also requires `access_key_ids` (one or more):
    every matrix row is a real inspection, so a row without a key cannot exist.

The credential collection route accepts exactly `page_size` 20, 50 and 100 and defaults
to 50; the group collection accepts any value up to 100 and defaults to 20. The complete
subscription quota read follows the returned `pagination.page_size` and `total_pages`
instead of assuming a page size, and reports a mismatch rather than claiming completeness.

Cost coverage and cost exactness are reported on separate axes. The detail route carries
`observed_usage.estimated_reference_cost_nano_usd` per window; the collection route does
not, so a cost answer needs one detail read per credential record. `estimated_cost.complete`
therefore requires the whole requested inventory (no cap truncation, failed page or count
mismatch) and every detail read (`scope_complete`, `detail_complete`). The native
record-basis sum is kept exactly; a row's `record_sum_exact` says the arithmetic over the
records read is exact, while `exact` says the number is an exact whole-inventory
distinct-account figure. A mask collision bounds the distinct-account value and keeps its
`distinct_account_lower_bound_nano_usd`; a record without `credential_id` is reported as
`identity_unverified` and publishes no numeric bound, because the missing identity could
make it a duplicate of any record. `include_cost=false` is reported as cost not requested,
not as a completed cost read.

`credential_id` is the id of one credential record (one group membership): the
`credentials` table's primary key, auto-incrementing across the whole table, with
`(group_id, fingerprint)` and `(group_id, identity_fingerprint)` unique (rc.67
`internal/storage/models/group.go`, `internal/storage/migrations/0001_initial.go`). Two
groups can hold the same upstream account as two rows with two ids. The collection and
detail routes return `credential_id` but not `identity_fingerprint`; `mask` is a redacted
display string, not an identity. Equal masks therefore never merge records in
`gptload_subscription_quota`: they produce `identity_ambiguity` and bounded counts. No
upstream-account hash is exposed, so the tool does not derive one from the mask.

Success envelopes from rc.67 carry `code: 0` (an integer), not the HTTP status.
Error envelopes carry a string code such as `VALIDATION_FAILED`; the client rejects
a string code in an HTTP 200 response as an envelope mismatch.

## rc.68 additive surface: `header_rules.default`

rc.68 adds a `default` map to `header_rules` in `/api/settings` and the group effective
config, and accepts the same key on settings/group writes (validation permits it only for
request header rules). This server forwards the nested `header_rules` document verbatim:
the settings allowlist is top-level only, so no local validation strips or rejects
`default`. Reads preserve it in `data` and in the settings fingerprint. Pinned by
`internal/tools.TestSettingsForwardHeaderRulesDefault`; the control route table is
unchanged at 93 entries; the tool set is 116 names (the 115 existing names plus the additive `gptload_subscription_quota`).

## rc.69 additive surface: `https` outbound proxies

rc.69 makes `https://` a valid **outbound proxy** scheme. It reaches
`gptload_proxy_create`, `gptload_proxy_update`, `gptload_proxy_import` and every tool
that can carry a proxy object (`gptload_group_create`, `gptload_group_settings_update`,
`gptload_credential_update`, `gptload_credentials_import`, `gptload_models_discover`,
`gptload_group_models_discover`, `gptload_auth_begin`/stage import,
`gptload_settings_update` via `proxy_config`, and change-set steps).

| Input | rc.67 / rc.68 upstream | rc.69 upstream |
|---|---|---|
| `http://proxy.example:8080` | accepted | accepted |
| `https://proxy.example` | `400 VALIDATION_FAILED` | accepted |
| `https://user:secret@proxy.example:8443` | `400` | accepted, password masked in `display_url` |
| `HTTPS://PROXY.EXAMPLE:443/` | `400` | accepted, canonical `https://proxy.example` (default `:443` collapsed) |
| `https://proxy.example/path` or `?x=1` | `400` | `400 VALIDATION_FAILED` (same code) |
| `ftp://proxy.example` | `400` | `400` |

`gptload_proxy_import` reports this per line: the same three-entry batch is
`{imported:0, invalid_lines:[1,2,3]}` on rc.68 and `{imported:1, duplicates:1,
invalid_lines:[3]}` on rc.69.

This needs no local change beyond the version gate. The server already declared the
scheme set (`jsonschema:"http|https|socks5"` on the proxy filter, `docs/security.md`
lists `http|https|socks5|socks5h`, `Policy.CheckTarget` admits it), so rc.69 moves
upstream *toward* the documented MCP contract. Destination policy still refuses
metadata/private targets on an https proxy; nothing about the guard is relaxed. On
rc.67/rc.68 an https proxy URL fails **upstream-side** with `400 VALIDATION_FAILED`, not
locally with `TARGET_SCHEME`.

Everything else in the release is outside the control contract: image-generation
failover on explicit upstream 429/503, bifrost/CPA and web dependency bumps, an Alpine
base-image refresh, and a client-catalog data value (`client_version`
`0.171.0`→`0.173.0`, returned raw). Proxy credentials are redacted from subscription
error summaries and an invalid proxy URL is no longer echoed in the process log; both
are text-hygiene improvements on data this server already treats as quoted content.
Pinned by `internal/tools.TestNewestAuditedReleaseReachesProxyWrite` and
`TestUnlistedReleaseStillBlocksProxyWrite` against the in-process fake API.

## Priority normalization

rc.67 rejects `"priority": null` with `400 VALIDATION_FAILED` and accepts only an
int32 integer. This server types `priority` as an optional integer, so a client that
sends an explicit JSON `null` gets it dropped from the request body before anything
is sent:

| Call | `null` behaves as | rc.67 then |
|---|---|---|
| `gptload_group_create` | omitted | stores the `0` default |
| `gptload_group_settings_update` | omitted | leaves the stored priority unchanged |

This is normalization, not acceptance: nothing that rc.67 rejects is forwarded. It is
also not a way to clear a priority — use `priority: 0`. The same rule applies to a
change-set step's `priority`. Pinned by
`tests/stdio.TestContractSchemasAndLocalRejection`.

## MCP protocol versions

The stdio transport is served by `github.com/modelcontextprotocol/go-sdk` v1.9.0. Its
legacy `initialize` negotiation is what this server exposes, and it is pinned by
`tests/stdio.TestProtocolVersionNegotiation`:

| Client requests | Negotiated |
|---|---|
| `2024-11-05`, `2025-03-26`, `2025-06-18`, `2025-11-25` | echoed unchanged |
| anything newer or unknown (e.g. `2099-01-01`) | `2025-11-25`, no handshake error |

`gptload_server_info.mcp_protocol` reports the newest version served this way
(`2025-11-25`); the per-session version is the one echoed by `initialize`. The go-sdk
also knows the sessionless `2026-07-28` protocol, but this server never advertises it
through `initialize` and nothing here depends on it. A SDK upgrade that changes the
table above fails the pinning test instead of changing behaviour silently.

## Secret scanning

`scripts/secret-scan.sh` proves the pinned gitleaks scanner actually runs: it
generates a synthetic GitHub-token-shaped value at runtime in a temporary directory,
asserts the scanner fails on it with the `github-pat` rule, then scans the full git
history of the repository. The binary is pinned by version and tarball sha256
(`8.30.1`), and the version reported at runtime must match.

`.gitleaks.toml` extends the default rules and contains one match-scoped exclusion for
the synthetic fixture string `ak-live-abcdef123456` from the initial import (the local
fake API's stand-in access key, since replaced in the working tree). It is not a path
exclusion: any other finding in that file or anywhere else still fails the scan, and
the self-test proves a newly generated token in a temporary tree is still reported.

## Query parameters

Upstream rejects unknown query parameters with `400`. Tools therefore map to the exact
observed allowlists and do not invent filters:

* groups: `q`, `status`, `connection_type`, `sort`, `page`, `page_size` (max 100)
* access keys: `q`, `status`, `sort`, `group_id`, `expiry`, `page`, `page_size`
* credentials: `q`, `status`, `page`, `page_size` (only 20/50/100)
* model prices: `usage`, `status`, `search`, `page`, `page_size`
* proxies: `q`, `state`, `scheme`, `used`, `test`, `sort`, `page`, `page_size`
* project models: `group_status`, `pricing_status`, `pricing_method`, `q`, `page`, `page_size`
* logs: the documented filter list (page/page_size or cursor/limit)
* usage: `from_ms`, `to_ms`, `group_id`, `access_key_id`, `channel_id`, `credential_id`, `upstream_model`

`/api/usage` computes granularity server-side; this server never sends
`granularity`/`group_by`/`order_by`.

## Read completeness and truth fields

Every read tool states what it actually covers. The fields are additive; an absent
field never means "complete":

* `gptload_logs_list` derives `completeness` from upstream `pagination`; cursor mode
  (no `page`, response carries `next_cursor`) is marked `partial` and `truncated`, and
  no zeroed `pagination` object is emitted. Use `page`/`page_size` for page mode.
* `gptload_access_keys_list`, `gptload_proxies_list`, `gptload_model_prices_list`,
  `gptload_models_list` and `gptload_groups_list`/`gptload_credentials_list` report
  `partial`/`truncated` plus a page note. Proxies derive `total_pages` from
  `total/page_size` because the upstream list omits it.
* `gptload_model_prices_list` states the applied `usage` filter and names the upstream
  default `usage=in_use` (only prices referenced by a group). `gptload_models_list`
  states the applied `group_status` and names the default `enabled` (models of disabled
  groups are hidden). Neither default is presented as "all".
* `gptload_home_dashboard` marks `access_keys` as the active-only subset;
  `gptload_home_statistics` marks rankings as top-5 with no total/Other bucket and the
  default 24h range.
* A response without a `pagination` member is not claimed complete: shared collection
  completeness marks it partial instead of reading a zero value as "one page".
* `gptload_audit_log` and `gptload_artifacts_list` report `available`/`matched`,
  `truncated` and `omitted` when their local newest-N cap drops records.
* `gptload_log_get` labels a withheld request body: without
  `include_request_body` (secret-operator role) the body is absent by policy, which does
  not prove the upstream log has none.
* `gptload_collection_health` echoes the requested window as `requested_window` and
  reports `window_applied`; a half-supplied window is not read and says so. An upstream
  usage response without `collection_health` sets `usage_collection_health_missing`
  instead of returning a silent `null`, because telemetry loss is then unknown.
* `gptload_config_export`/`gptload_config_diff` state bounded or failed sections:
  `section_errors`, `section_truncated` and `truncated` name a section whose page cap
  stopped collection or whose read failed, and a diff over such a section carries a note
  that missing keys are not proven absent.
* `gptload_migration_preview` reports a truncated target inventory (name collisions
  beyond the page are not detected), skips a group whose settings/models document cannot
  be read with an explicit reason, and sets `versions_compatible` only when both sides are
  verified releases; an unverified/missing version is "not established", not compatible.
* `gptload_group_clone_preview` returns `RESPONSE_SHAPE` when the group models document
  has no `items` member instead of silently planning an empty model list.
* `gptload_operation_reconcile` reads the models document for `group_models_update`
  (not the unrelated settings document) and never reports `verified` from a failed
  readback. `gptload_doctor`/`gptload_connection_check` report absent `request_log`
  counters as unknown, not as zero telemetry loss.
* `gptload_model_price_get` states that its cost slots are decimal USD per token and
  that reference counts are not request volume. `gptload_proxy_impact` states that the
  upstream response has no per-id status, so an id with no references is indistinguishable
  from an id that does not exist.
* MCP resources (`capabilities`, `health`, `catalog`) are declared `application/json`.
  A document over 256 KiB is replaced by a valid JSON envelope
  (`truncated: true`, `error: resource_document_too_large`, byte counts); it is never
  byte-sliced into invalid JSON. Read the underlying tools for the full document.
* `gptload_usage_summary` echoes the applied `filters` and the
  `requested_interval_utc`, separately from the upstream `interval_utc`. An absent or
  different upstream echo is a `data_quality` note, never silently relabelled.
  `gptload_usage_compare` labels each note with `previous window`/`current window`, and
  a valid overlapping comparison is accepted but carries `windows_overlap`,
  `overlap_ms` and a note that the periods are not independent. Overlap is not rejected.
* An absent usage `summary` is `summary_absent: true` and reads as missing data, not as
  observed zero traffic. An absent cost string renders as unknown, never `0.0`. An
  unknown usage member is decoded tolerantly and listed under `drift` with a data-quality
  note (it is not fatal).
* CSV reports keep the data-quality sentences, notes and distribution truth
  (`truncated`, `other_present`) as rows; they are not markdown-only.
* `gptload_usage_report` validates `display_timezone` as an IANA name and labels it as
  informational: every timestamp stays UTC. If artifact persistence fails, the rendered
  `report_text` and structured `report` are still returned with `artifact_error` and a
  warning; a successful read is not destroyed by a storage failure.
* `gptload_route_matrix` reports `requested_rows`, `completed_rows`, `failed_rows` and
  `complete`; failed rows are counted, not silently dropped.
* `gptload_request_diagnose` renders an observed `routable` boolean as `true`/`false`,
  states when `route/inspect` was skipped for a missing `client_model`, and marks
  `route_protocol_assumed` plus a warning when the log record names no protocol.
* `gptload_credential_get` preserves the raw detail payload and adds `window_kind`/
  `period_label` plus a warning that `estimated_reference_cost_nano_usd` is consumed
  quota, not money charged. `gptload_credential_quota_history` also accepts
  string-encoded `window_seconds`/`used_basis_points`, deriving the same fields with an
  explicit drift warning.
* `gptload_model_profile_get` requires `client_model` and sends exactly one `model`
  query. rc.67/rc.68/rc.69 reject `GET /models/profile` without it.
* `gptload_access_keys_list` no longer advertises `sort=rpm_peak_desc`: the classic
  `/access-keys` route rejects it (only `/modern/access-keys` accepts it).

## Honest gaps (no tool, no claim)

| Gap | Why |
|---|---|
| channel create/delete | no route in rc.67 |
| generic task API | not present |
| database restore / cross-resource transaction | not present |
| atomic rollback | impossible; compensation is only best-effort for reversible fields |
| future-route simulation | `/route/inspect` explains the current snapshot only |
| full leaderboard | `/api/usage` distributions are top-5 + `Other` |
| latency percentiles | not exposed by `/api/usage`; log scans cannot produce them reliably |
| remote human approval / secret download | requires a separate authenticated design; approval is local CLI |
| whole-config import | no import route; only diff + typed per-change plans |
| secret artifacts via MCP resources | deliberately excluded; CLI only |

## Extension points

* `internal/compat/table.go` — the route table (add a release entry, keep the old one)
* `internal/contracts/registry.go` — route → tool binding and internal-only reasons
* `internal/tools/*` — typed tool handlers
* `internal/fakeapi` — fixtures for the documented shapes

Adding a release means: transcribe the route diff, add DTO changes, add fixture tests,
then bump `compat.Release` and the `SupportedVersions` list. Never widen
`SupportedVersions` to a prefix range.

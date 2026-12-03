# Changelog

## 0.1.3 — 2026-12-03

v0.1.3 is the first release that names this accumulated block: v0.1.2 shipped from
these entries without a changelog section of its own.

* Compatibility: accept GPT Load `2.0.0-rc.69` (`55b7f69b…`, 2026-12-03) as a third
  audited release. `internal/control/http_routes.go` keeps sha256 `d9e69058…` and 93
  route entries at rc.67/rc.68/rc.69, and the 66-file rc.68→rc.69 diff changes zero
  non-test files under `internal/control/`. The one control-plane change is an additive
  input: `https://` becomes a valid outbound proxy scheme for create/update/import and
  every tool that can carry a proxy object; the default `:443` collapses, while a
  path/query still returns `400 VALIDATION_FAILED`. No tool, DTO decoder, schema, error
  code or idempotency rule changed, so the 116 tool names and the 93-route table stay
  put. Version matching is still exact (plus non-empty `+build`); rc.70 and later,
  `rc.69x`, `rc.69.1`, a bare `rc.69+` and any range or wildcard stay `unknown`, so
  writes/probes/secrets remain blocked. Adds `docs/compatibility-runbook.md`, the
  reproducible audit procedure: pinned release SHA, delta matrix, mandatory change
  tests, CI gates, adapter allowlist evidence, read-only unknown policy and manual
  release signoff.
* Proxy input descriptions now state the release boundary for `https`
  (`gptload_proxy_create`/`proxy_update` URL and `gptload_proxy_import` entries): it is
  accepted by upstream rc.69+, while rc.67/rc.68 answer `400 VALIDATION_FAILED`. The
  admin-callable count is corrected to 110 of 116 in `docs/security.md` and the
  portable skill; the other six are `secret-operator` tools.
* Coverage repair for the 23 read-only carriers that had no read-contract row.
  `gptload_log_get` labels a withheld request body; `gptload_collection_health` marks an
  omitted usage `collection_health` member and does not silently ignore a half-supplied
  window; `gptload_config_export`/`gptload_config_diff` name bounded or failed sections
  (`section_errors`, `section_truncated`, per-section diff notes); `gptload_migration_preview`
  reports a truncated target inventory, skips unreadable settings/models with a reason, and
  no longer calls an unverified version pair "compatible"; `gptload_group_clone_preview`
  rejects a models document without `items`; `gptload_operation_reconcile` reads the models
  document for a models update instead of settings; `gptload_doctor`/`gptload_connection_check`
  report absent telemetry counters as unknown, not zero; `gptload_model_price_get` states
  USD-per-token units; `gptload_proxy_impact` states that unknown ids are indistinguishable
  from unreferenced ids. Adds the missing `usage_report` requested-interval regression.
* Read-contract repair across the collection, analytics, diagnosis and credential read
  carriers. Every page now states its coverage: logs derive completeness from
  `pagination` and mark cursor mode partial/truncated without a zeroed pagination object;
  access keys and proxies use the shared completeness helper (proxies derive
  `total_pages`); model prices and models lift pagination and name the upstream defaults
  `usage=in_use` and `group_status=enabled`; home views and the >256 KiB resource wrapper
  state their scope in valid JSON; local audit/artifact caps report `truncated`/`omitted`.
  `gptload_model_profile_get` now sends the required single `model` query; the classic
  access-key route no longer advertises `rpm_peak_desc`.
* Usage truth repair: an unparsable cost no longer panics `usage_compare`; an absent cost
  or summary is unknown/missing instead of zero; usage responses echo the applied filters
  and the requested interval separately from the upstream echo; comparison notes name
  their window and overlapping windows are labelled, not rejected; CSV keeps
  data-quality, notes and distribution truth; artifact-write failure preserves
  `report_text` with `artifact_error`; `display_timezone` is validated and labelled
  informational; undocumented usage members surface as `drift`.
* Credential readability: `gptload_credential_get` preserves the raw payload and adds
  window kind/percent semantics plus a reference-cost warning; quota history accepts
  string-encoded numbers with an explicit drift note.

* Subscription quota: fix the truncated-total bug. `gptload_subscription_accounts` was
  documented as a subscription summary but returns the GPT Load home widget, which
  upstream caps at four accounts with at least one success in the last 24 hours; on the
  reported instance it showed 4 of 11 credentials with no completeness marker and passed
  account e-mail and proxy through. It now returns a sanitized view explicitly marked
  `partial`/`truncated`, with `home_view_limit: 4`, `selection_window_seconds: 86400` and
  a warning that points at the complete path.
* New read-only `gptload_subscription_quota` (116th tool; the 115 existing names are
  unchanged): paginates every subscription group and credential, validates the returned
  `page_size`/`total_items`/`total_pages`, keeps one entry per proven `credential_id`,
  merges only memberships of the same record, keeps the newest observation per window, and
  reads each credential detail because only that route carries
  `observed_usage.estimated_reference_cost_nano_usd`. Window identity comes from
  `window_seconds` (`5h`/`7d`/`custom`/`unknown`), never from `id`/`label_key`:
  `id: "primary", label_key: "session"` on a 604800-second window is reported as `7d` with
  `label_conflicts_with_seconds`. Missing values stay `null`; a failed page, count
  mismatch, cap or detail failure is reported as partial instead of complete. Cost is
  per window in native nano-USD with coverage; 5h and 7d rows are never added, and
  `billed_api_cost` is `not_derived`.
* Quota identity repair: `gptload_subscription_quota` no longer deduplicates by
  `channel_id + mask`. A mask is a display value, not an identity: two distinct credential
  records that share one were merged, collapsing 12 records to 11, dropping the newer
  window's reference cost (10300 → 10200) and still claiming complete. Records are now
  keyed by `credential_id`; a shared mask is reported as `identity_ambiguity` with
  `same_display_as_credential_ids` and bounded possible-account counts, and a record
  without an id makes `distinct_record_count_exact: false` and is counted in
  `unverified_identity_records`. Per-window cost keeps the exact sum over credential
  records (`aggregation_basis: credential_records`), marks `exact: false` when identity is
  ambiguous, and adds `distinct_account_lower_bound_nano_usd`; it never presents the
  record sum as an exact distinct-account total. At `max_credentials` the payload no longer
  reports the unread remainder of the current group as the omitted total:
  `omitted_credentials` is `null` with `omitted_credentials_lower_bound`, `unread_groups`
  and `omitted_credentials_complete: false`, and no page is read past the cap. The tool
  payload still carries no e-mail, mask or proxy.
* Quota cost scope repair: `gptload_subscription_quota` no longer reports
  `cost_complete: true` or a row `exact: true` for an incomplete scope. A
  `max_credentials` truncation, a failed page or a count mismatch now set
  `inventory.cost_complete: false` and the cost block's `complete`, `scope_complete` and
  `partial_reasons`, while the native record-basis sum is kept and a row's
  `record_sum_exact` still states that the arithmetic over the records read is exact. A
  record without `credential_id` keeps `cost_complete: true` (coverage is real) but sets
  `identity_basis: unverified_records`, `identity_unverified` on each row and
  `exact: false`, and publishes no numeric distinct-account bound it cannot justify.
  `exact` now means whole-inventory distinct-account exactness: it also stays false for a
  truncated inventory, a failed page and a pricing gap, while a mask collision keeps its
  `distinct_account_lower_bound_nano_usd` and the full, unambiguous inventory keeps
  `exact: true`. `include_cost=false` reports `cost_complete: false` with an explicit
  "not requested" reason instead of an empty complete cost claim. The window rollups gain
  `cost_scope_complete` for the same reason.
* Collections: `gptload_credentials_list` and `gptload_groups_list` no longer report a
  page of a multi-page collection as complete. They mark `partial`, set `truncated` when
  later pages exist, state the page position and surface an upstream `page_size` that
  differs from the request. A configured `limits.max_page_size` between 20/50/100 is
  lowered to an accepted credential page size and below 20 is refused locally instead of
  sending an invalid value upstream.
* Quota history: `gptload_credential_quota_history` keeps the native
  `used_basis_points` and adds `used_percent` plus per-window `window_kind` derived from
  `window_seconds`, with a warning that basis points are hundredths of a percent.
* Docs and the portable skill describe the full-inventory workflow, the home-widget
  limitation, the window/label trap and the estimated-reference-cost versus billed-cost
  distinction.
* Compatibility: accept GPT Load `2.0.0-rc.68` as a second audited release
  (`eed3d7cb…`, 2026-11-27) alongside the transcribed rc.67 table. The control route
  table is byte-identical at both commits (93 routes), so this is an audit entry, not a
  range: any release without its own entry (at that time including `2.0.0-rc.69`) is
  `unknown` and blocks writes/probes/secrets. `header_rules.default`
  is forwarded verbatim (top-level allowlist) and covered by a contract test.
* Tool discovery: remove the never-assigned `Envelope.report` field. Removing only that
  field measured 270,648 bytes (down from 993,159); additive journal output fields
  (`mutation_id`, reconcile identifiers) bring the final measured per-tool total to
  272,049 bytes (−72.6%). `usage_report.report` stays required and populated, every tool
  keeps its output schema, and the 115 names are unchanged. `schema_budget_test.go`
  enforces ≤300,000 bytes total, ≤3,000 bytes per envelope output schema and ≤10,000 bytes
  per usage schema.
* Journal: direct mutations are now journaled through one shared `invoke` boundary —
  durable fsynced `intent` before send, exactly one `applied`/`failed`/`unknown`
  terminal phase, fail-closed when the intent cannot be written, `OUTCOME_UNKNOWN` (never
  success) when the terminal write fails. Reads/readbacks are not journaled. The mutation
  id is returned in `meta.mutation_id`/error details; `operation_get` and the read-only
  `operation_reconcile` accept it and use sanitized target ids. Plan steps correlate
  through the same boundary (3 steps = 6 step entries + 2 `plan.apply`), compaction pins
  open intents, and v1 journals stay readable while new v2 entries are additive.
* Secrets: all six secret-scope operations are covered by the packaged-binary fixture
  under `secret-operator` (115/115), including raw download responses, with `0600`
  artifacts in a `0700` root and no secret in data, journal or stderr. Admin remains
  denied. The host role is not changed by this repository.
* Docs: README (EN/RU), security, compatibility, architecture, coverage and the portable
  skill state the measured budget, the journal contract and the rc.68 audit.
* `gptload_group_delete` now checks the configured role before the confirmation read.
  An under-privileged caller gets `ROLE_DENIED` with zero upstream requests instead of a
  misleading `CONFIRMATION_MISMATCH` after a wasted `GET`; `admin` with a wrong
  `confirm_name` still gets `CONFIRMATION_MISMATCH`, and the confirmation gate is
  unchanged.
* Documentation: removed the blanket "never use `operator`/`admin`" advice. README
  (EN/RU), `docs/security.md` and the skill now describe deliberate observer versus
  full-admin installs, the 109-of-115 admin surface, the six secret-only tools, change-set
  approval versus direct unjournaled writes, and GPT Load's two control principals
  (`AUTH_KEY` = full admin; access key = GET-only on seven self-scoped routes plus
  data-plane inference).
* Azure OpenAI `params.endpoint` is now a guarded destination everywhere the body
  carries channel params: group create, model discovery, group settings update and the
  change-set preview/apply path (shared `guardBodyTargets`, so a carrier added later is
  covered too). rc.67 validates params by exact key and only `azure_openai` declares
  `endpoint`, so the guard checks `base_url` and `endpoint` only and still does not scan
  arbitrary param text. A denied endpoint is refused before any upstream call
  (`TARGET_METADATA`/policy code with zero writes or probes) and never becomes a stored
  plan; `docs/security.md` is corrected.
* Change sets: `group_create` accepts the documented `name` field instead of requiring
  `confirm_name` while the error named `name`. `confirm_name` remains accepted as a
  backwards-compatible alias, so existing plan files and clone/migration callers keep
  working; supplying both with different values is refused as `INVALID_STEP` rather than
  guessing, and the plan target/created group use the resolved name.
* `gptload_request_diagnose` no longer sends `route/inspect` when the log record has no
  `access_key_id` (rc.67 rejects that call with `VALIDATION_FAILED`). It reports the
  missing input as an observed fact and a warning that points at
  `gptload_access_keys_list` / `gptload_route_inspect`, and returns no route snapshot.
* `gptload_usage_report` now returns `report_text` — the rendered document for the
  requested format (markdown, CSV or pretty JSON) — in every response, including
  `persist:false`; the artifact, when written, holds the same bytes. CSV keeps the
  existing spreadsheet-formula guard.

* Change sets: a cancelled plan is terminal and can no longer be applied; apply
  re-reads the target and refuses with `PRECONDITION_FAILED` when the
  expected-before fingerprint recorded at preview no longer matches, and a failed
  preflight read means unknown rather than a blind write. A preview whose
  expected-before read fails (403/429, exhausted 5xx or timeout, or an unusable
  document) is now refused with `PRECONDITION_READ_FAILED` and writes no plan, and
  apply refuses a plan that lacks the fingerprint such an op requires
  (`PRECONDITION_UNAVAILABLE`) instead of skipping the comparison. Create steps
  keep no precondition.
* Change sets: a step whose URL carries userinfo is refused at preview, so a proxy
  credential is never written into a plan file. Same for any step body that nests a
  URL with userinfo (`proxy`, `params.base_url`, settings `proxy_config`) or a
  non-empty credential key; the store refuses again before persisting.
* Journal and plans are bounded and enforced: expired settled plan files are retired
  after `journal.evidence_retention_hours`, `journal.max_plans` /
  `journal.max_plan_bytes` cap admission (fail closed, no eviction of in-flight or
  unknown plans), and the journal compacts at `journal.max_journal_bytes` while
  keeping in-flight evidence. Legacy plan files that carry a credential are refused
  (`PLAN_INSECURE`, no payload echoed) and retired once expired and settled.
* Applying a plan is admitted atomically: two concurrent applies run once, a cancel
  cannot race an apply, and a corrupt journal or plan file blocks apply with
  `JOURNAL_READ_FAILED` / `PLAN_CORRUPT` instead of being treated as empty history.
* Reconciliation treats only a `NOT_FOUND` readback as proof of absence; auth,
  rate-limit, timeout and 5xx failures report `unknown`. A plan that was only
  reconciled is no longer reported as `applied`.
* The outbound destination policy now runs for every request body (proxy objects,
  top-level `url`, group `params.base_url`, and the rc.67 global settings
  `proxy_config.url`) and for multipart proxy fields, not only probe operations.
* Outbound destination decoding now matches rc.67 instead of only the exact
  spelling `url`: the group `proxy` object and settings `proxy_config` are decoded
  through `encoding/json` semantics (member names match case-insensitively; a body
  with two spellings of one member is refused as ambiguous; a non-object or a
  member of the wrong type is `INVALID_PARAMETER`). A guarded write is refused
  before any upstream call.
* `proxy_config.proxy_id` and group `proxy.proxy_id` are resolved through the
  read-only proxy catalog (`display_url`, observer scope) and checked against the
  same destination policy before the write; an unknown, unreadable or disabled
  reference fails closed (`PROXY_REFERENCE_UNRESOLVED` /
  `PROXY_REFERENCE_DISABLED`). The group settings preview checks a `proxy` carrier
  too, so a denied destination never becomes a stored plan.
* A group settings read that returns no usable document (absent 200 data,
  normalised to `{}`) is refused before hashing (`PRECONDITION_READ_FAILED` at
  preview, `PRECONDITION_UNAVAILABLE` for an expected-fingerprint comparison,
  `RESPONSE_SHAPE` for the read tool); global settings `values` must be a JSON
  object. rc.67 always emits `channel_id`, `connection_type`, `name` and
  `enabled`, so there is no valid empty settings document to fingerprint.
* A failed write that may have committed upstream (transport failure, timeout,
  5xx/408, undecodable success response) is now reported as non-retryable
  `OUTCOME_UNKNOWN` with the operation, the cause, and — on the seven routes that
  document an Idempotency-Key — the key that was actually sent, so a retry replays
  that key instead of repeating the intent under a new one. Routes without a key
  require a readback. Definite 4xx refusals keep their code. Change-set steps mark
  such a failure `unknown` and report the key on the step result.
* Literal alternate address forms in a target URL (`2852039166`, `0xA9FEA9FE`,
  octal, one-to-three-part IPv4, an IPv6 zone, a trailing dot on a metadata name)
  are decoded locally before the hostname allow path. This is address-literal
  parsing only; hostname resolution and rebinding remain the upstream residual.
* `gptload_change_preview` validates the rc.67 group model document, so a
  `group_create`/`group_models_update` step cannot pass preview and fail on apply.
* `limits.max_duration_ms` bounds plan apply and multi-page scans, and is reported
  by `gptload_capabilities`/`gptload_policy_status`.
* Usage distributions report `truncated: true` whenever entities were folded into
  `Other`, not only when the upstream returns more than five items.
* `gptload_group_models_update` takes the typed rc.67 group model document
  (`models[]` with `id`, `alias_enabled`, optional `alias`) instead of an untyped
  value: malformed documents are refused locally with no upstream call, and a valid
  document is trimmed and normalized the way rc.67 does (alias dropped when
  `alias_enabled` is false).
* `docs/compatibility.md` documents the `PUT /api/groups/:id/models` contract, the
  `priority: null` → omitted normalization, and the MCP protocol versions the server
  negotiates; `tests/stdio` pins the model-update rejection/forwarding behaviour and
  the protocol negotiation table.
* CI runs a version-pinned gitleaks scan over the repository, and
  `scripts/secret-scan.sh` proves the scanner fails on a synthetic token.
* The coverage-table CI step no longer hides a failing `catalog` command behind a
  pipe (`bash` with `pipefail` + an explicit output file).

## 0.1.0 — 2026-12-01

First implementation.

* Standalone Go MCP server, stdio transport, MCP protocol `2025-06-18`
  (`github.com/modelcontextprotocol/go-sdk` v1.9.0).
* Pinned GPT Load `2.0.0-rc.67` (`92571e68…`): 93 control route entries + process
  health, 115 typed tools, 6 internal-only routes with written reasons.
* Roles `observer` / `operator` / `admin` / `secret-operator`, verified-version gate,
  destination policy for outbound URLs.
* Typed HTTP client: rc.67 envelope, strict query allowlists, Idempotency-Key on the
  seven documented routes only, bounded read retries, auth lockout respected,
  cross-origin redirects refused, response size limits.
* Secrets: reveal/download/create/rotate hand off to owner-only artifacts; the model
  receives metadata and masks only.
* Analytics: integer nano-USD math (no floats), period-over-period comparison, honest
  top-5+`Other` reporting, data-quality notes, JSON/Markdown/CSV reports with CSV
  formula-injection guarding.
* Change sets: typed steps, expected-before fingerprints, local CLI approval, per-step
  journal, partial/unknown states, reconciliation without blind retry.
* Clone / migration / snapshot diff: configuration only, ids remapped explicitly,
  secrets never copied.
* Tests: unit suites for client, compat, contracts, policy, artifacts, journal,
  analytics, config, tools; packaged-binary stdio handshake tests; local fake API with
  idempotency replay, strict query rejection, failure injection and
  timeout-after-commit.
* Docs: EN + RU README, compatibility matrix, security model, generated coverage table.

# Changelog

## Unreleased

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

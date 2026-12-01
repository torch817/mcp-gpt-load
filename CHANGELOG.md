# Changelog

## Unreleased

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

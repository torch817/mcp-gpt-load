# Changelog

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

# Compatibility runbook — accepting a new GPT Load release

This is the maintainer procedure behind `compat.SupportedReleases`. It exists because
acceptance is an exact-match audit entry, not a version range: an upstream release
without its own row leaves every write, probe and secret operation blocked with
`UPSTREAM_VERSION_UNVERIFIED`, and reads only.

The procedure is deliberately manual. Nothing here runs on a schedule, nothing accepts a
release automatically, and nothing publishes on its own. There is no cron job, no GitHub
Actions auto-accept, and no agent-side automation that adds a row: a maintainer runs the
steps, records the evidence, and signs off. Automation is authorized only for the checks
in [§9](#9-ci-gates-local-and-remote), and even those only report.

## 0. Preconditions

* A local clone of `tbphp/gpt-load` in scratch space, checked out at the pinned commit.
  Never modify upstream files; probe with `go test -overlay` (mapping a scratch file into
  the package) if you need to execute their validators.
* Go 1.25.4 for this repository. Upstream's `go.mod` asks for a newer toolchain, so set
  `GOTOOLCHAIN=auto` when building or testing their tree.
* No production instance, no real `AUTH_KEY`, no provider account. All HTTP and stdio
  probes use the in-process fake API or a fixture server with a synthetic bearer value.
* Work only against public metadata (releases API) and the cloned source. A live
  instance is out of scope for the audit; if one must be touched, that is a separate,
  explicitly authorized operation.

## 1. Pin the release

```bash
# Newest non-draft release; a 2.0.0-rc.* product reports prerelease:false, so the rc
# number — not that flag — is the stability signal.
curl -fsSL 'https://api.github.com/repos/tbphp/gpt-load/releases?per_page=15' \
  | jq -r '.[] | select(.draft==false) | [.tag_name,.published_at,.prerelease] | @tsv' | head -5

curl -fsSL 'https://api.github.com/repos/tbphp/gpt-load/releases/tags/v2.0.0-rc.69' \
  | jq -r '[.target_commitish,.published_at,.draft,.prerelease] | @tsv'

# Peel the tag to a commit and cross-check with the local clone.
curl -fsSL 'https://api.github.com/repos/tbphp/gpt-load/git/ref/tags/v2.0.0-rc.69' \
  | jq -r '.object.type, .object.sha'
git rev-parse 'v2.0.0-rc.69^{commit}'
```

Record: tag, peeled commit (40 hex, no abbreviation), `published_at`, and the release
notes' PR list. A tag whose object type is not `commit` must be peeled (annotated tags
carry their own sha).

Current pin, for reference:

| Release | Commit | Published | Kind |
|---|---|---|---|
| `v2.0.0-rc.67` | `92571e687fd7ce31f5f3a7cdb667c26181bc2499` | 2026-11-24T09:07:10Z | transcribed table |
| `v2.0.0-rc.68` | `eed3d7cb2d7f7f07c7b5592ebcec69f679853076` | 2026-11-27T14:51:19Z | additive audit entry |
| `v2.0.0-rc.69` | `55b7f69ba1c5ebda235cb80186dd881c78aa110f` | 2026-12-03T08:02:55Z | additive audit entry |

## 2. Hash the control route table (the decisive check)

```bash
for s in <sha-rc67> <sha-rc68> <sha-rc69>; do
  echo -n "$s "
  git cat-file -p "$s:internal/control/http_routes.go" | sha256sum
done
git cat-file -p <sha-target>:internal/control/http_routes.go | grep -c 'controlRoute('
git diff --name-status <sha-prev> <sha-target> -- internal/control
```

* `grep -c` returns 94 at the pinned releases: 93 route entries plus the
  `func controlRoute(` helper definition. `compat.Count()` must equal the entry count
  (93), not this number.
* Same sha256 as the transcribed release means the table did not move: no
  transcription, `docs/coverage.md` unchanged, `internal/contracts/registry.go`
  unchanged.
* A different sha256 is a **route-level change**, not an additive entry: stop this
  procedure and plan a transcription PR (table + registry + coverage snapshot). That PR
  is reviewed on its own; do not fold it into a version bump.

## 3. Classify the whole diff

```bash
git diff --name-status <sha-prev> <sha-target>
git diff --stat <sha-prev> <sha-target>
```

Sort every changed file into exactly one class, then answer the questions in order:

| Class | Examples (rc.68→rc.69) |
|---|---|
| control surface | only `internal/control/proxies_routes_test.go` (test) |
| control-reachable plumbing | `outboundproxy/*`, `platform/httpclient/manager.go`, `subscription/runtime/network.go` |
| data plane | `internal/execution/**`, `internal/health/*`, image replay tests |
| client-catalog data / vendored SDK | embedded Codex snapshot, CPA SDK |
| web UI | `web/**` |
| build/deps | `Dockerfile`, `go.mod`, `go.sum`, notices |
| tests/helpers | the rest |

Audit questions, in priority order:

1. **Is there any non-test file under `internal/control/`?** If yes, a control handler,
   DTO, error code or route moved — treat it as breaking until proven otherwise.
2. **Does any change touch a DTO the tools decode or send** (settings, group detail,
   proxy config, credential, usage, quota, logs)? Additive `omitempty` members are
   usually safe; a renamed or retyped member is not.
3. **Does any change touch an error code, idempotency rule, auth/scope/middleware, or a
   usage/quota/cost/telemetry payload?** These are contract, not implementation.
4. **Does any change touch a validator on a control write path** (proxy URL
   normaliser, group validation signature, page-size limits, query allowlists)?
5. Only after 1–4 are answered "no" may the release be classified additive.

Record the result as a delta matrix (one row per dimension, with `R` = runtime
reproduced in this audit and `S` = source inspection of the pinned SHA):

| Dimension | prev→target | Reaches (tools) | Evidence | R/S |
|---|---|---|---|---|
| Control routes | sha256 identical, 93 entries | all | hash + `grep -c` + `git diff -- internal/control` | R/S |
| DTOs | … | … | file + field | S |
| Error codes | … | … | code table / diff | R |
| Idempotency | … | … | 7-route list unchanged | S |
| Proxy input validation | `https` accepted from rc.69 | proxy + proxy carriers | A/B validator + HTTP | R |
| Telemetry/usage/quota | unchanged | usage tools | diff + payload check | S |
| Version string | `2.0.0-rc.69` | every non-read tool | MCP gate probe | R |

## 4. Runtime probes (isolated)

Run these at both SHAs. Nothing is written to the upstream tree.

1. **Validator A/B.** `go test -overlay=<json>` mapping a `ZZaudit` probe file into the
   package that owns the validator (for rc.69: `internal/outboundproxy`). Assert the
   accepted/rejected set per input, including the near-miss cases (`path`, `query`,
   `ftp`, uppercase scheme, default port).
2. **Control HTTP layer.** Construct the real router (`gin` + `NewServer(...)` with a
   fixture DB and a synthetic bearer value) and send exactly the bodies the MCP tools
   send. Record status, `code` and the relevant data members.
3. **MCP gate.** Point the server's fake API at the new version string and call the
   write whose gate you are changing. Expect success. Then set the version to the next
   unreleased string (for rc.69: `2.0.0-rc.70`) and a near miss (`rc.69x`): expect
   `UPSTREAM_VERSION_UNVERIFIED` with **zero** upstream requests.

State the split explicitly in the evidence: which claims are runtime-reproduced and
which are source-inspection only. "No live instance was contacted" is a limitation to
publish, not a detail to hide.

## 5. Adapter allowlist evidence (mandatory)

The MCP filters, normalises or decodes in a handful of places. A release that moves one
of them is **not** additive even when the route table is identical. For every audit,
walk this table and record `touched? / evidence`:

| Local adapter point | Where | Failure if the release moves it |
|---|---|---|
| Settings top-level key allowlist | `internal/tools/settings.go` (`settingsKeys`) | a new top-level settings key is refused locally with `UNKNOWN_SETTING` |
| Destination guard (exact keys, decoded like upstream) | `internal/tools/destination.go` | a new spelling/field for a dialled URL bypasses `CheckTarget` |
| Query allowlists and page sizes | `internal/tools/api.go` (`pageQuery`), per-tool filter maps, `limits.max_page_size` | an upstream-required or removed query parameter becomes a `400` or silently ignored |
| Envelope decode (`code: 0` success, string code error) | `internal/client/client.go` | every call fails `RESPONSE_SHAPE` |
| Idempotency key set (7 routes) | `internal/compat` `IdemKey` + client header handling | a write loses or gains a key guarantee |
| Role/version gate | `internal/policy/policy.go` (`Authorize`), `compat.ClassifyVersion` | a refused effect reaches upstream, or a supported one is blocked |
| Resource size cap (256 KiB JSON envelope) | `internal/tools/resources.go` | a resource returns invalid JSON |
| Secret handling (mask, artifact, no echo) | `internal/tools/*`, `internal/artifacts` | a secret leaks into `data`, journal or stderr |

Each row's evidence is either "unchanged by the diff, cited file" or a test name that
proves the adapter still holds. Add a test when the row is touched; do not reason about
it only in prose.

## 6. Fail-closed policy for unknown releases (do not relax)

* `ClassifyVersion` accepts an exact supported version, the same version with a `v`
  prefix, or that version plus non-empty `+build` metadata. A bare `+`, a prefix such
  as `2.0.0-rc.69x`, a range, a caret/tilde and a wildcard are `unknown`/`missing`.
* Unknown or missing means: reads are served; writes, probes and secret effects are
  refused locally with `UPSTREAM_VERSION_UNVERIFIED`. The result is cached for 60
  seconds per instance; there is no "assume latest" and no silent route probing.
* The tests that pin this are part of the gate, not optional:
  `TestClassifyVersion`, `TestFutureReleaseStaysBlocked`,
  `TestSupportedReleasesCarryAuditMetadata`, `TestUnlistedReleaseStillBlocksProxyWrite`,
  `TestUnknownVersionBlocksWritesButNotReads`.
* Never widen the match to make a call succeed. A supported-looking version that has no
  row is exactly the case this gate exists for.

## 7. Mandatory change tests

| Change class | Tests that must be added or updated |
|---|---|
| Route added/removed | `compat` table shape and `Count()`; `contracts` binding (tool or internal-only reason); regenerated `docs/coverage.md`; one tool-level call per new route |
| DTO member added | round-trip test proving verbatim forwarding; fingerprint stability; old-release rejection if the member is only valid on the new one |
| Error code added | client mapping test; tool error-code test; documentation of the code |
| New accepted input value | policy/validator test plus a tool-level test at the new version, and the refusal at the previous version |
| Idempotency change | `TestIdempotentRoutesAreExactlyTheDocumentedSeven`; client header test |
| Telemetry/usage/quota shape | read-completeness test plus a data-quality assertion (absent ≠ zero) |
| Data-plane only | no MCP test; say "source-inspection only" and cite the upstream test that covers it |
| Version acceptance | `TestClassifyVersion`, `TestFutureReleaseStaysBlocked`, metadata/evidence assertions, and the blocked-future tool test |

## 8. Add the audit entry

`internal/compat/table.go`:

```go
{
    Version:   "2.0.0-rc.69",
    Commit:    "55b7f69ba1c5ebda235cb80186dd881c78aa110f",
    AuditedAt: "2026-12-03",
    Kind:      "additive",
    Evidence:  "internal/control/http_routes.go sha256 d9e69058… identical to rc.67/rc.68, 93 routes at all three SHAs, 0 non-test control files changed; delta is https:// as an outbound proxy scheme (default :443 collapsed, path/query still rejected), image failover on explicit 429/503 and dependency/image bumps",
},
```

The evidence string is the durable record, so it must name: the inspected file, the
route sha256, the entry count, the non-test control file result, every additive
behaviour, and what the release still rejects. `TestSupportedReleasesCarryAuditMetadata`
fails if the string omits the file, the sha256 or the non-test wording, and
`Release`/`Count()` must stay at the transcribed table and 93.

Then:

```bash
go run ./cmd/gpt-load-mcp catalog > /tmp/coverage.new   # must equal docs/coverage.md
go test ./... && go vet ./... && gofmt -l .
```

## 9. CI gates (local and remote)

| Gate | Command | Pass condition |
|---|---|---|
| Format | `gofmt -l .` | empty |
| Vet | `go vet ./...` | exit 0 |
| Tests | `go test ./...` | exit 0 |
| Race | `go test -race ./...` | exit 0 |
| Schema budget | `go test ./internal/tools -run TestToolsListSchemaBudget` | 116 names, total ≤ 300,000 bytes, per-tool caps |
| Secrets | `bash scripts/secret-scan.sh` | scanner self-test fails on a generated token, then a clean full-history scan |
| Packaged stdio | `go test ./tests/stdio -v` | handshake, 116 tools, gates, fake API only |
| Installed binary | `GPTLOAD_MCP_BIN=~/.local/bin/gpt-load-mcp go test ./tests/stdio -run TestInstalledBinary` | read contract and schema hold on the installed build |
| Route coverage | `./dist/gpt-load-mcp catalog > "$RUNNER_TEMP/coverage.md"` | CI prints the confirmation line only; equality with `docs/coverage.md` is a local gate (§8), not a CI diff |
| Build reproducibility | two builds of the same clean committed tree, `sha256sum dist/gpt-load-mcp` | identical bytes within one tree/stamp state (`-trimpath`, no timestamps; see the VCS-stamp caveat below) |
| Doc counts | `grep -rn "109 of the 116\|109-of-116" docs README* skills \| grep -v compatibility-runbook.md` | no hit; the admin surface is 110 of 116 |

The last row is a checklist item, not a test: the 109 figure was stale (six
secret-scope tools are the only difference, 116 − 6 = 110). Re-grep after any role or
tool-count change.

**VCS-stamp caveat.** Go embeds `vcs.revision`, `vcs.modified` and the commit time in
the binary unless `-buildvcs=false`, and `-trimpath` does not remove them. Two builds
from the same tree state are byte-identical, but a build from a dirty working tree is
not reproducible from the published commit, and two different commits never match.
For a release artifact, build a clean checkout of the exact commit with
`CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.Version=<version>"` and check
`go version -m dist/gpt-load-mcp` reports that commit with `vcs.modified=false`; record
the commit in the release notes. Compare hashes only between builds of the same clean
commit.

## 10. Release workflow (manual signoff)

1. **Audit** in scratch; no repository file is written during steps 1–6.
2. **PR** containing exactly: the `table.go` row, the test changes from §7, the doc
   sweep (§11), and the evidence summary in the commit body.
3. **Gates** from §9 run by the author.
4. **Independent signoff**: a second maintainer re-runs §1–§4 (hash, diff
   classification, probes), confirms the delta matrix rows marked `R`, and records
   name/date/SHAs in the PR. A signature is not a rubber stamp: any dimension the
   signer did not reproduce is downgraded to `S`.
5. **Merge and build**; install with an atomic replace (`install -m 0755` to a temp
   path then `mv`, or `make build` + `install -m 0755 dist/gpt-load-mcp ~/.local/bin/`),
   so a running MCP session never sees a partial binary.
6. **Sync the portable skill** (`skills/gpt-load-mcp/SKILL.md` in-repo and the installed
   copy) with the version list, the admin count and any changed contract bullet.
7. **Post-install proof**: `gpt-load-mcp version` lists the new release; the
   installed-binary stdio test passes; `hermes mcp test gpt-load` reports 116 tools. A
   saved config plus a successful test is not session activation — say activation is
   pending until a new session or `/reload-mcp`.

Prohibited without separate authorization: pushing, tagging, releasing, publishing the
skill or binaries externally, editing a production config, restarting a service, or
adding a scheduled/CI job that accepts releases.

## 11. Doc sweep for a new entry

When the row lands, these must move or stay truthful:

| File | What changes |
|---|---|
| `docs/compatibility.md` | pinned table, decision paragraph, per-release additive section, model-profile/version notes |
| `CHANGELOG.md` | new `Unreleased` bullet with the evidence summary |
| `README.md`, `README.ru.md` | supported-upstream callout, CLI `version` sample output, status table — keep the pair in sync |
| `docs/security.md` | admin-callable count, scheme notes |
| `docs/architecture.md` | the `internal/compat` line |
| `skills/gpt-load-mcp/SKILL.md` | "Changed Contracts" bullet, version-sensitive tool notes |
| `internal/tools/*.go` comments | version-specific requirements (e.g. `models/profile`) |
| `tests/stdio/secret_role_test.go` | fixture version, so the packaged-binary test runs at the newest release |

Must **not** change for an additive entry: `compat.Count()` (93),
`internal/contracts/registry.go`, `docs/coverage.md`. A diff there means a route moved —
go back to §2.

## 12. If the audit fails

Do not add the row. Keep the release unknown (fail closed), write down the blocking
delta (route, DTO, error code, idempotency or adapter), and open a separate change: a
route transcription, a decoder fix, or a guard update. A version bump PR that also
changes behaviour is unreviewable and mixes two kinds of risk.

## 13. Evidence record template

```yaml
release: v2.0.0-rc.NN
commit: <40 hex>
published_at: <RFC3339>
route_file_sha256: <hex>
route_entries: 93
control_non_test_changed: 0
kind: additive | breaking | route-change
runtime_proven: [route hash, proxy validator A/B, control HTTP, MCP gate]
source_only: [DTO diff, error codes, telemetry payload, client-catalog value]
not_proven: [no live instance, no end-to-end proxy CONNECT]
tests_added: [Test…]
signoff: <maintainer> <date>
```

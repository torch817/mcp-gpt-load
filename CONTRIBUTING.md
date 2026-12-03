# Contributing

## Ground rules

* One route change per pull request. The route table is a contract, not a scraping
  target: transcribe from the pinned upstream source, never guess.
* Every new tool needs: a registry binding, a description that states its effect, an
  entry in the fake API if it touches upstream, and a test that proves the failure mode
  (denied role, partial result, timeout) — not only the happy path.
* Never widen `SupportedVersions` to a prefix or a range. A new release needs its own
  audit entry: follow [`docs/compatibility-runbook.md`](docs/compatibility-runbook.md).
* Do not add a generic `raw_request` tool, shell execution, database access or an
  implicit background job.
* Secrets never appear in fixtures, examples, logs or test output. Use synthetic values
  such as `sk-alpha-secret-1` and label them as synthetic.

## Layout

```
cmd/gpt-load-mcp/      serve / doctor / catalog / artifact / approve / plans
internal/client/       HTTP envelope, auth, idempotency keys, retries, redaction
internal/compat/       pinned route table, version classification
internal/contracts/    route → tool bindings, internal-only reasons
internal/policy/       roles, capabilities, destination policy
internal/artifacts/    owner-only artifact store
internal/journal/      plans and the mutation journal
internal/instances/    configured targets, version cache
internal/analytics/    usage math (integer nano-USD), reports
internal/tools/        typed MCP tools, resources, prompts
internal/fakeapi/      local stand-in for the control API (tests only)
tests/stdio/           packaged-binary handshake tests
```

## Checks

```bash
gofmt -l .            # must print nothing
go vet ./...
go test ./...
go test -race ./...
go build -trimpath -o dist/gpt-load-mcp ./cmd/gpt-load-mcp
./dist/gpt-load-mcp catalog   # must print the coverage confirmation
bash scripts/secret-scan.sh   # pinned gitleaks, self-test plus full-history scan
```

CI runs the same commands. A change that weakens a test to make it pass will be
rejected.

## Commit messages

`area: short imperative summary` plus a body that states the observed evidence for any
compatibility claim. Do not claim production readiness or upstream endorsement.

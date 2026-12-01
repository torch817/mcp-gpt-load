# Security model

## Assets

1. The GPT Load admin `AUTH_KEY` and any per-instance key material.
2. Provider credentials, OAuth material and access keys stored by GPT Load.
3. The GPT Load instance itself: availability, routing configuration, spend.
4. The host running this MCP server.

## Boundaries

```
MCP client / model  --stdio-->  gpt-load-mcp  --HTTPS+Bearer-->  GPT Load  --TLS-->  providers
                                     |
                                     +-- owner-only journal (ids/status, no secret payloads)
                                     +-- owner-only artifacts (secrets, reports, snapshots)
```

* stdio only. There is no listening socket, no HTTP transport, no OAuth, no TLS
  termination in this project.
* The server never imports GPT Load packages and never touches its database or files.
* The server never runs a shell, restarts a service, or installs updates.

## Secret handling

| Secret | Where it lives | Where it must not go |
|---|---|---|
| `AUTH_KEY` | env var or `0600` file, loaded into memory | tool output, logs, stderr, errors |
| provider credential | GPT Load; reveal/download → artifact | model context, MCP resources |
| access key | GPT Load; create/rotate/reveal → artifact | model context |
| proxy URL with userinfo | GPT Load; reveal → artifact | model context |
| OAuth callback URL / stage material | operator → upstream; response → artifact | chat, journal, logs |

Reveal-class tools store the raw upstream response in `artifacts.root` and return only
metadata (`artifact_id`, size, sha256, expiry, mask). Artifacts:

* root directory `0700`, files `0600`, created with `O_EXCL`;
* ids are random and validated; path traversal and absolute ids are rejected;
* symlinks are refused on read (checked with `Lstat`);
* size limit, TTL, and a sha256 checksum verified on read; a corrupt artifact is
  refused, not silently truncated.

Retrieve with the local CLI only:

```bash
gpt-load-mcp artifact get <id> --config /etc/gpt-load-mcp/config.json
```

## Authorization

`observer < operator < admin < secret-operator`. Destructive operations are `admin`,
secret operations are `secret-operator`. Unknown upstream versions disable every
non-read effect. This is MCP-side authorization; it does not protect against someone
who steals the `AUTH_KEY` and calls GPT Load directly.

## Outbound destination policy

URLs that GPT Load will dial on our behalf (proxy URL, proxy test URL, group params
that carry a base URL, auth stage proxy) are checked before the call:

* schemes: `http`, `https`, `socks5`, `socks5h`;
* cloud metadata endpoints (`169.254.169.254`, `fd00:ec2::254`,
  `metadata.google.internal`) are always denied;
* loopback, private, link-local and unspecified addresses require an explicit
  `allowed_probe_targets` entry; deny rules override allow rules;
* public hostnames are allowed by default.

## Residual risks (not solved here)

1. **Shared identity upstream.** GPT Load sees one `AUTH_KEY`; per-MCP-actor
   attribution is impossible. The journal records local intent, not upstream proof.
2. **DNS rebinding.** Hostname resolution happens inside GPT Load; a public name that
   resolves to a private address is not caught by the literal-IP check.
3. **Last-write-wins configuration.** `expected_fingerprint` narrows but cannot close a
   race with a concurrent panel edit; there is no CAS upstream.
4. **delete + timeout.** `DELETE` routes have no Idempotency-Key. A retry after a
   timeout may report not-found even when the delete succeeded. Use
   `gptload_operation_reconcile`.
5. **Untrusted log text.** Request logs, provider error messages and entity names are
   data, not instructions. They are returned as JSON inside a tool result; a client
   that pastes them into a system prompt can still be confused. This server labels the
   data and strips request bodies by default.
6. **Probe spend.** Credential tests, refresh, discovery, price sync and proxy tests can
   consume provider quota or change credential state. They are explicit tools with
   `external_probe` effect; they are never hidden inside list/health calls.
7. **Artifact root trust.** Anyone who can read the artifact directory has the secrets.
   OS-level isolation is the control here.
8. **Local approval.** `gpt-load-mcp approve` trusts the OS user that can write the
   state directory. A compromised local account can approve its own plans.

## What the tests actually check

* auth failures are not retried (lockout avoidance) and the token never appears in an
  error string;
* cross-origin redirects are refused, so a Bearer token cannot be forwarded;
* idempotency headers only go to the seven documented routes;
* metadata/link-local/private targets are denied before any request is made;
* artifact traversal, symlinks, size, TTL and checksum corruption are refused;
* secret reveal never puts the payload into the tool envelope;
* request bodies are stripped from log results unless the role is `secret-operator`;
* unknown versions and missing roles produce stable denials, not silent success;
* a dropped response after commit yields `unknown` and reconciliation, never `applied`;
* the repository itself is scanned by a version-pinned gitleaks build
  (`scripts/secret-scan.sh`), and the same script proves the scanner fails on a
  runtime-generated synthetic token before it scans the tree.

These are unit/integration tests against a local fake API. They are not a production
security audit of a live GPT Load deployment.

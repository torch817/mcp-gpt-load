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
                                     +-- owner-only journal (ids, statuses, typed plans)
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

### Plans and the journal

A change-set plan stores typed steps: ids, targets, the operation body and the
expected-before fingerprint. It is not a secret store. A step that overwrites an
existing object is refused at preview when its expected-before read fails or yields
no usable document (`PRECONDITION_READ_FAILED`), and apply refuses such a plan when
the fingerprint is missing (`PRECONDITION_UNAVAILABLE`); a create step has no earlier
object and needs no fingerprint. The store check is narrow and fail-closed: a step
body is refused at preview, and the store refuses again, when it contains

* a URL with userinfo in any string (proxy credentials, group `base_url`,
  `proxy_config` objects, `params` and `overrides` alike), or
* a non-empty value under a known credential key (`password`, `secret`, `api_key`,
  `auth_key`, `access_token`, `authorization`, `private_key` and similar).

Nothing is stripped: a plan that would carry one is rejected with `INVALID_STEP`, so
the operator sees why. This is not a general secret classifier — a credential hidden
in a differently named free-form value is not detected, which is why credential
import/reveal stays a direct tool call and never a change set.

Retention is bounded and enforced:

* plan files carry `expires_at`; an expired plan file is deleted only when the
  journal proves it settled (no running or unknown step, no unanswered apply claim)
  and the `journal.evidence_retention_hours` window after expiry has passed;
* `journal.max_plans` and `journal.max_plan_bytes` cap the store; at the cap with
  every plan still needed, admission fails (`JOURNAL_LIMIT`) instead of evicting
  evidence;
* the journal file is compacted at `journal.max_journal_bytes`, keeping every entry
  of an in-flight plan, the newest entry of each (plan, step) and recent history; if
  protected evidence alone exceeds the cap, appends fail (`JOURNAL_FULL`) rather
  than dropping it;
* a corrupt plan or journal record is an error (`PLAN_CORRUPT` /
  `JOURNAL_READ_FAILED`), never a silently skipped line; a corrupt plan file
  blocks plan admission until the operator inspects and removes it, and the `plans`
  CLI names it;
* plan files and the journal are opened with `O_NOFOLLOW` under `0700` directories
  with mode `0600`; plan writes and claims are `O_EXCL` and land by atomic rename;
* admission reserves room for at least one journal entry, so a full journal blocks
  a new preview instead of producing a plan whose apply cannot be recorded.

A plan file written by an older version that carries a proxy password is refused on
load (`PLAN_INSECURE`, without echoing the payload), reported by the `plans` CLI, and
deleted once it is expired and settled. An unresolved legacy plan is kept as
evidence. There is no migration that reads the payload out.

## Authorization

`observer < operator < admin < secret-operator`. Destructive operations are `admin`,
secret operations are `secret-operator`. Unknown upstream versions disable every
non-read effect. This is MCP-side authorization; it does not protect against someone
who steals the `AUTH_KEY` and calls GPT Load directly.

## Outbound destination policy

URLs that GPT Load will dial on our behalf (proxy URL, proxy test URL, group params
that carry a base URL, auth stage proxy, and the rc.67 global settings
`proxy_config.url`) are checked before the call:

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
* no step body type can put a URL userinfo or a known credential key into a plan
  file, and the plan store refuses one even when preview is bypassed;
* expired settled plans are retired, a running/unknown plan is kept, the plan and
  journal caps fail closed rather than evicting evidence, and a corrupt record is
  an error;
* two concurrent applies of one plan execute once, and a cancel cannot be admitted
  between an apply's check and its first write;
* a legacy plan file with a proxy password is refused with `PLAN_INSECURE` without
  its payload appearing in the error;
* secret reveal never puts the payload into the tool envelope;
* request bodies are stripped from log results unless the role is `secret-operator`;
* unknown versions and missing roles produce stable denials, not silent success;
* a dropped response after commit yields `unknown` and reconciliation, never `applied`;
* the repository itself is scanned by a version-pinned gitleaks build
  (`scripts/secret-scan.sh`), and the same script proves the scanner fails on a
  runtime-generated synthetic token before it scans the tree.

These are unit/integration tests against a local fake API. They are not a production
security audit of a live GPT Load deployment.

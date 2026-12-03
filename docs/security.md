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
  of an in-flight plan, every entry of a direct mutation whose latest phase is `intent`
  or `unknown`, the newest entry of each (plan, step) and recent history; if
  protected evidence alone exceeds the cap, appends fail (`JOURNAL_FULL`) rather
  than dropping it;
* a corrupt plan or journal record is an error (`PLAN_CORRUPT` /
  `JOURNAL_READ_FAILED`), never a silently skipped line; an unknown journal status is
  corrupt too, so a typo cannot turn an attempt into a silent no-op. A corrupt plan file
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

### Direct mutation journal

Every actual mutation carrier — JSON single calls, multipart stage imports, and the
secret reveal/download/export paths — goes through one boundary in `invoke`. After all
local gates (role, upstream version, destination guard, query clamp, idempotency-key
validation) and immediately before the request is sent, it appends a durable, fsynced
`intent` entry. It then appends exactly one terminal phase: `applied`, `failed` for a
definite refusal, or `unknown` with `may_have_applied` for a transport/5xx/undecodable
response. Reads and post-mutation readbacks take the same path but are not journaled.
If the intent cannot be written, nothing is sent. If the terminal phase cannot be
written, the call returns `OUTCOME_UNKNOWN` (never success) and the intent remains open
for compaction.

* The entry carries `mutation_id`, instance, tool, operation, sanitized path ids,
  `may_have_applied`, the idempotency key that was sent, a result hash, and artifact
  id/sha256 for secret carriers. It never stores request bodies, headers, secret values
  or upstream detail messages. Multipart files are recorded as name/size/sha256 only.
  External probes are not journaled because they do not persist configuration; the one
  exception is `model-prices.sync`, which writes price state and therefore goes through
  the same mutation boundary.
* The caller receives `meta.mutation_id` on success and `details.mutation_id` on failure.
  `gptload_operation_get` accepts `plan_id` or `mutation_id` (exactly one), and
  `gptload_operation_reconcile` accepts either. Direct reconcile is read-only: it uses
  the recorded sanitized target ids with the same recipes as plan reconcile, reports
  `unknown` when no recipe exists, appends one `mutation.reconcile` evidence entry, and
  never retries or repairs.
* Plan steps are correlated through the same boundary instead of the old step-level
  appends: a three-step apply records six step entries (intent + terminal per step) plus
  two `plan.apply` entries (the claim and the terminal summary). A pre-send refusal
  records one `failed` entry with the stable code and no upstream message.
* Journal schema is per-entry: legacy v1 lines are decoded with unknown fields refused;
  v2 lines carry `schema:2` and tolerate additive fields. The upgrade is one-way — back
  up `journal.jsonl` before the first v2 write; downgrade means restoring that backup.
  Compaction preserves the per-entry schema form and never drops unresolved direct mutations.

## Authorization

`observer < operator < admin < secret-operator`. Destructive operations are `admin`,
secret operations are `secret-operator`. `admin` is the minimum full-management role and
can call 110 of the 116 advertised tools; `secret-operator` reaches all 116, including
the six reveal/export/oauth-complete tools. The supported activation fixture is
`examples/config.secret-operator.example.json`; the shipped host config remains `admin`
until a separate node operation changes it. `operator` cannot delete objects, change
global settings (`gptload_settings_update`) or a group's channel, or delete access keys
and prices — group settings updates (`gptload_group_settings_update`) are operator-scope.
Tool listing is not role-filtered:
the server advertises all 116 names and gates the call. Unknown upstream versions disable
every non-read effect. This is MCP-side authorization; it does not protect against someone
who steals the `AUTH_KEY` and calls GPT Load directly.

GPT Load has no per-MCP-actor identity. Its two control principals are the `AUTH_KEY`
(full admin on every control route) and an access key (GET-only on seven self-scoped
control routes, plus a data-plane inference credential that spends quota and writes usage
logs). This server always presents the configured `AUTH_KEY`, so even an `observer`
deployment holds and sends the admin credential; the local role is a guard, not upstream
least privilege.

## Outbound destination policy

URLs that GPT Load will dial on our behalf (proxy URL, proxy test URL, group params
that carry a base URL, auth stage proxy, group `proxy` objects and the rc.67 global
settings `proxy_config`) are checked before the call:

* schemes: `http`, `https`, `socks5`, `socks5h`. An `https` proxy URL is accepted by
  this guard, but the upstream release must also accept it: rc.67/rc.68 answer
  `400 VALIDATION_FAILED`, rc.69 and later accept it;
* cloud metadata endpoints (`169.254.169.254`, `fd00:ec2::254`,
  `metadata.google.internal`, with or without a trailing dot) are always denied;
* loopback, private, link-local and unspecified addresses require an explicit
  `allowed_probe_targets` entry; deny rules override allow rules;
* public hostnames are allowed by default.

The guard decodes a destination the way rc.67 does. The group `proxy` object and
the settings `proxy_config` are `outboundproxy.Config` decoded through
`encoding/json`, whose struct matching is case-insensitive: `url`, `URL` and `uRl`
are one member. Two spellings of the same member in one object make the effective
destination depend on member order upstream, so the request is refused
(`INVALID_PARAMETER`) instead of guessed. A non-object, or a member of the wrong
type, is refused the same way. Nothing else in a body is scanned for URL text:
channel `params` are validated by rc.67 with exact keys, so only `base_url` and
`endpoint` are destinations there. `endpoint` is the `azure_openai` target (rc.67
copies it into `schemas.AzureKeyConfig.Endpoint` and dials it); it is checked
whenever present, including in a group settings step that replaces params without
naming its channel, because rc.67 rejects an unknown param key for every other
channel before any destination is used. A target written as an address literal is
also decoded in its alternate forms (`2852039166`, `0xA9FEA9FE`, octal,
one-to-three-part IPv4, an IPv6 zone identifier) before the hostname allow path;
this is literal parsing, not resolution.

`proxy_config.proxy_id` (and a group `proxy.proxy_id`) is a reference, not a URL.
rc.67 validates that the id exists and is enabled and resolves the URL from the
managed proxy catalog when the proxy is used. Before such a write this server reads
the catalog (`GET /proxies`, observer scope, `display_url` keeps scheme/host/port
and masks the password) and applies the same policy to the referenced URL. An
unknown, unreadable or disabled reference fails closed. This is a read-before-write
check, not a pin: an administrator can change the managed proxy, or write the same
reference out of band, between the check and the moment GPT Load dials it.

## Residual risks (not solved here)

1. **Shared identity upstream.** GPT Load sees one `AUTH_KEY`; per-MCP-actor
   attribution is impossible. The journal records local intent, not upstream proof.
2. **DNS rebinding.** Hostname resolution happens inside GPT Load. This server
   decodes address literals (including alternate spellings) but does not resolve
   names: a public name that answers with a private address is not caught, and a
   name can resolve differently for GPT Load than for any local resolver. The
   managed-proxy check reads the stored destination, not the address's answer.
3. **Last-write-wins configuration.** `expected_fingerprint` narrows but cannot close a
   race with a concurrent panel edit; there is no CAS upstream.
4. **Ambiguous write outcomes.** A transport failure, a timeout, a 5xx/408 or an
   undecodable success response after a write may still have committed. The server
   reports `OUTCOME_UNKNOWN` with `retryable: false`; on the seven routes that
   document an `Idempotency-Key` it reports the key that was sent so a retry can
   replay it (rc.67 replays the stored result for the same key and body, and
   conflicts on a different body). Every other write has no key: read the object
   back before retrying. `DELETE` is the common case — a retry after a timeout may
   report not-found even when the delete succeeded. Use
   `gptload_operation_reconcile` for plan steps.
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
9. **Managed proxy TOCTOU.** A `proxy_id` is validated against the catalog before the
   write, but the catalog row can be changed afterwards by another administrator or
   out of band, and rc.67 re-reads it at use time. Only a catalog-wide policy (not a
   request guard) would close that.

## What the tests actually check

* auth failures are not retried (lockout avoidance) and the token never appears in an
  error string;
* cross-origin redirects are refused, so a Bearer token cannot be forwarded;
* idempotency headers only go to the seven documented routes;
* metadata/link-local/private targets are denied before any request is made,
  including case-variant `URL`/`uRl` spellings, two-spelling collisions, malformed
  proxy configs, managed `proxy_id` references resolved through the catalog, and
  literal alternate address forms (`2852039166`, hex/octal, 1-3-part IPv4, IPv6
  zone, trailing-dot metadata names); unrelated nested values are not blocked;
* a group settings read that returns no usable document cannot produce a
  fingerprint: preview refuses, apply refuses, and no write is attempted;
* a failed write that may have committed is `OUTCOME_UNKNOWN`, non-retryable, and
  reports the key it sent on the seven keyed routes; a replay with that key does
  not duplicate the object, and an unkeyed write is never advertised as keyed;
* a refused destination write (direct, preview or crafted plan) makes zero non-GET
  requests;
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

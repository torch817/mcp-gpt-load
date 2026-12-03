// Package compat holds the pinned GPT Load control-surface contract.
//
// The table below is transcribed from internal/control/http_routes.go of
// tbphp/gpt-load v2.0.0-rc.67 (commit 92571e687fd7ce31f5f3a7cdb667c26181bc2499).
// rc.68 (commit eed3d7cb2d7f7f07c7b5592ebcec69f679853076) is accepted on the
// evidence that its control route table is byte-identical; it adds no route.
// rc.69 (commit 55b7f69ba1c5ebda235cb80186dd881c78aa110f) is accepted on the
// same route-table evidence plus one additive input (https as an outbound
// proxy scheme); it adds no route either. This is not an rc.67-only range: an
// upstream version without its own audit entry blocks writes until a
// maintainer re-audits the table.
package compat

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Release is the upstream release this table was transcribed from. It stays
// the audited route table even when a later release is accepted on evidence
// that its control route table is byte-identical.
const Release = "2.0.0-rc.67"

// ReleaseAudit records why an upstream release is accepted. Accepting a
// release is an audit entry, never a range: a new release needs its own row
// with the evidence inspected.
type ReleaseAudit struct {
	Version   string
	Commit    string
	AuditedAt string
	Kind      string
	Evidence  string
}

// SupportedReleases is the audited acceptance list, oldest first.
var SupportedReleases = []ReleaseAudit{
	{
		Version:   "2.0.0-rc.67",
		Commit:    "92571e687fd7ce31f5f3a7cdb667c26181bc2499",
		AuditedAt: "2026-11-24",
		Kind:      "transcribed",
		Evidence:  "route table transcribed from internal/control/http_routes.go; 93 controlRoute entries",
	},
	{
		Version:   "2.0.0-rc.68",
		Commit:    "eed3d7cb2d7f7f07c7b5592ebcec69f679853076",
		AuditedAt: "2026-11-27",
		Kind:      "additive",
		Evidence:  "internal/control/http_routes.go sha256 d9e69058cc969574279a9159ac186c7679629fcc4e49aab5fd711a042e8d3426 identical to rc.67, 93 routes at both SHAs; header_rules.default additive on settings/group detail and accepted on writes",
	},
	{
		Version:   "2.0.0-rc.69",
		Commit:    "55b7f69ba1c5ebda235cb80186dd881c78aa110f",
		AuditedAt: "2026-12-03",
		Kind:      "additive",
		Evidence:  "internal/control/http_routes.go sha256 d9e69058cc969574279a9159ac186c7679629fcc4e49aab5fd711a042e8d3426 identical to rc.67/rc.68, 93 routes at all three SHAs, 0 non-test control files changed; delta is https:// as an outbound proxy scheme (default :443 collapsed, path/query still rejected), image failover on explicit 429/503 and dependency/image bumps",
	},
}

// SupportedVersions lists accepted /api/system/info version strings.
var SupportedVersions = supportedVersionStrings()

func supportedVersionStrings() []string {
	out := make([]string, 0, len(SupportedReleases)*2)
	for _, r := range SupportedReleases {
		out = append(out, r.Version, "v"+r.Version)
	}
	return out
}

// SupportedVersionsWithoutPrefix returns the audited release versions without
// their v-prefixed alias, for human-readable version output.
func SupportedVersionsWithoutPrefix() []string {
	out := make([]string, 0, len(SupportedReleases))
	for _, r := range SupportedReleases {
		out = append(out, r.Version)
	}
	return out
}

// Effect describes what a call does outside this process.
type Effect string

const (
	EffectRead        Effect = "read"
	EffectMutation    Effect = "upstream_mutation"
	EffectDestructive Effect = "upstream_destructive"
	EffectExternal    Effect = "external_probe"
	EffectSecret      Effect = "secret_export"
	EffectLocal       Effect = "local"
)

// Scope is the minimum MCP role that may call the operation.
type Scope string

const (
	ScopeObserver Scope = "observer"
	ScopeOperator Scope = "operator"
	ScopeAdmin    Scope = "admin"
	ScopeSecret   Scope = "secret"
)

// Risk is an operator-facing severity label.
type Risk string

const (
	RiskLow      Risk = "low"
	RiskMedium   Risk = "medium"
	RiskHigh     Risk = "high"
	RiskCritical Risk = "critical"
)

// Operation is one upstream route entry.
type Operation struct {
	ID       string
	Method   string
	Path     string // relative to /api, ":param" placeholders
	Summary  string
	Family   string
	Effect   Effect
	Scope    Scope
	Risk     Risk
	IdemKey  bool // requires Idempotency-Key
	Retired  bool // route exists but always returns 404
	Internal string
}

// Secret reports whether the operation returns raw secrets.
func (o Operation) Secret() bool { return o.Effect == EffectSecret }

// Probe reports whether the call can leave the GPT Load process.
func (o Operation) Probe() bool { return o.Effect == EffectExternal }

// Write reports whether the call can mutate upstream state. Almost all writes
// are EffectMutation/EffectDestructive/EffectSecret; model-prices.sync is
// labelled an external probe but persists price state, so it is journaled too.
func (o Operation) Write() bool {
	return o.Effect == EffectMutation || o.Effect == EffectDestructive || o.Effect == EffectSecret || o.ID == "control.model-prices.sync"
}

// AmbiguousWrite reports whether a failed call may still have changed upstream
// state. A transport failure, a 5xx or an undecodable success response after a
// write was sent cannot prove the write did not commit, so such a failure must
// not be advertised as safely retryable. Reads, external probes and the
// secret-export routes (reveal/download) do not persist configuration.
func (o Operation) AmbiguousWrite() bool {
	if o.Method == "GET" {
		return false
	}
	switch o.Effect {
	case EffectMutation, EffectDestructive:
		return true
	case EffectSecret:
		path := o.Path
		return !strings.HasSuffix(path, "/reveal") &&
			!strings.HasSuffix(path, "/download") &&
			!strings.HasSuffix(path, "/download-all")
	}
	return false
}

func op(id, method, path, summary, family string, effect Effect, scope Scope, risk Risk, idem bool) Operation {
	return Operation{ID: id, Method: method, Path: path, Summary: summary, Family: family, Effect: effect, Scope: scope, Risk: risk, IdemKey: idem}
}

var table = []Operation{
	// Proxies (9)
	op("control.proxies.list", "GET", "/proxies", "List outbound proxies", "proxies", EffectRead, ScopeObserver, RiskLow, false),
	op("control.proxies.create", "POST", "/proxies", "Create an outbound proxy", "proxies", EffectMutation, ScopeOperator, RiskHigh, false),
	op("control.proxies.update", "PUT", "/proxies/:id", "Update an outbound proxy", "proxies", EffectMutation, ScopeOperator, RiskHigh, false),
	op("control.proxies.reveal", "POST", "/proxies/:id/reveal", "Reveal proxy URL with credentials", "proxies", EffectSecret, ScopeSecret, RiskCritical, false),
	op("control.proxies.impact", "POST", "/proxies/impact", "Preview proxy deletion impact", "proxies", EffectRead, ScopeObserver, RiskLow, false),
	op("control.proxies.batch", "POST", "/proxies/batch", "Batch proxy actions (delete goes here)", "proxies", EffectDestructive, ScopeAdmin, RiskCritical, false),
	op("control.proxies.import", "POST", "/proxies/import", "Import proxies from text", "proxies", EffectMutation, ScopeOperator, RiskHigh, false),
	op("control.proxies.test", "POST", "/proxies/:id/test", "Test a proxy against the test URL", "proxies", EffectExternal, ScopeOperator, RiskMedium, false),
	op("control.proxies.test-url", "PUT", "/proxies/test-url", "Update the global proxy test URL", "proxies", EffectMutation, ScopeAdmin, RiskCritical, false),

	// Auth session (1)
	op("control.auth.session", "GET", "/auth/session", "Describe the authenticated principal", "system", EffectRead, ScopeObserver, RiskLow, false),

	// Credential stages (7)
	op("control.credential-stages.authorize", "POST", "/credential-stages/authorizations", "Begin a staged OAuth/device authorization", "stages", EffectExternal, ScopeOperator, RiskHigh, false),
	op("control.credential-stages.import", "POST", "/credential-stages/import", "Import a credential into a stage", "stages", EffectMutation, ScopeOperator, RiskHigh, false),
	op("control.credential-stages.import-batch", "POST", "/credential-stages/import-batch", "Import credentials into stages in batch", "stages", EffectMutation, ScopeOperator, RiskHigh, false),
	op("control.credential-stages.get", "GET", "/credential-stages/:stage_id", "Get a credential stage status", "stages", EffectRead, ScopeObserver, RiskLow, false),
	op("control.credential-stages.oauth-callback", "POST", "/credential-stages/:stage_id/oauth-callback", "Complete an OAuth callback", "stages", EffectMutation, ScopeSecret, RiskCritical, false),
	op("control.credential-stages.device-poll", "POST", "/credential-stages/:stage_id/device-poll", "Poll a device authorization", "stages", EffectExternal, ScopeOperator, RiskMedium, false),
	op("control.credential-stages.cancel", "DELETE", "/credential-stages/:stage_id", "Cancel a credential stage", "stages", EffectMutation, ScopeOperator, RiskMedium, false),

	// Channels, models, catalog (7)
	op("control.channels.list", "GET", "/channels", "List channel descriptors", "models", EffectRead, ScopeObserver, RiskLow, false),
	op("control.models.list", "GET", "/models", "List project models", "models", EffectRead, ScopeObserver, RiskLow, false),
	op("control.models.client-catalog.get", "GET", "/models/client-catalog", "Get the client catalog", "models", EffectRead, ScopeObserver, RiskLow, false),
	op("control.models.client-catalog.preview", "POST", "/models/client-catalog/preview", "Preview a client catalog change", "models", EffectRead, ScopeObserver, RiskLow, false),
	op("control.models.client-catalog.update", "PUT", "/models/client-catalog", "Update the client catalog", "models", EffectMutation, ScopeOperator, RiskHigh, false),
	op("control.models.profile.get", "GET", "/models/profile", "Get client model profiles", "models", EffectRead, ScopeObserver, RiskLow, false),
	op("control.models.profile.update", "PUT", "/models/profile", "Update a client model profile", "models", EffectMutation, ScopeOperator, RiskMedium, false),

	// Model prices (8)
	op("control.model-prices.list", "GET", "/model-prices", "List model prices", "pricing", EffectRead, ScopeObserver, RiskLow, false),
	op("control.model-prices.detail", "GET", "/model-prices/:id", "Get one model price", "pricing", EffectRead, ScopeObserver, RiskLow, false),
	op("control.model-prices.sources", "GET", "/model-prices/sources", "List price sources", "pricing", EffectRead, ScopeObserver, RiskLow, false),
	op("control.model-prices.batch", "POST", "/model-prices/batch", "Batch model price update", "pricing", EffectMutation, ScopeOperator, RiskHigh, false),
	op("control.model-prices.sync", "POST", "/model-prices/sync", "Sync prices from external sources", "pricing", EffectExternal, ScopeAdmin, RiskHigh, false),
	op("control.model-prices.update", "PUT", "/model-prices/:id", "Update one model price", "pricing", EffectMutation, ScopeOperator, RiskMedium, false),
	op("control.model-prices.reset", "POST", "/model-prices/:id/reset", "Reset a model price override", "pricing", EffectMutation, ScopeOperator, RiskMedium, false),
	op("control.model-prices.delete", "DELETE", "/model-prices/:id", "Delete a model price override", "pricing", EffectDestructive, ScopeAdmin, RiskHigh, false),

	// Home and health (4)
	op("control.home", "GET", "/home", "Home dashboard", "diagnostics", EffectRead, ScopeObserver, RiskLow, false),
	op("control.home.subscription-accounts", "GET", "/home/subscription-accounts", "Subscription accounts summary", "diagnostics", EffectRead, ScopeObserver, RiskLow, false),
	op("control.home.statistics", "GET", "/home/statistics", "Home statistics", "diagnostics", EffectRead, ScopeObserver, RiskLow, false),
	op("control.health", "GET", "/health", "Authenticated runtime health", "diagnostics", EffectRead, ScopeObserver, RiskLow, false),

	// Logs, usage, route (4)
	op("control.logs.list", "GET", "/logs", "List request logs", "logs", EffectRead, ScopeObserver, RiskLow, false),
	op("control.logs.get", "GET", "/logs/:request_id", "Get one request log", "logs", EffectRead, ScopeObserver, RiskLow, false),
	op("control.usage", "GET", "/usage", "Usage aggregates", "analytics", EffectRead, ScopeObserver, RiskLow, false),
	op("control.route.inspect", "POST", "/route/inspect", "Explain the current routing snapshot", "routing", EffectRead, ScopeObserver, RiskLow, false),

	// Settings (4)
	op("control.settings.get", "GET", "/settings", "Get global settings", "settings", EffectRead, ScopeObserver, RiskLow, false),
	op("control.settings.request-redaction.validate", "POST", "/settings/request-redaction/validate", "Validate redaction rules", "settings", EffectRead, ScopeObserver, RiskLow, false),
	op("control.settings.request-redaction.preview", "POST", "/settings/request-redaction/preview", "Preview request redaction", "settings", EffectRead, ScopeObserver, RiskLow, false),
	op("control.settings.update", "PUT", "/settings", "Update global settings", "settings", EffectMutation, ScopeAdmin, RiskHigh, false),

	// System (2)
	op("control.system.info", "GET", "/system/info", "System and version info", "system", EffectRead, ScopeObserver, RiskLow, false),
	op("control.system.update", "GET", "/system/update", "Check for an available update", "system", EffectExternal, ScopeObserver, RiskLow, false),

	// Modern UI projections (8)
	op("control.modern.groups", "GET", "/modern/groups", "Modern groups projection", "modern", EffectRead, ScopeObserver, RiskLow, false),
	op("control.modern.access-keys", "GET", "/modern/access-keys", "Modern access keys projection", "modern", EffectRead, ScopeObserver, RiskLow, false),
	op("control.modern.groups.usage", "GET", "/modern/groups/usage", "Per-group usage projection", "modern", EffectRead, ScopeObserver, RiskLow, false),
	op("control.modern.credentials.options", "GET", "/modern/credentials/options", "Modern credential filter options", "modern", EffectRead, ScopeObserver, RiskLow, false),
	op("control.modern.credentials.list", "GET", "/modern/groups/:group_id/credentials", "Modern credential collection", "modern", EffectRead, ScopeObserver, RiskLow, false),
	op("control.modern.credentials.get", "GET", "/modern/groups/:group_id/credentials/:credential_id", "Modern credential detail", "modern", EffectRead, ScopeObserver, RiskLow, false),
	op("control.modern.credentials.rpm", "GET", "/modern/groups/:group_id/credentials/:credential_id/rpm", "Credential RPM peak", "modern", EffectRead, ScopeObserver, RiskLow, false),
	op("control.access-keys.rpm", "GET", "/access-keys/:id/rpm", "Access key RPM peak", "accesskeys", EffectRead, ScopeObserver, RiskLow, false),

	// Groups (11)
	op("control.groups.list", "GET", "/groups", "List groups (paginated collection)", "groups", EffectRead, ScopeObserver, RiskLow, false),
	op("control.groups.options", "GET", "/groups/options", "Valid group options", "groups", EffectRead, ScopeObserver, RiskLow, false),
	op("control.groups.get", "GET", "/groups/:group_id", "Get a group summary", "groups", EffectRead, ScopeObserver, RiskLow, false),
	op("control.groups.settings.get", "GET", "/groups/:group_id/settings", "Get group settings", "groups", EffectRead, ScopeObserver, RiskLow, false),
	op("control.groups.create", "POST", "/groups", "Create a group", "groups", EffectMutation, ScopeOperator, RiskHigh, true),
	op("control.groups.settings.update", "PUT", "/groups/:group_id/settings", "Update group settings", "groups", EffectMutation, ScopeOperator, RiskMedium, false),
	op("control.groups.channel.update", "PUT", "/groups/:group_id/channel", "Update a group channel", "groups", EffectMutation, ScopeAdmin, RiskHigh, false),
	op("control.groups.retired-update", "PUT", "/groups/:group_id", "Retired group update route (always 404)", "groups", EffectMutation, ScopeAdmin, RiskHigh, false),
	op("control.groups.models.get", "GET", "/groups/:group_id/models", "Get group models", "groups", EffectRead, ScopeObserver, RiskLow, false),
	op("control.groups.models.update", "PUT", "/groups/:group_id/models", "Update group models", "groups", EffectMutation, ScopeOperator, RiskMedium, false),
	op("control.groups.delete", "DELETE", "/groups/:group_id", "Delete a group", "groups", EffectDestructive, ScopeAdmin, RiskCritical, false),

	// Group credentials (18)
	op("control.group-credentials.list", "GET", "/groups/:group_id/credentials", "List credentials in a group", "credentials", EffectRead, ScopeObserver, RiskLow, false),
	op("control.group-credentials.download-all", "POST", "/groups/:group_id/credentials/download-all", "Export all group credentials", "credentials", EffectSecret, ScopeSecret, RiskCritical, false),
	op("control.group-credentials.detail", "GET", "/groups/:group_id/credentials/:credential_id", "Get one credential", "credentials", EffectRead, ScopeObserver, RiskLow, false),
	op("control.group-credentials.quota-history", "GET", "/groups/:group_id/credentials/:credential_id/quota-history", "Credential quota history", "credentials", EffectRead, ScopeObserver, RiskLow, false),
	op("control.group-credentials.observation-refresh", "POST", "/groups/:group_id/credentials/:credential_id/observation-refresh", "Refresh credential observation", "credentials", EffectMutation, ScopeOperator, RiskMedium, false),
	op("control.group-credentials.refresh", "POST", "/groups/:group_id/credentials/:credential_id/refresh", "Refresh credential against provider", "credentials", EffectExternal, ScopeOperator, RiskHigh, false),
	op("control.group-credentials.reset-credit-consume", "POST", "/groups/:group_id/credentials/:credential_id/reset-credits/consume", "Consume a reset credit (irreversible)", "credentials", EffectDestructive, ScopeAdmin, RiskCritical, true),
	op("control.group-credentials.reveal", "POST", "/groups/:group_id/credentials/:credential_id/reveal", "Reveal a credential secret", "credentials", EffectSecret, ScopeSecret, RiskCritical, false),
	op("control.group-credentials.download", "POST", "/groups/:group_id/credentials/:credential_id/download", "Download one credential secret", "credentials", EffectSecret, ScopeSecret, RiskCritical, false),
	op("control.group-credentials.update", "PUT", "/groups/:group_id/credentials/:credential_id", "Update a credential", "credentials", EffectMutation, ScopeOperator, RiskMedium, false),
	op("control.group-credentials.restore", "POST", "/groups/:group_id/credentials/:credential_id/restore", "Restore a credential from cooldown", "credentials", EffectMutation, ScopeOperator, RiskMedium, false),
	op("control.group-credentials.test", "POST", "/groups/:group_id/credentials/:credential_id/test", "Test a credential against the provider", "credentials", EffectExternal, ScopeOperator, RiskMedium, false),
	op("control.group-credentials.test-restore", "POST", "/groups/:group_id/credentials/:credential_id/test/restore", "Restore state after a test", "credentials", EffectMutation, ScopeOperator, RiskMedium, false),
	op("control.group-credentials.batch", "POST", "/groups/:group_id/credentials/batch", "Batch credential actions", "credentials", EffectDestructive, ScopeAdmin, RiskHigh, false),
	op("control.group-credentials.delete", "DELETE", "/groups/:group_id/credentials/:credential_id", "Delete a credential", "credentials", EffectDestructive, ScopeAdmin, RiskHigh, false),
	op("control.group-credentials.import", "POST", "/groups/:group_id/credentials/import", "Import credentials into a group", "credentials", EffectMutation, ScopeOperator, RiskHigh, true),
	op("control.group-credentials.connect.inspect", "POST", "/groups/:group_id/credentials/connect/inspect", "Inspect staged credential duplication", "credentials", EffectRead, ScopeObserver, RiskLow, false),
	op("control.group-credentials.connect", "POST", "/groups/:group_id/credentials/connect", "Connect staged credentials", "credentials", EffectMutation, ScopeOperator, RiskHigh, true),

	// Model discovery (2)
	op("control.group-models.discover", "POST", "/groups/:group_id/models/discover", "Discover models for a group", "models", EffectExternal, ScopeOperator, RiskMedium, false),
	op("control.models.discover", "POST", "/models/discover", "Discover models for a channel draft", "models", EffectExternal, ScopeOperator, RiskMedium, false),

	// Access keys (8)
	op("control.access-keys.list", "GET", "/access-keys", "List access keys (paginated collection)", "accesskeys", EffectRead, ScopeObserver, RiskLow, false),
	op("control.access-keys.options", "GET", "/access-keys/options", "Valid access key options", "accesskeys", EffectRead, ScopeObserver, RiskLow, false),
	op("control.access-keys.create", "POST", "/access-keys", "Create an access key (returns one-time secret)", "accesskeys", EffectSecret, ScopeOperator, RiskHigh, true),
	op("control.access-keys.reveal", "POST", "/access-keys/:id/reveal", "Reveal an access key secret", "accesskeys", EffectSecret, ScopeSecret, RiskCritical, false),
	op("control.access-keys.rotate", "POST", "/access-keys/:id/rotate", "Rotate an access key (returns new secret)", "accesskeys", EffectSecret, ScopeOperator, RiskHigh, true),
	op("control.access-keys.update", "PUT", "/access-keys/:id", "Update an access key", "accesskeys", EffectMutation, ScopeOperator, RiskMedium, true),
	op("control.access-keys.cost-limits.reset", "POST", "/access-keys/:id/cost-limits/reset", "Reset access key cost limit windows", "accesskeys", EffectMutation, ScopeOperator, RiskMedium, false),
	op("control.access-keys.delete", "DELETE", "/access-keys/:id", "Delete an access key", "accesskeys", EffectDestructive, ScopeAdmin, RiskHigh, false),
}

var internalOnly = map[string]string{
	"control.groups.retired-update":   "retired in rc.67: the route is registered but always returns 404; the supported mutations are groups.settings.update / groups.channel.update / groups.models.update",
	"control.modern.groups":           "modern UI projection superseded by control.groups.list; kept in the registry for drift audit only",
	"control.modern.access-keys":      "modern UI projection superseded by control.access-keys.list; kept in the registry for drift audit only",
	"control.modern.groups.usage":     "modern UI projection of per-group usage; control.usage + gptload_usage_summary cover the same data",
	"control.modern.credentials.list": "modern credential collection duplicates control.group-credentials.list with UI sort filters; canonical tool uses the classic contract",
	"control.modern.credentials.get":  "modern credential detail duplicates control.group-credentials.detail; canonical tool uses the classic contract",
}

func init() {
	for id, why := range internalOnly {
		for i := range table {
			if table[i].ID == id {
				table[i].Internal = why
			}
		}
	}
	for i := range table {
		// PUT /groups/:id is registered upstream but always answers 404. The
		// retired flag makes both the client and the policy refuse it locally.
		if table[i].ID == "control.groups.retired-update" {
			table[i].Retired = true
		}
	}
}

// All returns every registered operation, ordered by ID.
func All() []Operation {
	out := make([]Operation, len(table))
	copy(out, table)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Count returns the number of registered route entries.
func Count() int { return len(table) }

// Lookup finds an operation by ID.
func Lookup(id string) (Operation, bool) {
	for _, o := range table {
		if o.ID == id {
			return o, true
		}
	}
	return Operation{}, false
}

// MustLookup panics when the ID is not registered. It is used only for
// statically checked tool bindings.
func MustLookup(id string) Operation {
	o, ok := Lookup(id)
	if !ok {
		panic("compat: unknown operation " + id)
	}
	return o
}

// Resolve expands :params in the path template.
func (o Operation) Resolve(params map[string]string) (string, error) {
	path := o.Path
	for name, value := range params {
		path = strings.ReplaceAll(path, ":"+name, value)
	}
	if strings.Contains(path, ":") {
		return "", fmt.Errorf("operation %s: unresolved path parameters in %q", o.ID, path)
	}
	return path, nil
}

// PathParams lists the :param names of the route.
func (o Operation) PathParams() []string {
	var out []string
	for _, part := range strings.Split(o.Path, "/") {
		if strings.HasPrefix(part, ":") {
			out = append(out, strings.TrimPrefix(part, ":"))
		}
	}
	return out
}

// PublicPath returns the full path including the /api prefix.
func (o Operation) PublicPath(params map[string]string) (string, error) {
	p, err := o.Resolve(params)
	if err != nil {
		return "", err
	}
	return "/api" + p, nil
}

// VersionStatus classifies an upstream version string.
type VersionStatus string

const (
	VersionSupported VersionStatus = "supported"
	VersionUnknown   VersionStatus = "unknown"
	VersionMissing   VersionStatus = "missing"
)

// ClassifyVersion compares an upstream version with the verified release.
func ClassifyVersion(version string) VersionStatus {
	v := strings.TrimSpace(version)
	if v == "" {
		return VersionMissing
	}
	for _, supported := range SupportedVersions {
		if v == supported {
			return VersionSupported
		}
	}
	// Accept build metadata suffixes like "2.0.0-rc.67+dirty" only when the
	// release prefix matches exactly and the metadata is non-empty. A bare "+"
	// is not build metadata and stays unknown, as does any range or wildcard.
	for _, supported := range SupportedVersions {
		if strings.HasPrefix(v, supported+"+") && len(v) > len(supported)+1 {
			return VersionSupported
		}
	}
	return VersionUnknown
}

// VersionID is a compact identifier used in capability reports.
func VersionID() string { return Release }

// ParseUintParam validates an upstream numeric path/id value.
func ParseUintParam(name, raw string) (uint64, error) {
	if raw == "" || strings.HasPrefix(raw, "0") && raw != "0" {
		return 0, fmt.Errorf("%s must be a canonical positive integer", name)
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || v == 0 {
		return 0, fmt.Errorf("%s must be a canonical positive integer", name)
	}
	return v, nil
}

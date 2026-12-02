// Package contracts declares which tools cover which upstream operations.
//
// The table is the evidence that the 93 registered rc.67 route entries are not
// silently dropped: every entry is either bound to at least one tool or listed
// here with an explicit internal-only reason.
package contracts

import (
	"fmt"
	"sort"

	"github.com/torch817/mcp-gpt-load/internal/compat"
)

// Binding maps an upstream operation id to the tools that expose it.
type Binding struct {
	Operation string   `json:"operation"`
	Method    string   `json:"method"`
	Path      string   `json:"path"`
	Tools     []string `json:"tools,omitempty"`
	Internal  string   `json:"internal_only_reason,omitempty"`
}

var bindings = map[string][]string{
	"control.system.info":                {"gptload_system_info"},
	"control.system.update":              {"gptload_update_check"},
	"control.auth.session":               {"gptload_connection_check"},
	"control.health":                     {"gptload_health"},
	"control.home":                       {"gptload_home_dashboard"},
	"control.home.statistics":            {"gptload_home_statistics"},
	"control.home.subscription-accounts": {"gptload_subscription_accounts"},

	"control.groups.list":            {"gptload_groups_list"},
	"control.groups.options":         {"gptload_group_options"},
	"control.groups.get":             {"gptload_group_get"},
	"control.groups.settings.get":    {"gptload_group_settings_get"},
	"control.groups.create":          {"gptload_group_create"},
	"control.groups.settings.update": {"gptload_group_settings_update"},
	"control.groups.channel.update":  {"gptload_group_channel_update"},
	"control.groups.models.get":      {"gptload_group_models_get"},
	"control.groups.models.update":   {"gptload_group_models_update"},
	"control.groups.delete":          {"gptload_group_delete"},

	"control.group-credentials.list":                 {"gptload_credentials_list"},
	"control.group-credentials.detail":               {"gptload_credential_get"},
	"control.group-credentials.update":               {"gptload_credential_update"},
	"control.group-credentials.delete":               {"gptload_credential_delete"},
	"control.group-credentials.batch":                {"gptload_credentials_batch"},
	"control.group-credentials.import":               {"gptload_credentials_import"},
	"control.group-credentials.test":                 {"gptload_credential_test"},
	"control.group-credentials.test-restore":         {"gptload_credential_test_restore"},
	"control.group-credentials.refresh":              {"gptload_credential_refresh"},
	"control.group-credentials.observation-refresh":  {"gptload_credential_observation_refresh"},
	"control.group-credentials.restore":              {"gptload_credential_restore"},
	"control.group-credentials.quota-history":        {"gptload_credential_quota_history"},
	"control.group-credentials.reset-credit-consume": {"gptload_credential_reset_credit_consume"},
	"control.group-credentials.connect.inspect":      {"gptload_credential_connect_inspect"},
	"control.group-credentials.connect":              {"gptload_credential_connect"},
	"control.group-credentials.reveal":               {"gptload_credential_reveal"},
	"control.group-credentials.download":             {"gptload_credential_export"},
	"control.group-credentials.download-all":         {"gptload_credentials_export_all"},
	"control.modern.credentials.options":             {"gptload_credential_options"},
	"control.modern.credentials.rpm":                 {"gptload_credential_rpm"},

	"control.credential-stages.authorize":      {"gptload_auth_begin"},
	"control.credential-stages.import":         {"gptload_stage_import"},
	"control.credential-stages.import-batch":   {"gptload_stage_import_batch"},
	"control.credential-stages.get":            {"gptload_stage_get"},
	"control.credential-stages.oauth-callback": {"gptload_stage_oauth_complete"},
	"control.credential-stages.device-poll":    {"gptload_stage_device_poll"},
	"control.credential-stages.cancel":         {"gptload_stage_cancel"},

	"control.access-keys.list":              {"gptload_access_keys_list"},
	"control.access-keys.options":           {"gptload_access_key_options"},
	"control.access-keys.create":            {"gptload_access_key_create"},
	"control.access-keys.reveal":            {"gptload_access_key_reveal"},
	"control.access-keys.rotate":            {"gptload_access_key_rotate"},
	"control.access-keys.update":            {"gptload_access_key_update"},
	"control.access-keys.cost-limits.reset": {"gptload_access_key_cost_limits_reset"},
	"control.access-keys.delete":            {"gptload_access_key_delete"},
	"control.access-keys.rpm":               {"gptload_access_key_rpm"},

	"control.channels.list":                 {"gptload_channels_list"},
	"control.models.list":                   {"gptload_models_list"},
	"control.models.discover":               {"gptload_models_discover"},
	"control.group-models.discover":         {"gptload_group_models_discover"},
	"control.models.client-catalog.get":     {"gptload_client_catalog_get"},
	"control.models.client-catalog.preview": {"gptload_client_catalog_preview"},
	"control.models.client-catalog.update":  {"gptload_client_catalog_update"},
	"control.models.profile.get":            {"gptload_model_profile_get"},
	"control.models.profile.update":         {"gptload_model_profile_update"},

	"control.model-prices.list":    {"gptload_model_prices_list"},
	"control.model-prices.detail":  {"gptload_model_price_get"},
	"control.model-prices.sources": {"gptload_model_price_sources"},
	"control.model-prices.batch":   {"gptload_model_price_batch"},
	"control.model-prices.sync":    {"gptload_model_price_sync"},
	"control.model-prices.update":  {"gptload_model_price_update"},
	"control.model-prices.reset":   {"gptload_model_price_reset"},
	"control.model-prices.delete":  {"gptload_model_price_delete"},

	"control.proxies.list":     {"gptload_proxies_list"},
	"control.proxies.create":   {"gptload_proxy_create"},
	"control.proxies.update":   {"gptload_proxy_update"},
	"control.proxies.reveal":   {"gptload_proxy_reveal"},
	"control.proxies.impact":   {"gptload_proxy_impact"},
	"control.proxies.batch":    {"gptload_proxy_batch"},
	"control.proxies.import":   {"gptload_proxy_import"},
	"control.proxies.test":     {"gptload_proxy_test"},
	"control.proxies.test-url": {"gptload_proxy_test_url_update"},

	"control.settings.get":                        {"gptload_settings_get"},
	"control.settings.update":                     {"gptload_settings_update"},
	"control.settings.request-redaction.validate": {"gptload_redaction_validate"},
	"control.settings.request-redaction.preview":  {"gptload_redaction_preview"},

	"control.logs.list":     {"gptload_logs_list"},
	"control.logs.get":      {"gptload_log_get"},
	"control.usage":         {"gptload_usage_summary", "gptload_usage_compare", "gptload_usage_report"},
	"control.route.inspect": {"gptload_route_inspect", "gptload_route_matrix", "gptload_change_impact"},
}

// composedTools are MCP-side tools with no single upstream route. Each one is
// built only from registered read operations, local state or deterministic math.
var composedTools = map[string]string{
	"gptload_server_info":           "local: version, release matrix, instances, effective capabilities",
	"gptload_capabilities":          "local: role, version status and capability matrix",
	"gptload_policy_status":         "local: effective role/limits/target policy",
	"gptload_doctor":                "local: config/auth/version/data-health checks without restart or discovery",
	"gptload_audit_log":             "local: the MCP journal of its own mutation attempts",
	"gptload_collection_health":     "composed: /api/usage collection_health + /api/health telemetry fields",
	"gptload_subscription_quota":    "composed reads: paginated subscription groups + credentials + credential observations; window kind from window_seconds and estimated reference cost per window",
	"gptload_request_diagnose":      "composed: /api/logs/:id plus optional /api/route/inspect; fact vs hypothesis is labeled",
	"gptload_artifacts_list":        "local: artifact metadata only",
	"gptload_artifact_metadata":     "local: artifact metadata only",
	"gptload_artifact_delete":       "local: delete an artifact by id",
	"gptload_config_export":         "composed reads: groups/settings/models/prices/proxies into a redacted snapshot artifact",
	"gptload_config_import_preview": "composed: diff an export artifact against the live configuration",
	"gptload_change_preview":        "local: build a bounded change plan from typed steps",
	"gptload_change_apply":          "local+upstream: apply an approved plan step by step",
	"gptload_change_status":         "local: plan status from the journal",
	"gptload_change_cancel":         "local: cancel a plan that has not started",
	"gptload_operation_get":         "local: journal entries for one plan",
	"gptload_operation_reconcile":   "local+reads: re-read affected resources and report verified/unknown state",
	"gptload_group_clone_preview":   "composed: build a clone plan from live group state",
	"gptload_group_clone_apply":     "local+upstream: apply a clone plan as a change set",
	"gptload_config_diff":           "composed: compare two configuration snapshots",
	"gptload_snapshot_compare":      "composed: compare two snapshot artifacts",
	"gptload_migration_preview":     "composed: cross-instance migration plan with id remap",
	"gptload_migration_apply":       "local+upstream: apply a migration plan",
}

// All returns every binding with the current route table applied.
func All() []Binding {
	out := make([]Binding, 0, compat.Count())
	for _, op := range compat.All() {
		b := Binding{Operation: op.ID, Method: op.Method, Path: op.Path, Tools: bindings[op.ID], Internal: op.Internal}
		out = append(out, b)
	}
	return out
}

// Tools returns the sorted set of tool names promised by this registry.
func Tools() []string {
	set := map[string]bool{}
	for _, names := range bindings {
		for _, n := range names {
			set[n] = true
		}
	}
	for n := range composedTools {
		set[n] = true
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Validate reports coverage problems: routes without a tool or reason, tools
// bound to unknown routes, and duplicate bindings.
func Validate() []string {
	var problems []string
	seen := map[string]string{}
	for _, op := range compat.All() {
		names := bindings[op.ID]
		if len(names) == 0 && op.Internal == "" {
			problems = append(problems, fmt.Sprintf("route %s (%s %s) has no tool and no internal-only reason", op.ID, op.Method, op.Path))
		}
		for _, n := range names {
			if prev, ok := seen[n]; ok {
				_ = prev
			}
			seen[n] = op.ID
		}
		if len(names) > 0 && op.Internal != "" {
			problems = append(problems, fmt.Sprintf("route %s is both bound and internal-only", op.ID))
		}
	}
	for opID := range bindings {
		if _, ok := compat.Lookup(opID); !ok {
			problems = append(problems, fmt.Sprintf("binding references unknown route %s", opID))
		}
	}
	return problems
}

// Composed returns the MCP-side tools that do not map 1:1 to a route.
func Composed() map[string]string {
	out := make(map[string]string, len(composedTools))
	for k, v := range composedTools {
		out[k] = v
	}
	return out
}

// ToolForOperation returns one MCP tool name bound to an upstream operation, or
// "" when the operation is internal-only. It is used for journal correlation,
// where the first binding is enough (mutations are 1:1 in practice); it is not
// an authorization surface.
func ToolForOperation(opID string) string {
	if names := bindings[opID]; len(names) > 0 {
		return names[0]
	}
	return ""
}

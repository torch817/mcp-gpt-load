package tools

import (
	"context"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// settingsKeys is the documented rc.67 settings surface. Unknown keys are
// rejected locally so a typo cannot silently become a no-op.
var settingsKeys = map[string]bool{
	"error_rules": true, "global_concurrency_limit": true,
	"default_access_key_concurrency_limit": true, "default_group_concurrency_limit": true,
	"request_redaction": true, "jev": true, "request_audit": true, "auto_model": true,
	"first_byte_timeout": true, "request_timeout": true, "stream_idle_timeout": true,
	"header_rules": true, "cors": true, "response_header_rules": true, "retry_count": true,
	"route_strategy": true, "blacklist_threshold": true, "affinity_enabled": true,
	"codex_live_mode": true, "responses_websocket_enabled": true, "empty_response_retry": true,
	"affinity_ttl": true, "affinity_capacity": true, "validation_interval": true,
	"request_log_retention_days": true, "models_dev_auto_sync_enabled": true, "proxy_config": true,
}

func (a *API) settingsGet(ctx context.Context, in InstanceIn) (Envelope, error) {
	env, err := a.read(ctx, in.InstanceID, "control.settings.get", nil, nil)
	if err != nil {
		return Envelope{}, err
	}
	if problem := settingsValuesProblem(env.RawData()); problem != "" {
		return Envelope{}, toolErr("RESPONSE_SHAPE", "the global settings read returned no usable values document: %s", problem)
	}
	env.Completeness = &Completeness{Scope: "settings", Partial: false,
		DataQuality: []string{"fingerprint computed over the values document; pass it as expected_fingerprint to detect concurrent edits"}}
	env.Meta = mergeMeta(env.Meta, map[string]string{"fingerprint": fingerprintOf(env.RawData(), "values")})
	return *env, nil
}

type SettingsUpdateIn struct {
	InstanceID          string         `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Settings            map[string]any `json:"settings" jsonschema:"keyed partial settings document; only the supplied keys are written"`
	ExpectedFingerprint string         `json:"expected_fingerprint,omitempty" jsonschema:"fingerprint from gptload_settings_get; refuses a stale write when it differs"`
}

func (a *API) settingsUpdate(ctx context.Context, in SettingsUpdateIn) (Envelope, error) {
	if len(in.Settings) == 0 {
		return Envelope{}, toolErr("INVALID_PARAMETER", "settings must contain at least one key")
	}
	var unknown []string
	for k := range in.Settings {
		if !settingsKeys[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return Envelope{}, &ToolError{Code: "UNKNOWN_SETTING",
			Message: "settings contains keys that are not part of the rc.67 settings surface",
			Details: mustJSON(map[string]any{"unknown": unknown})}
	}
	if in.ExpectedFingerprint != "" {
		current, err := a.read(ctx, in.InstanceID, "control.settings.get", nil, nil)
		if err != nil {
			return Envelope{}, err
		}
		if problem := settingsValuesProblem(current.RawData()); problem != "" {
			return Envelope{}, toolErr("PRECONDITION_UNAVAILABLE",
				"the global settings read returned no usable values document to compare against expected_fingerprint: %s", problem)
		}
		got := fingerprintOf(current.RawData(), "values")
		if got != in.ExpectedFingerprint {
			return Envelope{}, &ToolError{Code: "PRECONDITION_FAILED",
				Message: "settings changed since the fingerprint was taken",
				Details: mustJSON(map[string]string{"expected": in.ExpectedFingerprint, "observed": got})}
		}
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.settings.update", nil, map[string]any{"settings": in.Settings}, "", "control.settings.get", nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings,
		"upstream settings writes are last-write-wins across administrators; the fingerprint check narrows but does not close that race")
	return *env, nil
}

type RedactionValidateIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Rules      any    `json:"rules" jsonschema:"redaction rule array exactly as accepted by rc.67"`
}

func (a *API) redactionValidate(ctx context.Context, in RedactionValidateIn) (Envelope, error) {
	if in.Rules == nil {
		return Envelope{}, toolErr("INVALID_PARAMETER", "rules is required")
	}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.settings.request-redaction.validate", nil, map[string]any{"rules": in.Rules}, "")
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

type RedactionPreviewIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Rules      any    `json:"rules" jsonschema:"redaction rule array"`
	Text       string `json:"text" jsonschema:"sample text to redact; use a synthetic sample, never a production request body"`
}

func (a *API) redactionPreview(ctx context.Context, in RedactionPreviewIn) (Envelope, error) {
	if in.Rules == nil {
		return Envelope{}, toolErr("INVALID_PARAMETER", "rules is required")
	}
	if strings.TrimSpace(in.Text) == "" {
		return Envelope{}, toolErr("INVALID_PARAMETER", "text is required")
	}
	if len(in.Text) > 64*1024 {
		return Envelope{}, toolErr("LIMIT_EXCEEDED", "redaction preview text is limited to 64 KiB")
	}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.settings.request-redaction.preview", nil, map[string]any{"rules": in.Rules, "text": in.Text}, "")
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings,
		"the sample text leaves this process and goes to GPT Load; this tool cannot un-send it",
		"preview output is a transformation of the sample, not a proof that no other field leaks")
	return *env, nil
}

func RegisterSettings(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_settings_get", Title: "Get global settings",
		Description: "Return global settings with a values fingerprint for optimistic concurrency.",
		Annotations: readOnly(),
	}, a.settingsGet)
	add(s, &mcp.Tool{
		Name: "gptload_settings_update", Title: "Update global settings",
		Description: "Write a keyed partial settings document. Unknown keys are rejected locally; expected_fingerprint narrows the last-write-wins race.",
		Annotations: mutating(false, false),
	}, a.settingsUpdate)
	add(s, &mcp.Tool{
		Name: "gptload_redaction_validate", Title: "Validate redaction rules",
		Description: "Ask GPT Load to validate a redaction rule set without applying it.",
		Annotations: readOnly(),
	}, a.redactionValidate)
	add(s, &mcp.Tool{
		Name: "gptload_redaction_preview", Title: "Preview redaction",
		Description: "Preview redaction on a synthetic sample. Real request bodies must not be sent to the model.",
		Annotations: readOnly(),
	}, a.redactionPreview)
	return []string{"gptload_settings_get", "gptload_settings_update", "gptload_redaction_validate", "gptload_redaction_preview"}
}

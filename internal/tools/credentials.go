package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/artifacts"
	"github.com/torch817/mcp-gpt-load/internal/compat"
)

type CredentialsListIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID    uint64 `json:"group_id" jsonschema:"GPT Load group id"`
	Q          string `json:"q,omitempty" jsonschema:"search text"`
	Status     string `json:"status,omitempty" jsonschema:"one of available|cooldown|blacklisted|disabled"`
	Page       int    `json:"page,omitempty" jsonschema:"1-based page"`
	PageSize   int    `json:"page_size,omitempty" jsonschema:"one of 20|50|100 (upstream rejects other values)"`
}

func (a *API) credentialsList(ctx context.Context, in CredentialsListIn) (Envelope, error) {
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	pageSize, err := a.credentialPageSizeFor(in.PageSize)
	if err != nil {
		return Envelope{}, err
	}
	q := pageQuery(in.Page, pageSize, 0, map[string]string{
		"q": in.Q, "status": in.Status,
	})
	env, err := a.read(ctx, in.InstanceID, "control.group-credentials.list", p, q)
	if err != nil {
		return Envelope{}, err
	}
	var coll struct {
		ObservedAtMS int64      `json:"observed_at_ms"`
		Summary      any        `json:"summary"`
		Items        []any      `json:"items"`
		Pagination   Pagination `json:"pagination"`
	}
	if err := json.Unmarshal(env.RawData(), &coll); err != nil {
		return Envelope{}, toolErr("RESPONSE_SHAPE", "credential collection does not match rc.67: %s", err.Error())
	}
	env.Pagination = &coll.Pagination
	env.Completeness = collectionCompleteness("credentials", len(coll.Items), coll.Pagination, pageSize)
	return *env, nil
}

// credentialPageSizeFor returns a page size the credential collection route
// accepts. rc.67 accepts exactly 20, 50 and 100; a local limit below 20 cannot
// be expressed and is refused locally instead of sending an invalid value.
func (a *API) credentialPageSizeFor(requested int) (int, error) {
	limit := a.Config.Limits.MaxPageSize
	if limit <= 0 {
		limit = 100
	}
	target := 50 // the upstream default when page_size is omitted
	if requested > 0 {
		target = 100
		for _, candidate := range []int{20, 50, 100} {
			if requested <= candidate {
				target = candidate
				break
			}
		}
	}
	if target <= limit {
		return target, nil
	}
	for _, candidate := range []int{100, 50, 20} {
		if candidate <= limit {
			return candidate, nil
		}
	}
	return 0, toolErr("LIMIT_EXCEEDED",
		"limits.max_page_size is %d, but GPT Load credential collections accept only 20, 50 or 100; raise the limit to at least 20", limit)
}

func (a *API) credentialGet(ctx context.Context, in CredentialIn) (Envelope, error) {
	p, err := credentialParams(in.GroupID, in.CredentialID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.read(ctx, in.InstanceID, "control.group-credentials.detail", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	warnings, err := augmentCredentialDetail(env)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, warnings...)
	return *env, nil
}

type CredentialUpdateIn struct {
	InstanceID   string  `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID      uint64  `json:"group_id" jsonschema:"GPT Load group id"`
	CredentialID uint64  `json:"credential_id" jsonschema:"credential id"`
	Name         *string `json:"name,omitempty" jsonschema:"display name"`
	Status       *string `json:"status,omitempty" jsonschema:"active or disabled"`
	WeightManual *int    `json:"weight_manual,omitempty" jsonschema:"manual routing weight"`
	Proxy        any     `json:"proxy,omitempty" jsonschema:"proxy config: {mode: inherit|direct|custom|environment, url?, proxy_id?}"`
}

func (a *API) credentialUpdate(ctx context.Context, in CredentialUpdateIn) (Envelope, error) {
	p, err := credentialParams(in.GroupID, in.CredentialID)
	if err != nil {
		return Envelope{}, err
	}
	body := map[string]any{}
	if in.Name != nil {
		body["name"] = *in.Name
	}
	if in.Status != nil {
		if *in.Status != "active" && *in.Status != "disabled" {
			return Envelope{}, toolErr("INVALID_PARAMETER", "status must be active or disabled")
		}
		body["status"] = *in.Status
	}
	if in.WeightManual != nil {
		body["weight_manual"] = *in.WeightManual
	}
	if in.Proxy != nil {
		body["proxy"] = in.Proxy
	}
	if len(body) == 0 {
		return Envelope{}, toolErr("INVALID_PARAMETER", "no credential field supplied")
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.group-credentials.update", p, body, "", "control.group-credentials.detail", p)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

type CredentialDeleteIn struct {
	InstanceID   string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID      uint64 `json:"group_id" jsonschema:"GPT Load group id"`
	CredentialID uint64 `json:"credential_id" jsonschema:"credential id"`
	ConfirmMask  string `json:"confirm_mask" jsonschema:"mask of the credential as returned by the list/get call; proves the target"`
}

func (a *API) credentialDelete(ctx context.Context, in CredentialDeleteIn) (Envelope, error) {
	p, err := credentialParams(in.GroupID, in.CredentialID)
	if err != nil {
		return Envelope{}, err
	}
	current, err := a.read(ctx, in.InstanceID, "control.group-credentials.detail", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	if mask := credentialMask(current.RawData()); mask != in.ConfirmMask {
		return Envelope{}, toolErr("CONFIRMATION_MISMATCH", "confirm_mask does not match the live credential mask; delete refused")
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.group-credentials.delete", p, nil, "", "", nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "credential deletion is destructive and is not restored by this server")
	return *env, nil
}

type CredentialsBatchIn struct {
	InstanceID    string   `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID       uint64   `json:"group_id" jsonschema:"GPT Load group id"`
	Action        string   `json:"action" jsonschema:"enable|disable|delete|restore"`
	CredentialIDs []uint64 `json:"credential_ids,omitempty" jsonschema:"explicit credential ids; required unless scope=all"`
	Scope         string   `json:"scope,omitempty" jsonschema:"only \"all\" is supported by rc.67 and it requires explicit operator intent"`
}

func (a *API) credentialsBatch(ctx context.Context, in CredentialsBatchIn) (Envelope, error) {
	switch in.Action {
	case "enable", "disable", "delete", "restore":
	default:
		return Envelope{}, toolErr("INVALID_PARAMETER", "action must be enable, disable, delete or restore")
	}
	if len(in.CredentialIDs) == 0 && in.Scope != "all" {
		return Envelope{}, toolErr("INVALID_PARAMETER", "credential_ids is required unless scope=all")
	}
	if len(in.CredentialIDs) > a.Config.Limits.MaxBatch {
		return Envelope{}, toolErr("LIMIT_EXCEEDED", "at most %d credential ids per batch", a.Config.Limits.MaxBatch)
	}
	if in.Scope != "" && in.Scope != "all" {
		return Envelope{}, toolErr("INVALID_PARAMETER", "scope must be \"all\" when supplied")
	}
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	body := map[string]any{"action": in.Action}
	if len(in.CredentialIDs) > 0 {
		body["credential_ids"] = in.CredentialIDs
	}
	if in.Scope != "" {
		body["scope"] = in.Scope
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.group-credentials.batch", p, body, "", "", nil)
	if err != nil {
		return Envelope{}, err
	}
	if in.Action == "delete" {
		env.Warnings = append(env.Warnings, "batch delete is destructive and not reversible")
	}
	if in.Scope == "all" {
		env.Warnings = append(env.Warnings, "scope=all affects every credential in the group, including ones created after this plan")
	}
	return *env, nil
}

type CredentialsImportIn struct {
	InstanceID     string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID        uint64 `json:"group_id" jsonschema:"GPT Load group id"`
	Credentials    string `json:"credentials" jsonschema:"newline-separated credential values; never echoed in the result"`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"optional UUID v4; reuse to retry the same import"`
}

func (a *API) credentialsImport(ctx context.Context, in CredentialsImportIn) (Envelope, error) {
	if err := requireNonEmpty("credentials", in.Credentials); err != nil {
		return Envelope{}, err
	}
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	op := compat.MustLookup("control.group-credentials.import")
	key, err := idemKeyFor(op, in.IdempotencyKey)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.mutate(ctx, in.InstanceID, op.ID, p, map[string]any{"credentials": in.Credentials}, key, "", nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "the credential text is not stored by this server; only counts are returned")
	return *env, nil
}

type CredentialTestIn struct {
	InstanceID   string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID      uint64 `json:"group_id" jsonschema:"GPT Load group id"`
	CredentialID uint64 `json:"credential_id" jsonschema:"credential id"`
	Protocol     string `json:"protocol,omitempty" jsonschema:"optional protocol override, e.g. anthropic, openai-completions"`
	Model        string `json:"model,omitempty" jsonschema:"optional model used for the probe"`
}

func (a *API) credentialTest(ctx context.Context, in CredentialTestIn) (Envelope, error) {
	p, err := credentialParams(in.GroupID, in.CredentialID)
	if err != nil {
		return Envelope{}, err
	}
	body := map[string]any{}
	if in.Protocol != "" {
		body["protocol"] = in.Protocol
	}
	if in.Model != "" {
		body["model"] = in.Model
	}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.group-credentials.test", p, body, "")
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings,
		"external probe: it contacts the provider and may consume quota or change credential state; an HTTP 200 does not mean the provider test passed — read data.outcome")
	return *env, nil
}

type CredentialTestRestoreIn struct {
	InstanceID   string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID      uint64 `json:"group_id" jsonschema:"GPT Load group id"`
	CredentialID uint64 `json:"credential_id" jsonschema:"credential id"`
	RestoreProof string `json:"restore_proof" jsonschema:"opaque restore_proof returned by gptload_credential_test"`
}

func (a *API) credentialTestRestore(ctx context.Context, in CredentialTestRestoreIn) (Envelope, error) {
	if err := requireNonEmpty("restore_proof", in.RestoreProof); err != nil {
		return Envelope{}, err
	}
	p, err := credentialParams(in.GroupID, in.CredentialID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.group-credentials.test-restore", p, map[string]any{"restore_proof": in.RestoreProof}, "", "control.group-credentials.detail", p)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "restore_proof is bound to the tested credential state; a rejected proof means upstream state changed")
	return *env, nil
}

// simpleCredentialAction covers refresh/observation-refresh/restore, which take
// no body and differ only in their documented effect.
func (a *API) simpleCredentialAction(ctx context.Context, instanceID string, groupID, credentialID uint64, opID string) (Envelope, error) {
	p, err := credentialParams(groupID, credentialID)
	if err != nil {
		return Envelope{}, err
	}
	return a.withReadbackEnvelope(ctx, instanceID, opID, p, nil, "", "control.group-credentials.detail", p)
}

func (a *API) credentialRefresh(ctx context.Context, in CredentialIn) (Envelope, error) {
	env, err := a.simpleCredentialAction(ctx, in.InstanceID, in.GroupID, in.CredentialID, "control.group-credentials.refresh")
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "external probe: refreshes the credential against the provider and may change its auth state")
	return env, nil
}

func (a *API) credentialObservationRefresh(ctx context.Context, in CredentialIn) (Envelope, error) {
	return a.simpleCredentialAction(ctx, in.InstanceID, in.GroupID, in.CredentialID, "control.group-credentials.observation-refresh")
}

func (a *API) credentialRestore(ctx context.Context, in CredentialIn) (Envelope, error) {
	return a.simpleCredentialAction(ctx, in.InstanceID, in.GroupID, in.CredentialID, "control.group-credentials.restore")
}

type QuotaHistoryIn struct {
	InstanceID   string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID      uint64 `json:"group_id" jsonschema:"GPT Load group id"`
	CredentialID uint64 `json:"credential_id" jsonschema:"credential id"`
	FromMS       int64  `json:"from_ms" jsonschema:"window start, epoch milliseconds"`
	ToMS         int64  `json:"to_ms" jsonschema:"window end, epoch milliseconds; at most 35 days after from_ms"`
}

func (a *API) credentialQuotaHistory(ctx context.Context, in QuotaHistoryIn) (Envelope, error) {
	if in.FromMS <= 0 || in.ToMS <= in.FromMS {
		return Envelope{}, toolErr("INVALID_PARAMETER", "from_ms/to_ms must define a positive window")
	}
	if in.ToMS-in.FromMS > 35*24*3600*1000 {
		return Envelope{}, toolErr("LIMIT_EXCEEDED", "quota history retention is 35 days")
	}
	p, err := credentialParams(in.GroupID, in.CredentialID)
	if err != nil {
		return Envelope{}, err
	}
	q := map[string]string{"from_ms": strconv.FormatInt(in.FromMS, 10), "to_ms": strconv.FormatInt(in.ToMS, 10)}
	env, err := a.read(ctx, in.InstanceID, "control.group-credentials.quota-history", p, toValues(q))
	if err != nil {
		return Envelope{}, err
	}
	derivationWarnings, err := augmentQuotaHistory(env)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, derivationWarnings...)
	env.Warnings = append(env.Warnings,
		"used_basis_points is the native unit: hundredths of a percent (250 = 2.5%). used_percent is derived from it; window_kind is derived from window_seconds, never from the upstream id/label_key")
	return *env, nil
}

// augmentQuotaHistory adds derived, non-destructive fields to the upstream
// quota history document: the window kind from window_seconds and a percent
// reading of each basis-point sample. Unknown fields and the raw values are
// preserved; a string-encoded number is accepted with an explicit drift note.
func augmentQuotaHistory(env *Envelope) ([]string, error) {
	var doc map[string]any
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		return nil, toolErr("RESPONSE_SHAPE", "quota history does not match rc.67: %s", err.Error())
	}
	var warnings []string
	missingSeconds := false
	missingBasis := false
	rawWindows, ok := doc["windows"].([]any)
	if !ok {
		rawWindows = []any{}
	}
	for _, rawWindow := range rawWindows {
		window, ok := rawWindow.(map[string]any)
		if !ok {
			continue
		}
		var seconds *int64
		if raw, exists := window["window_seconds"]; exists {
			if value, ok, stringEncoded := numericFloat(raw); ok {
				converted := int64(value)
				seconds = &converted
				if stringEncoded {
					warnings = append(warnings, "window_seconds was string-encoded; window_kind was derived from its numeric value (upstream contract drift)")
				}
			} else {
				warnings = append(warnings, "window_seconds is present but not numeric; window_kind was not derived")
			}
		} else if !missingSeconds {
			missingSeconds = true
			warnings = append(warnings, "window_seconds is absent; window_kind is unknown")
		}
		window["window_kind"] = windowKind(seconds)
		if label := periodLabel(seconds); label != "" {
			window["period_label"] = label
		}
		rawPoints, ok := window["points"].([]any)
		if !ok {
			continue
		}
		for _, rawPoint := range rawPoints {
			point, ok := rawPoint.(map[string]any)
			if !ok {
				continue
			}
			if raw, exists := point["used_basis_points"]; exists {
				if basis, ok, stringEncoded := numericFloat(raw); ok {
					point["used_percent"] = basis / 100
					if stringEncoded {
						warnings = append(warnings, "used_basis_points was string-encoded; used_percent was derived from its numeric value (upstream contract drift)")
					}
				} else {
					warnings = append(warnings, "used_basis_points is present but not numeric; used_percent was not derived")
				}
			} else if !missingBasis {
				missingBasis = true
				warnings = append(warnings, "used_basis_points is absent; used_percent was not derived")
			}
		}
	}
	env.SetData(mustJSON(doc))
	return warnings, nil
}

// numericFloat accepts the JSON number shape and a string-encoded decimal,
// reporting whether the value arrived as a string (contract drift).
func numericFloat(v any) (float64, bool, bool) {
	switch typed := v.(type) {
	case float64:
		return typed, true, false
	case json.Number:
		value, err := typed.Float64()
		return value, err == nil, false
	case string:
		value, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return value, err == nil, true
	default:
		return 0, false, false
	}
}

// augmentCredentialDetail keeps the raw credential detail document intact and
// adds the semantics the sibling quota tools already state: window kind and
// percent readings for quota windows, and a warning that estimated reference
// cost is quota consumption, not money charged.
func augmentCredentialDetail(env *Envelope) ([]string, error) {
	var doc map[string]any
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		return nil, toolErr("RESPONSE_SHAPE", "credential detail does not match rc.67: %s", err.Error())
	}
	var warnings []string
	referenceCost := false
	stringWindows := false
	stringBasis := false
	var walk func(any)
	walk = func(v any) {
		switch typed := v.(type) {
		case map[string]any:
			if raw, exists := typed["window_seconds"]; exists {
				if value, ok, stringEncoded := numericFloat(raw); ok {
					seconds := int64(value)
					typed["window_kind"] = windowKind(&seconds)
					if label := periodLabel(&seconds); label != "" {
						typed["period_label"] = label
					}
					stringWindows = stringWindows || stringEncoded
				}
			}
			if raw, exists := typed["used_basis_points"]; exists {
				if basis, ok, stringEncoded := numericFloat(raw); ok {
					typed["used_percent"] = basis / 100
					stringBasis = stringBasis || stringEncoded
				}
			}
			if _, exists := typed["estimated_reference_cost_nano_usd"]; exists {
				referenceCost = true
			}
			for _, child := range typed {
				walk(child)
			}
		case []any:
			for _, child := range typed {
				walk(child)
			}
		}
	}
	walk(doc)
	env.SetData(mustJSON(doc))
	if referenceCost {
		warnings = append(warnings,
			"estimated_reference_cost_nano_usd is a reference value for the subscription quota that was consumed, not an invoice and not money charged; per-window separation of that value is in gptload_subscription_quota")
	}
	if stringWindows {
		warnings = append(warnings, "window_seconds was string-encoded; window_kind was derived from its numeric value (upstream contract drift)")
	}
	if stringBasis {
		warnings = append(warnings, "used_basis_points was string-encoded; used_percent was derived from its numeric value (upstream contract drift)")
	}
	return warnings, nil
}

type ResetCreditIn struct {
	InstanceID     string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID        uint64 `json:"group_id" jsonschema:"GPT Load group id"`
	CredentialID   uint64 `json:"credential_id" jsonschema:"credential id"`
	Confirm        string `json:"confirm" jsonschema:"must equal the credential mask; acknowledges an irreversible spend"`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"optional UUID v4; reuse to retry the same consume safely"`
}

func (a *API) credentialResetCreditConsume(ctx context.Context, in ResetCreditIn) (Envelope, error) {
	p, err := credentialParams(in.GroupID, in.CredentialID)
	if err != nil {
		return Envelope{}, err
	}
	current, err := a.read(ctx, in.InstanceID, "control.group-credentials.detail", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	if mask := credentialMask(current.RawData()); mask == "" || mask != in.Confirm {
		return Envelope{}, toolErr("CONFIRMATION_MISMATCH", "confirm must equal the live credential mask; consuming a reset credit is irreversible")
	}
	op := compat.MustLookup("control.group-credentials.reset-credit-consume")
	key, err := idemKeyFor(op, in.IdempotencyKey)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.mutate(ctx, in.InstanceID, op.ID, p, nil, key, "control.group-credentials.detail", p)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "the reset credit is spent at the provider; this cannot be undone by this server")
	return *env, nil
}

type ConnectIn struct {
	InstanceID          string   `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID             uint64   `json:"group_id" jsonschema:"GPT Load group id"`
	StagedCredentialIDs []string `json:"staged_credential_ids" jsonschema:"staged credential ids from gptload_auth_begin"`
	IdempotencyKey      string   `json:"idempotency_key,omitempty" jsonschema:"optional UUID v4 for the connect mutation"`
}

func (a *API) credentialConnectInspect(ctx context.Context, in ConnectIn) (Envelope, error) {
	if len(in.StagedCredentialIDs) == 0 {
		return Envelope{}, toolErr("INVALID_PARAMETER", "staged_credential_ids is required")
	}
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.readBody(ctx, in.InstanceID, "control.group-credentials.connect.inspect", p, map[string]any{"staged_credential_ids": in.StagedCredentialIDs})
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func (a *API) credentialConnect(ctx context.Context, in ConnectIn) (Envelope, error) {
	if len(in.StagedCredentialIDs) == 0 {
		return Envelope{}, toolErr("INVALID_PARAMETER", "staged_credential_ids is required")
	}
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	op := compat.MustLookup("control.group-credentials.connect")
	key, err := idemKeyFor(op, in.IdempotencyKey)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.mutate(ctx, in.InstanceID, op.ID, p, map[string]any{"staged_credential_ids": in.StagedCredentialIDs}, key, "control.groups.get", p)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

// --- secret operations -------------------------------------------------------

type SecretCredentialIn struct {
	InstanceID   string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID      uint64 `json:"group_id" jsonschema:"GPT Load group id"`
	CredentialID uint64 `json:"credential_id" jsonschema:"credential id"`
}

func (a *API) credentialReveal(ctx context.Context, in SecretCredentialIn) (Envelope, error) {
	p, err := credentialParams(in.GroupID, in.CredentialID)
	if err != nil {
		return Envelope{}, err
	}
	return a.secretCall(ctx, in.InstanceID, "control.group-credentials.reveal", p, "credential reveal")
}

func (a *API) credentialExport(ctx context.Context, in SecretCredentialIn) (Envelope, error) {
	p, err := credentialParams(in.GroupID, in.CredentialID)
	if err != nil {
		return Envelope{}, err
	}
	return a.secretCall(ctx, in.InstanceID, "control.group-credentials.download", p, "credential export")
}

type ExportAllIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID    uint64 `json:"group_id" jsonschema:"GPT Load group id"`
}

func (a *API) credentialsExportAll(ctx context.Context, in ExportAllIn) (Envelope, error) {
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	return a.secretCall(ctx, in.InstanceID, "control.group-credentials.download-all", p, "group credential export")
}

// secretCall performs a secret-returning upstream call and stores the raw
// response in the local artifact store. The envelope contains metadata only.
func (a *API) secretCall(ctx context.Context, instanceID, opID string, params map[string]string, note string) (Envelope, error) {
	if a.Artifacts == nil {
		return Envelope{}, toolErr("ARTIFACTS_DISABLED", "secret operations need an artifact root; set artifacts.root in the config")
	}
	_, env, err := a.invokeWithPost(ctx, instanceID, opID, params, nil, nil, "", func(env *Envelope) (string, string, error) {
		meta, perr := a.Artifacts.Put(artifacts.KindSecret, env.RawData(), artifacts.Meta{
			Operation:   opID,
			Instance:    env.InstanceID,
			Source:      note,
			ContentType: "application/json",
			Redacted:    false,
			Note:        "secret payload; readable only with the local CLI",
		})
		if perr != nil {
			return "", "", toolErr("ARTIFACT_WRITE_FAILED", "%s", perr.Error())
		}
		env.Artifact = &meta
		env.SetData(nil)
		env.Warnings = append(env.Warnings,
			"the secret is stored in a local owner-only artifact and is intentionally not returned to the model; the operator reads it with: gpt-load-mcp artifact get "+meta.ID)
		return meta.SHA256, meta.ID, nil
	})
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

// credentialMask reads the mask from the rc.67 detail document, which nests the
// credential (`data.credential.mask`). A flat `data.mask` is accepted only as a
// fallback so an older fixture shape still works; rc.67 itself never sends it.
func credentialMask(raw json.RawMessage) string {
	var detail struct {
		Mask       string `json:"mask"`
		Credential struct {
			Mask string `json:"mask"`
		} `json:"credential"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		return ""
	}
	if detail.Credential.Mask != "" {
		return detail.Credential.Mask
	}
	return detail.Mask
}

func maskSecret(secret string) string {
	if len(secret) <= 8 {
		return strings.Repeat("*", len(secret))
	}
	return secret[:4] + "..." + secret[len(secret)-4:]
}

func (a *API) invokeEnvelope(ctx context.Context, instanceID, opID string, params map[string]string, body any, key string) (*Envelope, error) {
	_, env, err := a.invoke(ctx, instanceID, opID, params, nil, body, key)
	if err != nil {
		return nil, err
	}
	return env, nil
}

func (a *API) withReadbackEnvelope(ctx context.Context, instanceID, opID string, params map[string]string, body any, key, readbackOp string, readbackParams map[string]string) (Envelope, error) {
	_, env, err := a.invoke(ctx, instanceID, opID, params, nil, body, key)
	if err != nil {
		return Envelope{}, err
	}
	if readbackOp != "" {
		rb, rbErr := a.read(ctx, instanceID, readbackOp, readbackParams, nil)
		if rbErr == nil {
			env.Readback = rb.Data
		}
	}
	return *env, nil
}

func (a *API) readBody(ctx context.Context, instanceID, opID string, params map[string]string, body any) (*Envelope, error) {
	env, err := a.invokeEnvelope(ctx, instanceID, opID, params, body, "")
	if err != nil {
		return nil, err
	}
	return env, nil
}

func toValues(m map[string]string) url.Values {
	out := url.Values{}
	for k, v := range m {
		out.Set(k, v)
	}
	return out
}

func (a *API) credentialOptions(ctx context.Context, in GroupIn) (Envelope, error) {
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.read(ctx, in.InstanceID, "control.modern.credentials.options", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func (a *API) credentialRPM(ctx context.Context, in CredentialIn) (Envelope, error) {
	p, err := credentialParams(in.GroupID, in.CredentialID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.read(ctx, in.InstanceID, "control.modern.credentials.rpm", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func RegisterCredentials(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_credentials_list", Title: "List group credentials",
		Description: "List credentials of a group. Only masked values are returned by upstream. page_size must be 20, 50 or 100.",
		Annotations: readOnly(),
	}, a.credentialsList)
	add(s, &mcp.Tool{
		Name: "gptload_credential_get", Title: "Get a credential",
		Description: "Return one credential with mask, status, weights, cooldown and recent counters.",
		Annotations: readOnly(),
	}, a.credentialGet)
	add(s, &mcp.Tool{
		Name: "gptload_credential_update", Title: "Update a credential",
		Description: "Update name/status/weight/proxy of one credential. Secret material is not editable through this tool.",
		Annotations: mutating(false, false),
	}, a.credentialUpdate)
	add(s, &mcp.Tool{
		Name: "gptload_credential_delete", Title: "Delete a credential",
		Description: "Delete one credential. Destructive; requires confirm_mask equal to the live mask.",
		Annotations: mutating(true, false),
	}, a.credentialDelete)
	add(s, &mcp.Tool{
		Name: "gptload_credentials_batch", Title: "Batch credential actions",
		Description: "Run the upstream batch action (enable|disable|delete|restore). Results are per-group, not per-item; a partial failure is reported as an error, never as success.",
		Annotations: mutating(true, false),
	}, a.credentialsBatch)
	add(s, &mcp.Tool{
		Name: "gptload_credentials_import", Title: "Import credentials",
		Description: "Import newline-separated credentials into a group. Idempotent via idempotency_key; the text is never echoed or stored.",
		Annotations: mutating(false, true),
	}, a.credentialsImport)
	add(s, &mcp.Tool{
		Name: "gptload_credential_test", Title: "Test a credential",
		Description: "External probe against the provider. Read data.outcome: HTTP success is not test success. May consume quota.",
		Annotations: probing(),
	}, a.credentialTest)
	add(s, &mcp.Tool{
		Name: "gptload_credential_test_restore", Title: "Restore after a test",
		Description: "Restore credential state using the restore_proof returned by a previous test.",
		Annotations: mutating(false, false),
	}, a.credentialTestRestore)
	add(s, &mcp.Tool{
		Name: "gptload_credential_refresh", Title: "Refresh a credential",
		Description: "External probe that refreshes the credential against the provider and may change its auth state.",
		Annotations: probing(),
	}, a.credentialRefresh)
	add(s, &mcp.Tool{
		Name: "gptload_credential_observation_refresh", Title: "Refresh credential observation",
		Description: "Ask GPT Load to re-observe the credential's subscription/quota state. No provider probe.",
		Annotations: mutating(false, false),
	}, a.credentialObservationRefresh)
	add(s, &mcp.Tool{
		Name: "gptload_credential_restore", Title: "Restore a credential",
		Description: "Clear a cooldown/disabled state through the documented restore route.",
		Annotations: mutating(false, false),
	}, a.credentialRestore)
	add(s, &mcp.Tool{
		Name: "gptload_credential_quota_history", Title: "Credential quota history",
		Description: "Return quota observation points for a subscription credential. Retention is 35 days; a longer window is refused before the call.",
		Annotations: readOnly(),
	}, a.credentialQuotaHistory)
	add(s, &mcp.Tool{
		Name: "gptload_credential_reset_credit_consume", Title: "Consume a reset credit",
		Description: "Irreversibly spend one provider reset credit. Requires confirm equal to the credential mask and an idempotency key.",
		Annotations: mutating(true, true),
	}, a.credentialResetCreditConsume)
	add(s, &mcp.Tool{
		Name: "gptload_credential_connect_inspect", Title: "Inspect staged credentials",
		Description: "Check which staged credential ids are already connected to the group, before connecting.",
		Annotations: readOnly(),
	}, a.credentialConnectInspect)
	add(s, &mcp.Tool{
		Name: "gptload_credential_connect", Title: "Connect staged credentials",
		Description: "Connect staged credentials produced by the staged authorization flow. Idempotent via idempotency_key.",
		Annotations: mutating(false, true),
	}, a.credentialConnect)
	add(s, &mcp.Tool{
		Name: "gptload_credential_reveal", Title: "Reveal a credential (secret)",
		Description: "Reveal one credential secret. The secret is written to an operator-only artifact; the model receives only artifact metadata.",
		Annotations: mutating(false, false),
	}, a.credentialReveal)
	add(s, &mcp.Tool{
		Name: "gptload_credential_export", Title: "Export one credential (secret)",
		Description: "Download one credential in the upstream export format into an operator-only artifact.",
		Annotations: mutating(false, false),
	}, a.credentialExport)
	add(s, &mcp.Tool{
		Name: "gptload_credentials_export_all", Title: "Export group credentials (secret)",
		Description: "Download all credentials of a group into an operator-only artifact. Nothing secret is returned to the model.",
		Annotations: mutating(false, false),
	}, a.credentialsExportAll)
	add(s, &mcp.Tool{
		Name: "gptload_credential_options", Title: "Credential filter options",
		Description: "Return the modern credential filter options (sort/proxy/reset) supported by this release.",
		Annotations: readOnly(),
	}, a.credentialOptions)
	add(s, &mcp.Tool{
		Name: "gptload_credential_rpm", Title: "Credential RPM peak",
		Description: "Return the observed RPM peak for one credential.",
		Annotations: readOnly(),
	}, a.credentialRPM)
	return []string{
		"gptload_credentials_list", "gptload_credential_get", "gptload_credential_update",
		"gptload_credential_delete", "gptload_credentials_batch", "gptload_credentials_import",
		"gptload_credential_test", "gptload_credential_test_restore", "gptload_credential_refresh",
		"gptload_credential_observation_refresh", "gptload_credential_restore",
		"gptload_credential_quota_history", "gptload_credential_reset_credit_consume",
		"gptload_credential_connect_inspect", "gptload_credential_connect",
		"gptload_credential_reveal", "gptload_credential_export", "gptload_credentials_export_all",
		"gptload_credential_options", "gptload_credential_rpm",
	}
}

var _ = fmt.Sprintf

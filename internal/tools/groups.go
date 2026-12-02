package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/compat"
)

// InstanceIn is used by tools that need no other argument.
type InstanceIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id; omit when exactly one instance is configured or a default is declared"`
}

type GroupIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id; omit when a single/default instance is configured"`
	GroupID    uint64 `json:"group_id" jsonschema:"GPT Load group id (positive integer)"`
}

type CredentialIn struct {
	InstanceID   string `json:"instance_id,omitempty" jsonschema:"configured instance id; omit when a single/default instance is configured"`
	GroupID      uint64 `json:"group_id" jsonschema:"GPT Load group id"`
	CredentialID uint64 `json:"credential_id" jsonschema:"GPT Load credential id inside the group"`
}

// GroupCollection is a typed view of the paginated groups collection.
type GroupCollection struct {
	ObservedAtMS int64      `json:"observed_at_ms"`
	Summary      any        `json:"summary"`
	Items        []any      `json:"items"`
	Pagination   Pagination `json:"pagination"`
}

type GroupsListIn struct {
	InstanceID     string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Q              string `json:"q,omitempty" jsonschema:"search text, at most 200 runes"`
	Status         string `json:"status,omitempty" jsonschema:"group status filter; valid values come from gptload_group_options"`
	ConnectionType string `json:"connection_type,omitempty" jsonschema:"connection type filter: api_key or subscription"`
	Sort           string `json:"sort,omitempty" jsonschema:"one of recent|status|name|credentials|created"`
	Page           int    `json:"page,omitempty" jsonschema:"1-based page number, default 1"`
	PageSize       int    `json:"page_size,omitempty" jsonschema:"page size, default 20, max 100"`
}

func (a *API) groupsList(ctx context.Context, in GroupsListIn) (Envelope, error) {
	q := pageQuery(in.Page, in.PageSize, a.Config.Limits.MaxPageSize, map[string]string{
		"q": in.Q, "status": in.Status, "connection_type": in.ConnectionType, "sort": in.Sort,
	})
	env, err := a.read(ctx, in.InstanceID, "control.groups.list", nil, q)
	if err != nil {
		return Envelope{}, err
	}
	var coll GroupCollection
	if err := json.Unmarshal(env.RawData(), &coll); err != nil {
		return Envelope{}, toolErr("RESPONSE_SHAPE", "groups collection does not match rc.67: %s", err.Error())
	}
	env.Pagination = &coll.Pagination
	requested := in.PageSize
	if requested > a.Config.Limits.MaxPageSize && a.Config.Limits.MaxPageSize > 0 {
		requested = a.Config.Limits.MaxPageSize
	}
	env.Completeness = collectionCompleteness("groups", len(coll.Items), coll.Pagination, requested)
	return *env, nil
}

func (a *API) groupGet(ctx context.Context, in GroupIn) (Envelope, error) {
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.read(ctx, in.InstanceID, "control.groups.get", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func (a *API) groupOptions(ctx context.Context, in InstanceIn) (Envelope, error) {
	env, err := a.read(ctx, in.InstanceID, "control.groups.options", nil, nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func (a *API) groupSettingsGet(ctx context.Context, in GroupIn) (Envelope, error) {
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.read(ctx, in.InstanceID, "control.groups.settings.get", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	if problem := groupSettingsProblem(env.RawData()); problem != "" {
		return Envelope{}, toolErr("RESPONSE_SHAPE", "the group settings read returned no usable document: %s", problem)
	}
	env.Meta = mergeMeta(env.Meta, map[string]string{"fingerprint": documentFingerprint(env.RawData())})
	return *env, nil
}

// GroupModelIn is one rc.67 group model entry. rc.67 decodes the entry with
// DisallowUnknownFields and rejects it unless alias_enabled is present, so both
// facts are part of the public input contract (internal/control/group_write.go).
type GroupModelIn struct {
	ID           string `json:"id" jsonschema:"upstream model id; required and non-empty"`
	Alias        string `json:"alias,omitempty" jsonschema:"client-facing alias; must be non-empty when alias_enabled is true"`
	AliasEnabled *bool  `json:"alias_enabled" jsonschema:"required on every model entry; rc.67 rejects an entry without it. true exposes alias to clients"`
}

type GroupCreateIn struct {
	InstanceID          string         `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Name                string         `json:"name" jsonschema:"group name"`
	ChannelID           string         `json:"channel_id" jsonschema:"channel descriptor id, see gptload_channels_list"`
	ConnectionType      string         `json:"connection_type" jsonschema:"channel connection type: api_key or subscription; it must match the channel (see gptload_channels_list)"`
	Priority            *int32         `json:"priority,omitempty" jsonschema:"optional priority (higher wins); rc.67 rejects null, so an explicit null is dropped here and rc.67 applies its 0 default"`
	PriceMultiplier     *string        `json:"price_multiplier,omitempty" jsonschema:"decimal price multiplier string"`
	Params              any            `json:"params,omitempty" jsonschema:"channel-specific parameters object, taken verbatim from the channel descriptor"`
	Models              []GroupModelIn `json:"models" jsonschema:"required rc.67 group model document; may be an empty array, but every entry needs id and alias_enabled"`
	Credentials         string         `json:"credentials,omitempty" jsonschema:"newline-separated credentials to add; the value is never echoed back"`
	StagedCredentialIDs []string       `json:"staged_credential_ids,omitempty" jsonschema:"ids returned by gptload_auth_begin"`
	ConfirmSameTarget   bool           `json:"confirm_same_target,omitempty" jsonschema:"acknowledge creating a group that targets the same upstream as an existing one"`
	Proxy               any            `json:"proxy,omitempty" jsonschema:"proxy config object: {mode, url?} as accepted by rc.67"`
	IdempotencyKey      string         `json:"idempotency_key,omitempty" jsonschema:"optional UUID v4; reuse it to retry the same create safely"`
}

// groupModelsForRequest validates the rc.67 model document locally so a
// malformed document never reaches the upstream as a VALIDATION_FAILED surprise,
// and normalizes it the way rc.67 does (alias is dropped when not enabled).
func groupModelsForRequest(models []GroupModelIn) ([]GroupModelIn, error) {
	if models == nil {
		return nil, toolErr("INVALID_PARAMETER", "models is required by rc.67; pass an array of group model objects (an empty array is valid)")
	}
	out := make([]GroupModelIn, 0, len(models))
	for i, model := range models {
		id := strings.TrimSpace(model.ID)
		if id == "" {
			return nil, toolErr("INVALID_PARAMETER", "models[%d].id must not be empty", i)
		}
		if model.AliasEnabled == nil {
			return nil, toolErr("INVALID_PARAMETER", "models[%d].alias_enabled is required by rc.67", i)
		}
		normalized := GroupModelIn{ID: id, AliasEnabled: model.AliasEnabled}
		if *model.AliasEnabled {
			alias := strings.TrimSpace(model.Alias)
			if alias == "" {
				return nil, toolErr("INVALID_PARAMETER", "models[%d].alias must not be empty when alias_enabled is true", i)
			}
			normalized.Alias = alias
		}
		out = append(out, normalized)
	}
	return out, nil
}

func (a *API) groupCreate(ctx context.Context, in GroupCreateIn) (Envelope, error) {
	if err := requireNonEmpty("name", in.Name); err != nil {
		return Envelope{}, err
	}
	if err := requireNonEmpty("channel_id", in.ChannelID); err != nil {
		return Envelope{}, err
	}
	if err := requireNonEmpty("connection_type", in.ConnectionType); err != nil {
		return Envelope{}, err
	}
	if in.ConnectionType != "api_key" && in.ConnectionType != "subscription" {
		return Envelope{}, toolErr("INVALID_PARAMETER",
			"connection_type must be api_key or subscription in rc.67, got %q", in.ConnectionType)
	}
	models, err := groupModelsForRequest(in.Models)
	if err != nil {
		return Envelope{}, err
	}
	body := map[string]any{
		"name":                in.Name,
		"channel_id":          in.ChannelID,
		"connection_type":     in.ConnectionType,
		"confirm_same_target": in.ConfirmSameTarget,
		"models":              models,
	}
	if in.Priority != nil {
		body["priority"] = *in.Priority
	}
	if in.PriceMultiplier != nil {
		body["price_multiplier"] = *in.PriceMultiplier
	}
	if in.Params != nil {
		body["params"] = in.Params
	}
	if in.Credentials != "" {
		body["credentials"] = in.Credentials
	}
	if len(in.StagedCredentialIDs) > 0 {
		body["staged_credential_ids"] = in.StagedCredentialIDs
	}
	if in.Proxy != nil {
		body["proxy"] = in.Proxy
	}
	op := compat.MustLookup("control.groups.create")
	key, err := idemKeyFor(op, in.IdempotencyKey)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.mutate(ctx, in.InstanceID, op.ID, nil, body, key, "", nil)
	if err != nil {
		return Envelope{}, err
	}
	var created struct {
		GroupID uint64 `json:"group_id"`
	}
	_ = json.Unmarshal(env.RawData(), &created)
	if created.GroupID != 0 {
		if rb, rbErr := a.groupGet(ctx, GroupIn{InstanceID: in.InstanceID, GroupID: created.GroupID}); rbErr == nil {
			env.Readback = rb.Data
		}
	}
	return *env, nil
}

type GroupSettingsUpdateIn struct {
	InstanceID          string  `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID             uint64  `json:"group_id" jsonschema:"GPT Load group id"`
	Priority            *int32  `json:"priority,omitempty" jsonschema:"optional priority (higher wins); rc.67 rejects null, so an explicit null is dropped here and leaves the stored priority unchanged"`
	PriceMultiplier     *string `json:"price_multiplier,omitempty" jsonschema:"decimal multiplier string, never a float"`
	Name                *string `json:"name,omitempty"`
	Params              any     `json:"params,omitempty" jsonschema:"full replacement params object"`
	ValidationProtocol  *string `json:"validation_protocol,omitempty"`
	ValidationModel     *string `json:"validation_model,omitempty"`
	Enabled             *bool   `json:"enabled,omitempty"`
	WeightManual        *int    `json:"weight_manual,omitempty"`
	Overrides           any     `json:"overrides,omitempty" jsonschema:"settings override object"`
	Proxy               any     `json:"proxy,omitempty"`
	ExpectedFingerprint string  `json:"expected_fingerprint,omitempty" jsonschema:"sha256 of the current settings values; when set, the call refuses to write if the live settings changed"`
	Force               bool    `json:"force,omitempty" jsonschema:"skip the last-write-wins warning; the precondition check still applies when expected_fingerprint is set"`
}

func (a *API) groupSettingsUpdate(ctx context.Context, in GroupSettingsUpdateIn) (Envelope, error) {
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	body := map[string]any{}
	if in.Priority != nil {
		body["priority"] = *in.Priority
	}
	if in.PriceMultiplier != nil {
		body["price_multiplier"] = *in.PriceMultiplier
	}
	if in.Name != nil {
		body["name"] = *in.Name
	}
	if in.Params != nil {
		body["params"] = in.Params
	}
	if in.ValidationProtocol != nil {
		body["validation_protocol"] = *in.ValidationProtocol
	}
	if in.ValidationModel != nil {
		body["validation_model"] = *in.ValidationModel
	}
	if in.Enabled != nil {
		body["enabled"] = *in.Enabled
	}
	if in.WeightManual != nil {
		body["weight_manual"] = *in.WeightManual
	}
	if in.Overrides != nil {
		body["overrides"] = in.Overrides
	}
	if in.Proxy != nil {
		body["proxy"] = in.Proxy
	}
	if len(body) == 0 {
		return Envelope{}, toolErr("INVALID_PARAMETER", "no settings field supplied")
	}
	if in.ExpectedFingerprint != "" {
		current, err := a.read(ctx, in.InstanceID, "control.groups.settings.get", p, nil)
		if err != nil {
			return Envelope{}, err
		}
		if problem := groupSettingsProblem(current.RawData()); problem != "" {
			return Envelope{}, toolErr("PRECONDITION_UNAVAILABLE",
				"the group settings read returned no usable document to compare against expected_fingerprint: %s", problem)
		}
		got := documentFingerprint(current.RawData())
		if got != in.ExpectedFingerprint {
			return Envelope{}, &ToolError{Code: "PRECONDITION_FAILED",
				Message: "group settings changed since the fingerprint was taken; re-read with gptload_group_settings_get",
				Details: mustJSON(map[string]string{"expected": in.ExpectedFingerprint, "observed": got})}
		}
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.groups.settings.update", p, body, "", "control.groups.settings.get", p)
	if err != nil {
		return Envelope{}, err
	}
	if !in.Force {
		env.Warnings = append(env.Warnings, "upstream settings writes are last-write-wins; a concurrent panel edit is not detected after the write")
	}
	return *env, nil
}

type GroupChannelUpdateIn struct {
	InstanceID        string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID           uint64 `json:"group_id" jsonschema:"GPT Load group id"`
	ChannelID         string `json:"channel_id" jsonschema:"new channel descriptor id"`
	ConfirmSameTarget bool   `json:"confirm_same_target,omitempty" jsonschema:"acknowledge that the new channel targets the same upstream"`
}

func (a *API) groupChannelUpdate(ctx context.Context, in GroupChannelUpdateIn) (Envelope, error) {
	if err := requireNonEmpty("channel_id", in.ChannelID); err != nil {
		return Envelope{}, err
	}
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	body := map[string]any{"channel_id": in.ChannelID, "confirm_same_target": in.ConfirmSameTarget}
	env, err := a.mutate(ctx, in.InstanceID, "control.groups.channel.update", p, body, "", "control.groups.settings.get", p)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "changing a channel can invalidate credentials that were validated for the previous channel")
	return *env, nil
}

type GroupModelsUpdateIn struct {
	InstanceID string         `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID    uint64         `json:"group_id" jsonschema:"GPT Load group id"`
	Models     []GroupModelIn `json:"models" jsonschema:"required rc.67 group model document that replaces the current one; may be an empty array, but every entry needs a non-empty id and an explicit alias_enabled (alias must be non-empty when it is true, and unknown entry fields are rejected)"`
}

func (a *API) groupModelsUpdate(ctx context.Context, in GroupModelsUpdateIn) (Envelope, error) {
	models, err := groupModelsForRequest(in.Models)
	if err != nil {
		return Envelope{}, err
	}
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	body := map[string]any{"models": models}
	env, err := a.mutate(ctx, in.InstanceID, "control.groups.models.update", p, body, "", "control.groups.models.get", p)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func (a *API) groupModelsGet(ctx context.Context, in GroupIn) (Envelope, error) {
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.read(ctx, in.InstanceID, "control.groups.models.get", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

type GroupDeleteIn struct {
	InstanceID  string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupID     uint64 `json:"group_id" jsonschema:"GPT Load group id"`
	ConfirmName string `json:"confirm_name" jsonschema:"exact current group name; proves the caller knows what is being deleted"`
}

func (a *API) groupDelete(ctx context.Context, in GroupDeleteIn) (Envelope, error) {
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	// Refuse an under-privileged caller before the confirmation read: the
	// delete itself requires admin, and the preflight get must not turn a
	// role denial into a misleading CONFIRMATION_MISMATCH or spend an upstream
	// request. The full role-and-version gate still runs in mutate.
	deleteOp, ok := compat.Lookup("control.groups.delete")
	if !ok {
		return Envelope{}, toolErr("UNKNOWN_OPERATION", "control.groups.delete is not in the %s registry", compat.Release)
	}
	if err := a.Policy.AuthorizeRole(deleteOp); err != nil {
		return Envelope{}, err
	}
	current, err := a.read(ctx, in.InstanceID, "control.groups.get", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	var summary struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(current.RawData(), &summary)
	if summary.Name == "" || summary.Name != in.ConfirmName {
		return Envelope{}, toolErr("CONFIRMATION_MISMATCH", "confirm_name does not match the current group name; delete refused")
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.groups.delete", p, nil, "", "", nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings,
		"delete is destructive and not reversible by this server; credentials, runtime counters and history are not restored")
	env.Warnings = append(env.Warnings, "the DELETE route does not accept an Idempotency-Key: a retry after a timeout may return not-found even if the delete succeeded")
	return *env, nil
}

func groupParams(id uint64) (map[string]string, error) {
	v, err := uintParam("group_id", id)
	if err != nil {
		return nil, err
	}
	return map[string]string{"group_id": v}, nil
}

func credentialParams(groupID, credentialID uint64) (map[string]string, error) {
	g, err := groupParams(groupID)
	if err != nil {
		return nil, err
	}
	c, err := uintParam("credential_id", credentialID)
	if err != nil {
		return nil, err
	}
	g["credential_id"] = c
	return g, nil
}

// documentFingerprint hashes a whole upstream document canonically. It lets an
// operator detect a concurrent edit between a read and a write.
func documentFingerprint(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return ""
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// groupSettingsProblem reports why raw is not a usable rc.67 group settings
// document, or "" when it is usable. GroupSettingsResponse emits channel_id,
// connection_type, name and enabled on every response (no omitempty), so a
// document without them is an upstream anomaly, not a valid empty settings
// object. A client that normalises an absent data member to `{}` must not turn
// that anomaly into a fingerprint.
func groupSettingsProblem(raw json.RawMessage) string {
	var doc struct {
		ChannelID      *string `json:"channel_id"`
		ConnectionType *string `json:"connection_type"`
		Name           *string `json:"name"`
		Enabled        *bool   `json:"enabled"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "the response is not a JSON object"
	}
	if doc.ChannelID == nil || strings.TrimSpace(*doc.ChannelID) == "" ||
		doc.ConnectionType == nil || strings.TrimSpace(*doc.ConnectionType) == "" ||
		doc.Name == nil || doc.Enabled == nil {
		return "the response is missing channel_id, connection_type, name or enabled, which rc.67 always returns"
	}
	return ""
}

// settingsValuesProblem reports why raw carries no usable rc.67 global settings
// values object. `values` is a typed object in SettingsResponse; null, an array
// or a scalar is not a document this server may fingerprint.
func settingsValuesProblem(raw json.RawMessage) string {
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		return "the response is not a JSON object"
	}
	target, ok := wrapper["values"]
	if !ok {
		return "the response has no values member"
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(target, &values); err != nil || values == nil {
		return "values is not a JSON object"
	}
	return ""
}

// fingerprintOf hashes a sub-document (for example "values") of an upstream
// response so an operator can detect a concurrent change.
func fingerprintOf(raw json.RawMessage, field string) string {
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		return ""
	}
	target, ok := wrapper[field]
	if !ok {
		return ""
	}
	var v any
	if err := json.Unmarshal(target, &v); err != nil {
		return ""
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func mustLookup(id string) compat.Operation { return compat.MustLookup(id) }

func RegisterGroups(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_groups_list", Title: "List GPT Load groups",
		Description: "List groups with the rc.67 collection pagination (page/page_size, max 100). Filters map to the strict upstream allowlist; unknown filter values are rejected by GPT Load rather than guessed.",
		Annotations: readOnly(),
	}, a.groupsList)
	add(s, &mcp.Tool{
		Name: "gptload_group_get", Title: "Get a group",
		Description: "Return one group summary from GET /api/groups/:id.",
		Annotations: readOnly(),
	}, a.groupGet)
	add(s, &mcp.Tool{
		Name: "gptload_group_options", Title: "Group options",
		Description: "Return the valid status/connection/channel option values for this release. Use it instead of inventing enum values.",
		Annotations: readOnly(),
	}, a.groupOptions)
	add(s, &mcp.Tool{
		Name: "gptload_group_settings_get", Title: "Get group settings",
		Description: "Return the full group settings document including effective values and the settings fingerprint.",
		Annotations: readOnly(),
	}, a.groupSettingsGet)
	add(s, &mcp.Tool{
		Name: "gptload_group_create", Title: "Create a group",
		Description: "Create a group. Requires operator role and a supported upstream version. The call is idempotent only via the supplied/reported idempotency_key; reuse the same key to retry.",
		Annotations: mutating(false, true),
	}, a.groupCreate)
	add(s, &mcp.Tool{
		Name: "gptload_group_settings_update", Title: "Update group settings",
		Description: "Patch group settings with only the supplied fields. Upstream is last-write-wins; pass expected_fingerprint from gptload_group_settings_get to refuse a stale write. Readback is returned but is not an atomic verification.",
		Annotations: mutating(false, false),
	}, a.groupSettingsUpdate)
	add(s, &mcp.Tool{
		Name: "gptload_group_channel_update", Title: "Change group channel",
		Description: "Change the channel of a group. This is privileged: credentials and params may become invalid.",
		Annotations: mutating(false, false),
	}, a.groupChannelUpdate)
	add(s, &mcp.Tool{
		Name: "gptload_group_models_update", Title: "Update group models",
		Description: "Replace the group model document (alias/upstream mapping) with the exact document accepted by rc.67.",
		Annotations: mutating(false, false),
	}, a.groupModelsUpdate)
	add(s, &mcp.Tool{
		Name: "gptload_group_models_get", Title: "Get group models",
		Description: "Return the group model document, including pending entries reported by upstream.",
		Annotations: readOnly(),
	}, a.groupModelsGet)
	add(s, &mcp.Tool{
		Name: "gptload_group_delete", Title: "Delete a group",
		Description: "Delete a group. Destructive and irreversible here; requires confirm_name equal to the live group name. There is no DELETE idempotency key in rc.67.",
		Annotations: mutating(true, false),
	}, a.groupDelete)
	return []string{
		"gptload_groups_list", "gptload_group_get", "gptload_group_options",
		"gptload_group_settings_get", "gptload_group_create", "gptload_group_settings_update",
		"gptload_group_channel_update", "gptload_group_models_update", "gptload_group_models_get",
		"gptload_group_delete",
	}
}

var _ = strconv.Itoa

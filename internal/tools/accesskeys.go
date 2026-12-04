package tools

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/artifacts"
	"github.com/torch817/mcp-gpt-load/internal/compat"
)

type AccessKeyFilters struct {
	Groups       []uint64 `json:"groups,omitempty" jsonschema:"allowed group ids"`
	Protocols    []string `json:"protocols,omitempty" jsonschema:"allowed protocols, e.g. openai-completions"`
	Models       []string `json:"models,omitempty" jsonschema:"allowed model names"`
	AllowedCIDRs []string `json:"allowed_cidrs,omitempty" jsonschema:"allowed client CIDR blocks"`
}

type CostLimitRule struct {
	ID            uint64 `json:"id,omitempty" jsonschema:"existing rule id when updating"`
	Kind          string `json:"kind" jsonschema:"rule kind accepted by rc.67, see gptload_access_key_options"`
	LimitUSD      string `json:"limit_usd" jsonschema:"decimal USD limit string"`
	PeriodSeconds int64  `json:"period_seconds,omitempty" jsonschema:"window length in seconds"`
}

type AccessKeysListIn struct {
	InstanceID string  `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Q          string  `json:"q,omitempty" jsonschema:"search text"`
	Status     string  `json:"status,omitempty" jsonschema:"active|disabled"`
	Sort       string  `json:"sort,omitempty" jsonschema:"updated_desc|cost_desc|expires_asc; the classic /access-keys route rejects rpm_peak_desc, which only /modern/access-keys accepts"`
	GroupID    *uint64 `json:"group_id,omitempty" jsonschema:"filter by group id"`
	Expiry     string  `json:"expiry,omitempty" jsonschema:"never|active|expired"`
	Page       int     `json:"page,omitempty"`
	PageSize   int     `json:"page_size,omitempty" jsonschema:"max 100"`
}

func (a *API) accessKeysList(ctx context.Context, in AccessKeysListIn) (Envelope, error) {
	filters := map[string]string{"q": in.Q, "status": in.Status, "sort": in.Sort, "expiry": in.Expiry}
	if in.GroupID != nil {
		filters["group_id"] = strconv.FormatUint(*in.GroupID, 10)
	}
	q := pageQuery(in.Page, in.PageSize, a.Config.Limits.MaxPageSize, filters)
	env, err := a.read(ctx, in.InstanceID, "control.access-keys.list", nil, q)
	if err != nil {
		return Envelope{}, err
	}
	var coll struct {
		Summary    json.RawMessage   `json:"summary"`
		Items      []json.RawMessage `json:"items"`
		Pagination Pagination        `json:"pagination"`
	}
	if err := json.Unmarshal(env.RawData(), &coll); err != nil {
		return Envelope{}, toolErr("RESPONSE_SHAPE", "access key collection does not match rc.67: %s", err.Error())
	}
	env.Pagination = &coll.Pagination
	env.Completeness = collectionCompleteness("access_keys", len(coll.Items), coll.Pagination, in.PageSize)
	return *env, nil
}

func (a *API) accessKeyOptions(ctx context.Context, in InstanceIn) (Envelope, error) {
	env, err := a.read(ctx, in.InstanceID, "control.access-keys.options", nil, nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

type AccessKeyCreateIn struct {
	InstanceID       string            `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Name             string            `json:"name" jsonschema:"access key name"`
	Key              string            `json:"key,omitempty" jsonschema:"optional operator-supplied key; when empty GPT Load generates one"`
	Status           *string           `json:"status,omitempty" jsonschema:"active|disabled"`
	Filters          *AccessKeyFilters `json:"filters,omitempty" jsonschema:"group/protocol/model/CIDR restrictions"`
	RPMLimit         *int64            `json:"rpm_limit,omitempty" jsonschema:"requests per minute limit"`
	ConcurrencyLimit *int64            `json:"concurrency_limit,omitempty"`
	CostLimitRules   []CostLimitRule   `json:"cost_limit_rules,omitempty"`
	ExpiresAtMS      *int64            `json:"expires_at_ms,omitempty" jsonschema:"absolute expiry in epoch milliseconds"`
	RecordBody       *bool             `json:"record_request_body,omitempty" jsonschema:"record raw client request bodies for this key; sensitive"`
	IdempotencyKey   string            `json:"idempotency_key,omitempty" jsonschema:"optional UUID v4; reuse on retry"`
}

func (a *API) accessKeyCreate(ctx context.Context, in AccessKeyCreateIn) (Envelope, error) {
	if err := requireNonEmpty("name", in.Name); err != nil {
		return Envelope{}, err
	}
	body := map[string]any{"name": in.Name}
	if in.Key != "" {
		body["key"] = in.Key
	}
	if in.Status != nil {
		if *in.Status != "active" && *in.Status != "disabled" {
			return Envelope{}, toolErr("INVALID_PARAMETER", "status must be active or disabled")
		}
		body["status"] = *in.Status
	}
	if in.Filters != nil {
		body["filters"] = in.Filters
	}
	if in.RPMLimit != nil {
		body["rpm_limit"] = *in.RPMLimit
	}
	if in.ConcurrencyLimit != nil {
		body["concurrency_limit"] = *in.ConcurrencyLimit
	}
	if len(in.CostLimitRules) > 0 {
		body["cost_limit_rules"] = in.CostLimitRules
	}
	if in.ExpiresAtMS != nil {
		body["expires_at_ms"] = *in.ExpiresAtMS
	}
	if in.RecordBody != nil {
		body["record_request_body"] = *in.RecordBody
	}
	op := compat.MustLookup("control.access-keys.create")
	key, err := idemKeyFor(op, in.IdempotencyKey)
	if err != nil {
		return Envelope{}, err
	}
	_, env, err := a.invokeWithPost(ctx, in.InstanceID, op.ID, nil, nil, body, key, func(env *Envelope) (string, string, error) {
		return a.handOffReturnedKey(env, op.ID, "access key creation")
	})
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

type AccessKeyUpdateIn struct {
	InstanceID       string            `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ID               uint64            `json:"access_key_id" jsonschema:"access key id"`
	Name             *string           `json:"name,omitempty" jsonschema:"new access key name"`
	Status           *string           `json:"status,omitempty" jsonschema:"active|disabled"`
	Filters          *AccessKeyFilters `json:"filters,omitempty" jsonschema:"replacement allowlist filters; omit to leave the stored filters unchanged"`
	RPMLimit         *int64            `json:"rpm_limit,omitempty" jsonschema:"requests-per-minute limit"`
	ConcurrencyLimit *int64            `json:"concurrency_limit,omitempty" jsonschema:"concurrent request limit"`
	CostLimitRules   []CostLimitRule   `json:"cost_limit_rules,omitempty" jsonschema:"replacement cost-limit rules; omit to leave unchanged (an empty list is ignored)"`
	ExpiresAtMS      *int64            `json:"expires_at_ms,omitempty" jsonschema:"expiry as epoch milliseconds; mutually exclusive with clear_expiry"`
	ClearExpiry      bool              `json:"clear_expiry,omitempty" jsonschema:"send expires_at_ms=null to remove the expiry"`
	RecordBody       *bool             `json:"record_request_body,omitempty" jsonschema:"record request bodies for this key (true|false)"`
	IdempotencyKey   string            `json:"idempotency_key,omitempty" jsonschema:"optional UUID v4; required for safe retry"`
}

func (a *API) accessKeyUpdate(ctx context.Context, in AccessKeyUpdateIn) (Envelope, error) {
	if in.ClearExpiry && in.ExpiresAtMS != nil {
		return Envelope{}, toolErr("INVALID_PARAMETER", "expires_at_ms and clear_expiry are mutually exclusive")
	}
	p, err := accessKeyParam(in.ID)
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
	if in.Filters != nil {
		body["filters"] = in.Filters
	}
	if in.RPMLimit != nil {
		body["rpm_limit"] = *in.RPMLimit
	}
	if in.ConcurrencyLimit != nil {
		body["concurrency_limit"] = *in.ConcurrencyLimit
	}
	if len(in.CostLimitRules) > 0 {
		body["cost_limit_rules"] = in.CostLimitRules
	}
	if in.ExpiresAtMS != nil {
		body["expires_at_ms"] = *in.ExpiresAtMS
	}
	if in.ClearExpiry {
		body["expires_at_ms"] = nil
	}
	if in.RecordBody != nil {
		body["record_request_body"] = *in.RecordBody
	}
	if len(body) == 0 {
		return Envelope{}, toolErr("INVALID_PARAMETER", "no access key field supplied")
	}
	op := compat.MustLookup("control.access-keys.update")
	key, err := idemKeyFor(op, in.IdempotencyKey)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, op.ID, p, body, key)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "access key filters and limits apply to new requests; in-flight requests are not affected")
	return *env, nil
}

type AccessKeyDeleteIn struct {
	InstanceID  string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ID          uint64 `json:"access_key_id" jsonschema:"access key id"`
	ConfirmMask string `json:"confirm_masked_key" jsonschema:"exact masked_key of the access key; proves the target"`
}

func (a *API) accessKeyDelete(ctx context.Context, in AccessKeyDeleteIn) (Envelope, error) {
	p, err := accessKeyParam(in.ID)
	if err != nil {
		return Envelope{}, err
	}
	if err := a.verifyAccessKeyMask(ctx, in.InstanceID, in.ID, in.ConfirmMask); err != nil {
		return Envelope{}, err
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.access-keys.delete", p, nil, "", "", nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "clients using this key lose access immediately; the delete is not reversible")
	return *env, nil
}

// verifyAccessKeyMask reads the collection pages (bounded) and compares the
// masked key, so a delete/rotate names the exact target it intends to change.
func (a *API) verifyAccessKeyMask(ctx context.Context, instanceID string, id uint64, mask string) error {
	if mask == "" {
		return toolErr("INVALID_PARAMETER", "confirm_masked_key is required")
	}
	ctx, cancel := a.durationContext(ctx)
	defer cancel()
	for page := 1; page <= 10; page++ {
		q := url.Values{"page": {strconv.Itoa(page)}, "page_size": {"100"}}
		env, err := a.read(ctx, instanceID, "control.access-keys.list", nil, q)
		if err != nil {
			return err
		}
		var coll struct {
			Items []struct {
				ID        uint64 `json:"id"`
				MaskedKey string `json:"masked_key"`
			} `json:"items"`
			Pagination Pagination `json:"pagination"`
		}
		if err := json.Unmarshal(env.RawData(), &coll); err != nil {
			return toolErr("RESPONSE_SHAPE", "access key collection is not the documented shape")
		}
		for _, item := range coll.Items {
			if item.ID == id {
				if item.MaskedKey != mask {
					return toolErr("CONFIRMATION_MISMATCH", "confirm_masked_key does not match the live access key")
				}
				return nil
			}
		}
		if coll.Pagination.TotalPages > 0 && int64(page) >= coll.Pagination.TotalPages {
			break
		}
		if len(coll.Items) == 0 {
			break
		}
	}
	return toolErr("NOT_FOUND", "access key %d was not found in the scanned pages; refusing to mutate unverified", id)
}

type AccessKeyRotateIn struct {
	InstanceID     string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ID             uint64 `json:"access_key_id" jsonschema:"access key id"`
	ConfirmMask    string `json:"confirm_masked_key" jsonschema:"exact masked_key; rotation breaks every client using the old key"`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"optional UUID v4; reuse to retry the same rotation"`
}

func (a *API) accessKeyRotate(ctx context.Context, in AccessKeyRotateIn) (Envelope, error) {
	p, err := accessKeyParam(in.ID)
	if err != nil {
		return Envelope{}, err
	}
	if err := a.verifyAccessKeyMask(ctx, in.InstanceID, in.ID, in.ConfirmMask); err != nil {
		return Envelope{}, err
	}
	op := compat.MustLookup("control.access-keys.rotate")
	key, err := idemKeyFor(op, in.IdempotencyKey)
	if err != nil {
		return Envelope{}, err
	}
	_, env, err := a.invokeWithPost(ctx, in.InstanceID, op.ID, p, nil, map[string]any{}, key, func(env *Envelope) (string, string, error) {
		return a.handOffReturnedKey(env, op.ID, "access key rotation")
	})
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "every client using the previous key is disconnected until it receives the new value")
	return *env, nil
}

type AccessKeyIDIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ID         uint64 `json:"access_key_id" jsonschema:"access key id"`
}

func (a *API) accessKeyReveal(ctx context.Context, in AccessKeyIDIn) (Envelope, error) {
	p, err := accessKeyParam(in.ID)
	if err != nil {
		return Envelope{}, err
	}
	_, env, err := a.invokeWithPost(ctx, in.InstanceID, "control.access-keys.reveal", p, nil, nil, "", func(env *Envelope) (string, string, error) {
		return a.handOffReturnedKey(env, "control.access-keys.reveal", "access key reveal")
	})
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

type AccessKeyCostLimitResetIn struct {
	InstanceID string   `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ID         uint64   `json:"access_key_id" jsonschema:"access key id"`
	RuleIDs    []uint64 `json:"rule_ids,omitempty" jsonschema:"rule ids to reset; empty means upstream default"`
}

func (a *API) accessKeyCostLimitsReset(ctx context.Context, in AccessKeyCostLimitResetIn) (Envelope, error) {
	p, err := accessKeyParam(in.ID)
	if err != nil {
		return Envelope{}, err
	}
	body := map[string]any{}
	if len(in.RuleIDs) > 0 {
		body["rule_ids"] = in.RuleIDs
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.access-keys.cost-limits.reset", p, body, "", "", nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "resetting a cost limit restores spend headroom; it does not refund already-spent budget")
	return *env, nil
}

func (a *API) accessKeyRPM(ctx context.Context, in AccessKeyIDIn) (Envelope, error) {
	p, err := accessKeyParam(in.ID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.read(ctx, in.InstanceID, "control.access-keys.rpm", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func accessKeyParam(id uint64) (map[string]string, error) {
	v, err := uintParam("access_key_id", id)
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": v}, nil
}

// handOffReturnedKey moves a one-time secret out of the model-visible response.
// It is a post-send hook: the invoke boundary runs it before writing the
// applied journal phase, so the journal records the artifact id/sha256 and
// never a hash of the raw secret response.
func (a *API) handOffReturnedKey(env *Envelope, opID, note string) (string, string, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(env.RawData(), &payload); err != nil {
		return "", "", toolErr("RESPONSE_SHAPE", "secret response is not a JSON object")
	}
	rawKey, hasKey := payload["key"]
	if !hasKey {
		return hashBytes(env.RawData()), "", nil
	}
	var secret string
	_ = json.Unmarshal(rawKey, &secret)
	if a.Artifacts == nil {
		return "", "", toolErr("ARTIFACTS_DISABLED", "the upstream returned a one-time secret but no artifact root is configured; refusing to drop it silently")
	}
	meta, err := a.Artifacts.Put(artifacts.KindSecret, env.RawData(), artifacts.Meta{
		Operation: opID, Instance: env.InstanceID, Source: note,
		ContentType: "application/json", Note: "one-time access key secret",
	})
	if err != nil {
		return "", "", toolErr("ARTIFACT_WRITE_FAILED", "%s", err.Error())
	}
	delete(payload, "key")
	env.SetData(mustJSON(payload))
	env.Artifact = &meta
	masked := ""
	if rawMask, ok := payload["masked_key"]; ok {
		_ = json.Unmarshal(rawMask, &masked)
	}
	if masked == "" {
		masked = maskSecret(secret)
	}
	env.Meta = mergeMeta(env.Meta, map[string]string{"masked_key": masked})
	env.Warnings = append(env.Warnings,
		"the one-time key was written to an operator-only artifact; retrieve it with: gpt-load-mcp artifact get "+meta.ID)
	return meta.SHA256, meta.ID, nil
}

func mergeMeta(base, extra map[string]string) map[string]string {
	if base == nil {
		base = map[string]string{}
	}
	for k, v := range extra {
		base[k] = v
	}
	return base
}

func RegisterAccessKeys(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_access_keys_list", Title: "List access keys",
		Description: "List client access keys with the rc.67 collection filters (q, status, sort, group_id, expiry, page, page_size).",
		Annotations: readOnly(),
	}, a.accessKeysList)
	add(s, &mcp.Tool{
		Name: "gptload_access_key_options", Title: "Access key options",
		Description: "Return valid access key option values (cost limit kinds, statuses) for this release.",
		Annotations: readOnly(),
	}, a.accessKeyOptions)
	add(s, &mcp.Tool{
		Name: "gptload_access_key_create", Title: "Create an access key",
		Description: "Create an access key. The one-time secret goes to an operator artifact; the model sees metadata and a mask only.",
		Annotations: mutating(false, true),
	}, a.accessKeyCreate)
	add(s, &mcp.Tool{
		Name: "gptload_access_key_update", Title: "Update an access key",
		Description: "Update filters/limits/status/expiry. Idempotent via idempotency_key because rc.67 declares it for this route.",
		Annotations: mutating(false, true),
	}, a.accessKeyUpdate)
	add(s, &mcp.Tool{
		Name: "gptload_access_key_delete", Title: "Delete an access key",
		Description: "Delete an access key. Destructive; requires confirm_masked_key. Immediate loss of client access.",
		Annotations: mutating(true, false),
	}, a.accessKeyDelete)
	add(s, &mcp.Tool{
		Name: "gptload_access_key_rotate", Title: "Rotate an access key",
		Description: "Rotate an access key. The new secret goes to an operator artifact. Idempotent via idempotency_key.",
		Annotations: mutating(false, true),
	}, a.accessKeyRotate)
	add(s, &mcp.Tool{
		Name: "gptload_access_key_reveal", Title: "Reveal an access key (secret)",
		Description: "Reveal an access key into an operator-only artifact. The secret never enters the model context.",
		Annotations: mutating(false, false),
	}, a.accessKeyReveal)
	add(s, &mcp.Tool{
		Name: "gptload_access_key_cost_limits_reset", Title: "Reset access key cost limits",
		Description: "Reset cost limit windows for an access key. Does not refund already-spent budget.",
		Annotations: mutating(false, false),
	}, a.accessKeyCostLimitsReset)
	add(s, &mcp.Tool{
		Name: "gptload_access_key_rpm", Title: "Access key RPM peak",
		Description: "Return the observed RPM peak for an access key.",
		Annotations: readOnly(),
	}, a.accessKeyRPM)
	return []string{
		"gptload_access_keys_list", "gptload_access_key_options", "gptload_access_key_create",
		"gptload_access_key_update", "gptload_access_key_delete", "gptload_access_key_rotate",
		"gptload_access_key_reveal", "gptload_access_key_cost_limits_reset", "gptload_access_key_rpm",
	}
}

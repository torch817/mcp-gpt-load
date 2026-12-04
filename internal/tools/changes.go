package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/artifacts"
	"github.com/torch817/mcp-gpt-load/internal/journal"
)

type ArtifactsListIn struct {
	Kind  string `json:"kind,omitempty" jsonschema:"optional filter: secret|config|report|snapshot"`
	Limit int    `json:"limit,omitempty" jsonschema:"default 50, max 500"`
}

type ArtifactsOut struct {
	Items     []artifacts.Meta `json:"items"`
	Root      string           `json:"artifact_root"`
	Note      string           `json:"note"`
	Matched   int              `json:"matched"`
	Truncated bool             `json:"truncated"`
	Omitted   int              `json:"omitted"`
}

func (a *API) artifactsList(ctx context.Context, in ArtifactsListIn) (ArtifactsOut, error) {
	_ = ctx
	if a.Artifacts == nil {
		return ArtifactsOut{}, toolErr("ARTIFACTS_DISABLED", "no artifact root configured")
	}
	items, err := a.Artifacts.List()
	if err != nil {
		return ArtifactsOut{}, toolErr("ARTIFACT_READ_FAILED", "%s", err.Error())
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	var filtered []artifacts.Meta
	for _, item := range items {
		if in.Kind != "" && string(item.Kind) != in.Kind {
			continue
		}
		filtered = append(filtered, item)
	}
	matched := len(filtered)
	truncated := matched > limit
	if truncated {
		filtered = filtered[:limit]
	}
	note := "metadata only; payloads are readable solely through the local CLI (gpt-load-mcp artifact get <id>)"
	if in.Limit > 500 {
		note += "; limit was capped at 500"
	}
	return ArtifactsOut{Items: filtered, Root: a.Artifacts.Root(), Note: note,
		Matched: matched, Truncated: truncated, Omitted: matched - len(filtered)}, nil
}

type ArtifactIDIn struct {
	ArtifactID string `json:"artifact_id" jsonschema:"artifact id returned by a secret/export tool"`
}

type ArtifactMetaOut struct {
	Meta artifacts.Meta `json:"artifact"`
	Note string         `json:"note"`
}

func (a *API) artifactMetadata(ctx context.Context, in ArtifactIDIn) (ArtifactMetaOut, error) {
	_ = ctx
	if a.Artifacts == nil {
		return ArtifactMetaOut{}, toolErr("ARTIFACTS_DISABLED", "no artifact root configured")
	}
	meta, err := a.Artifacts.Meta(in.ArtifactID)
	if err != nil {
		return ArtifactMetaOut{}, toolErr("ARTIFACT_NOT_FOUND", "artifact is missing, expired or invalid")
	}
	return ArtifactMetaOut{Meta: meta,
		Note: "content is intentionally unavailable through MCP; an operator reads it locally"}, nil
}

type ArtifactDeleteOut struct {
	Deleted bool   `json:"deleted"`
	ID      string `json:"artifact_id"`
}

func (a *API) artifactDelete(ctx context.Context, in ArtifactIDIn) (ArtifactDeleteOut, error) {
	_ = ctx
	if a.Artifacts == nil {
		return ArtifactDeleteOut{}, toolErr("ARTIFACTS_DISABLED", "no artifact root configured")
	}
	if err := a.Artifacts.Delete(in.ArtifactID); err != nil {
		return ArtifactDeleteOut{}, toolErr("ARTIFACT_DELETE_FAILED", "%s", err.Error())
	}
	return ArtifactDeleteOut{Deleted: true, ID: in.ArtifactID}, nil
}

// --- change sets -------------------------------------------------------------

// ChangeStep is one planned operation. Only operations that never carry secret
// input are accepted: credential imports and reveals stay direct tool calls.
type ChangeStep struct {
	Op                string         `json:"op" jsonschema:"group_settings_update|group_channel_update|group_models_update|group_create|group_delete|credential_update|credential_delete|credentials_batch|access_key_update|access_key_cost_limits_reset|model_price_update|proxy_update|proxy_batch|settings_update"`
	GroupID           uint64         `json:"group_id,omitempty"`
	CredentialID      uint64         `json:"credential_id,omitempty"`
	AccessKeyID       uint64         `json:"access_key_id,omitempty"`
	ProxyID           uint64         `json:"proxy_id,omitempty"`
	PriceID           uint64         `json:"price_id,omitempty"`
	ConfirmName       string         `json:"confirm_name,omitempty" jsonschema:"group_delete: exact current group name; proxy_update: proxy name; also accepted as a backwards-compatible alias for the group_create name"`
	ConfirmMask       string         `json:"confirm_mask,omitempty" jsonschema:"required for credential_delete"`
	Settings          map[string]any `json:"settings,omitempty" jsonschema:"keyed settings document for the global settings_update op only"`
	ChannelID         string         `json:"channel_id,omitempty"`
	ConfirmSameTarget bool           `json:"confirm_same_target,omitempty"`
	Models            any            `json:"models,omitempty" jsonschema:"group_create and group_models_update: rc.67 group model array; every entry needs id and alias_enabled"`
	Name              *string        `json:"name,omitempty" jsonschema:"group_create: new group name (confirm_name is accepted as a legacy alias); group_settings_update, credential_update and access_key_update: new object name"`
	Status            *string        `json:"status,omitempty"`
	Enabled           *bool          `json:"enabled,omitempty" jsonschema:"group_settings_update: enable/disable the group"`
	ValidationModel   *string        `json:"validation_model,omitempty"`
	Overrides         any            `json:"overrides,omitempty"`
	Proxy             any            `json:"proxy,omitempty"`
	URL               string         `json:"url,omitempty" jsonschema:"proxy_update: new proxy URL; destination policy applies"`
	WeightManual      *int           `json:"weight_manual,omitempty"`
	Action            string         `json:"action,omitempty" jsonschema:"credentials_batch: enable|disable|delete|restore; proxy_batch: enable|disable|delete"`
	IDs               []uint64       `json:"ids,omitempty" jsonschema:"credential or proxy ids for batch operations"`
	Price             *PricePatch    `json:"price,omitempty"`
	PriceMultiplier   *string        `json:"price_multiplier,omitempty"`
	Priority          *int32         `json:"priority,omitempty"`
	Params            any            `json:"params,omitempty"`
	ConnectionType    string         `json:"connection_type,omitempty"`
}

type ChangePreviewIn struct {
	InstanceID     string       `json:"instance_id,omitempty" jsonschema:"configured instance id; plan is bound to it"`
	Summary        string       `json:"summary" jsonschema:"human summary of the intent"`
	Steps          []ChangeStep `json:"steps" jsonschema:"ordered steps, max limits.max_batch"`
	ExpiresMinutes int          `json:"expires_minutes,omitempty" jsonschema:"plan lifetime, default 60, max 1440"`
}

type ChangePlanOut struct {
	PlanID     string         `json:"plan_id"`
	InstanceID string         `json:"instance_id"`
	ExpiresAt  string         `json:"expires_at"`
	Reversible bool           `json:"reversible"`
	Risk       string         `json:"risk"`
	Steps      []PlanStepView `json:"steps"`
	Approval   string         `json:"approval_state"`
	Next       string         `json:"next"`
	Warnings   []string       `json:"warnings,omitempty"`
}

type PlanStepView struct {
	Index        int    `json:"index"`
	Op           string `json:"op"`
	Target       string `json:"target"`
	Irreversible bool   `json:"irreversible"`
	Fingerprint  string `json:"expected_before_fingerprint,omitempty"`
	Validation   string `json:"validation"`
}

var changeOps = map[string]bool{
	"group_settings_update": true, "group_channel_update": true, "group_models_update": true,
	"group_create": true, "group_delete": true, "credential_update": true, "credential_delete": true,
	"credentials_batch": true, "access_key_update": true, "access_key_cost_limits_reset": true,
	"model_price_update": true, "proxy_update": true, "proxy_batch": true, "settings_update": true,
}

func (a *API) changePreview(ctx context.Context, in ChangePreviewIn) (ChangePlanOut, error) {
	if a.Journal == nil {
		return ChangePlanOut{}, toolErr("JOURNAL_DISABLED", "change sets need a state directory/journal")
	}
	if err := requireNonEmpty("summary", in.Summary); err != nil {
		return ChangePlanOut{}, err
	}
	if len(in.Steps) == 0 {
		return ChangePlanOut{}, toolErr("INVALID_PARAMETER", "steps is required")
	}
	if len(in.Steps) > a.Config.Limits.MaxBatch {
		return ChangePlanOut{}, toolErr("LIMIT_EXCEEDED", "at most %d steps per plan", a.Config.Limits.MaxBatch)
	}
	plan := journal.Plan{
		ID:         journal.NewID(),
		Instance:   in.InstanceID,
		CreatedAt:  time.Now().UTC(),
		Summary:    in.Summary,
		Reversible: true,
		Risk:       "medium",
	}
	minutes := in.ExpiresMinutes
	if minutes <= 0 {
		minutes = 60
	}
	if minutes > 24*60 {
		minutes = 24 * 60
	}
	plan.ExpiresAt = plan.CreatedAt.Add(time.Duration(minutes) * time.Minute)

	out := ChangePlanOut{PlanID: plan.ID, InstanceID: in.InstanceID, ExpiresAt: plan.ExpiresAt.Format(time.RFC3339)}
	allowUnapproved := a.Policy.AllowUnapprovedApply()
	for i, step := range in.Steps {
		if !changeOps[step.Op] {
			return ChangePlanOut{}, toolErr("INVALID_STEP", "step %d: op %q is not allowed in a change set (secret-bearing and probe operations must be called directly)", i, step.Op)
		}
		view, upstreamOp, target, irreversible, fingerprint, err := a.validateStep(ctx, i, in.InstanceID, step)
		if err != nil {
			return ChangePlanOut{}, err
		}
		params, err := json.Marshal(step)
		if err != nil {
			return ChangePlanOut{}, toolErr("INVALID_STEP", "step %d could not be encoded", i)
		}
		plan.Steps = append(plan.Steps, journal.PlanStep{
			Index: i, Op: step.Op, Operation: upstreamOp, Instance: in.InstanceID,
			Target: target, Body: params, Irreversible: irreversible, ExpectedBefore: fingerprint,
		})
		if irreversible {
			plan.Reversible = false
			plan.Risk = "critical"
		}
		out.Steps = append(out.Steps, view)
	}
	if err := a.Journal.SavePlan(plan); err != nil {
		switch {
		case errors.Is(err, journal.ErrPlanLimit):
			return ChangePlanOut{}, toolErr("JOURNAL_LIMIT", "%s", err.Error())
		case errors.Is(err, journal.ErrPlanInsecure):
			return ChangePlanOut{}, toolErr("INVALID_STEP", "%s", err.Error())
		case errors.Is(err, journal.ErrJournalFull):
			return ChangePlanOut{}, toolErr("JOURNAL_FULL", "%s", err.Error())
		case errors.Is(err, journal.ErrCorrupt):
			return ChangePlanOut{}, toolErr("JOURNAL_WRITE_FAILED", "%s", err.Error())
		default:
			return ChangePlanOut{}, toolErr("JOURNAL_WRITE_FAILED", "%s", err.Error())
		}
	}
	out.Reversible = plan.Reversible
	out.Risk = plan.Risk
	out.Approval = "pending-operator-approval"
	out.Next = "review the plan, then approve it locally: gpt-load-mcp approve " + plan.ID
	if allowUnapproved {
		out.Approval = "delegated-by-config"
		out.Next = "policy.allow_unapproved_apply is set: gptload_change_apply will run without a separate approval"
	}
	if !plan.Reversible {
		out.Warnings = append(out.Warnings, "the plan contains irreversible steps (deletes); this server cannot roll them back")
	}
	out.Warnings = append(out.Warnings, "preview recorded the expected-before fingerprint read at plan time; upstream has no CAS, so a concurrent panel edit can still win")
	return out, nil
}

func (a *API) validateStep(ctx context.Context, index int, instanceID string, step ChangeStep) (PlanStepView, string, string, bool, string, error) {
	view := PlanStepView{Index: index, Op: step.Op}
	var upstreamOp, target, fingerprint string
	irreversible := false
	if err := rejectCredentialShapes(index, step); err != nil {
		return view, "", "", false, "", err
	}
	switch step.Op {
	case "group_settings_update":
		if step.GroupID == 0 {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: group_id is required", index)
		}
		if step.Priority == nil && step.PriceMultiplier == nil && step.Name == nil && step.Enabled == nil &&
			step.WeightManual == nil && step.ValidationModel == nil && step.Params == nil && step.Overrides == nil && step.Proxy == nil {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: at least one group settings field is required", index)
		}
		upstreamOp = "control.groups.settings.update"
		target = "group:" + itoa64(int64(step.GroupID))
		// The group settings proxy object is the same rc.67
		// outboundproxy.Config as the global one, and params is the same
		// channel-parameter document a create carries; check both at preview so
		// a denied destination never becomes a stored plan.
		if step.Proxy != nil || step.Params != nil {
			if err := a.guardBodyTargets(ctx, instanceID, map[string]any{"proxy": step.Proxy, "params": step.Params}); err != nil {
				return view, "", "", false, "", err
			}
		}
	case "group_channel_update":
		if step.GroupID == 0 || step.ChannelID == "" {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: group_id and channel_id are required", index)
		}
		upstreamOp = "control.groups.channel.update"
		target = "group:" + itoa64(int64(step.GroupID)) + "/channel"
	case "group_models_update":
		if step.GroupID == 0 || step.Models == nil {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: group_id and models are required", index)
		}
		if err := validateStepModels(index, step.Models); err != nil {
			return view, "", "", false, "", err
		}
		upstreamOp = "control.groups.models.update"
		target = "group:" + itoa64(int64(step.GroupID)) + "/models"
	case "group_create":
		createName, nameErr := groupCreateStepName(index, step)
		if nameErr != nil {
			return view, "", "", false, "", nameErr
		}
		if createName == "" || step.ChannelID == "" || step.ConnectionType == "" {
			return view, "", "", false, "", toolErr("INVALID_STEP",
				"step %d: name (or the backwards-compatible confirm_name), channel_id and connection_type are required", index)
		}
		if step.Models == nil {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: models is required by rc.67 (an empty array is valid)", index)
		}
		if err := validateStepModels(index, step.Models); err != nil {
			return view, "", "", false, "", err
		}
		// Share the request-body destination guard with the apply path: a
		// denied params/endpoint (azure) or proxy destination must never become
		// a stored plan.
		if err := a.guardBodyTargets(ctx, instanceID, map[string]any{"params": step.Params, "proxy": step.Proxy}); err != nil {
			return view, "", "", false, "", err
		}
		upstreamOp = "control.groups.create"
		target = "group:new:" + createName
	case "group_delete":
		if step.GroupID == 0 || step.ConfirmName == "" {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: group_id and confirm_name are required", index)
		}
		upstreamOp = "control.groups.delete"
		target = "group:" + itoa64(int64(step.GroupID))
		irreversible = true
	case "credential_update":
		if step.GroupID == 0 || step.CredentialID == 0 {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: group_id and credential_id are required", index)
		}
		if step.Name == nil && step.Status == nil && step.WeightManual == nil {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: name, status or weight_manual is required", index)
		}
		upstreamOp = "control.group-credentials.update"
		target = "credential:" + itoa64(int64(step.CredentialID))
	case "credential_delete":
		if step.GroupID == 0 || step.CredentialID == 0 || step.ConfirmMask == "" {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: group_id, credential_id and confirm_mask are required", index)
		}
		upstreamOp = "control.group-credentials.delete"
		target = "credential:" + itoa64(int64(step.CredentialID))
		irreversible = true
	case "credentials_batch":
		if step.GroupID == 0 || len(step.IDs) == 0 {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: group_id and ids are required", index)
		}
		switch step.Action {
		case "enable", "disable", "restore":
		case "delete":
			irreversible = true
		default:
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: action must be enable|disable|delete|restore", index)
		}
		upstreamOp = "control.group-credentials.batch"
		target = "group:" + itoa64(int64(step.GroupID)) + "/credentials:batch"
	case "access_key_update":
		if step.AccessKeyID == 0 {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: access_key_id is required", index)
		}
		upstreamOp = "control.access-keys.update"
		target = "access_key:" + itoa64(int64(step.AccessKeyID))
	case "access_key_cost_limits_reset":
		if step.AccessKeyID == 0 {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: access_key_id is required", index)
		}
		upstreamOp = "control.access-keys.cost-limits.reset"
		target = "access_key:" + itoa64(int64(step.AccessKeyID))
	case "model_price_update":
		if step.PriceID == 0 || step.Price == nil {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: price_id and price are required", index)
		}
		if _, err := step.Price.body(false); err != nil {
			return view, "", "", false, "", err
		}
		upstreamOp = "control.model-prices.update"
		target = "price:" + itoa64(int64(step.PriceID))
	case "proxy_update":
		if step.ProxyID == 0 || step.ConfirmName == "" || step.URL == "" {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: proxy_id, name and url are required", index)
		}
		if err := a.Policy.CheckTarget(step.URL); err != nil {
			return view, "", "", false, "", err
		}
		upstreamOp = "control.proxies.update"
		target = "proxy:" + itoa64(int64(step.ProxyID))
	case "proxy_batch":
		if len(step.IDs) == 0 {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: ids are required", index)
		}
		switch step.Action {
		case "enable", "disable":
		case "delete":
			irreversible = true
		default:
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: action must be enable|disable|delete", index)
		}
		upstreamOp = "control.proxies.batch"
		target = "proxies:batch"
	case "settings_update":
		if step.Settings == nil {
			return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: settings is required", index)
		}
		for key := range step.Settings {
			if !settingsKeys[key] {
				return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: settings key %q is not part of the rc.67 surface", index, key)
			}
		}
		upstreamOp = "control.settings.update"
		target = "settings:global"
		// Share the request-body guard: it mirrors the upstream decoder for
		// proxy_config (case-insensitive members, collisions refused) and
		// resolves a managed proxy reference before the plan is stored.
		if err := a.guardBodyTargets(ctx, instanceID, map[string]any{"settings": step.Settings}); err != nil {
			return view, "", "", false, "", err
		}
	default:
		return view, "", "", false, "", toolErr("INVALID_STEP", "step %d: unknown op %q", index, step.Op)
	}
	// Every op that overwrites an existing object records an expected-before
	// fingerprint. A read that fails, or yields no usable document, refuses the
	// preview instead of recording an empty hash that apply would skip.
	if requiresExpectedBefore(step.Op) {
		var fpErr error
		if step.Op == "settings_update" {
			fingerprint, fpErr = a.settingsFingerprint(ctx, instanceID)
		} else {
			fingerprint, fpErr = a.groupFingerprint(ctx, instanceID, step.GroupID)
		}
		if fpErr != nil {
			return view, "", "", false, "", previewFingerprintError(index, step.Op, fpErr)
		}
	}
	view.Target = target
	view.Irreversible = irreversible
	view.Fingerprint = fingerprint
	view.Validation = "accepted by the local validator; upstream validates again on apply"
	return view, upstreamOp, target, irreversible, fingerprint, nil
}

// groupCreateStepName resolves the group name of a group_create step. `name` is
// the documented field; `confirm_name` remains accepted because plan files,
// clone and migration callers written before the fix carry it. Supplying both
// with different values is contradictory: the plan would silently create a
// group under one of them, so it is refused instead of guessed.
func groupCreateStepName(index int, step ChangeStep) (string, error) {
	fromName := ""
	if step.Name != nil {
		fromName = *step.Name
	}
	fromConfirm := step.ConfirmName
	named := strings.TrimSpace(fromName) != ""
	confirmed := strings.TrimSpace(fromConfirm) != ""
	if named && confirmed && fromName != fromConfirm {
		return "", toolErr("INVALID_STEP",
			"step %d: name %q and confirm_name %q disagree for group_create; supply one name", index, fromName, fromConfirm)
	}
	if named {
		return fromName, nil
	}
	return fromConfirm, nil
}

// validateStepModels rejects a model document that the apply path is guaranteed
// to refuse, so preview and apply agree on what is executable.
func validateStepModels(index int, raw any) error {
	models, err := planGroupModels(raw)
	if err != nil {
		return toolErr("INVALID_STEP", "step %d: %s", index, AsToolError(err).Message)
	}
	if _, err := groupModelsForRequest(models); err != nil {
		return toolErr("INVALID_STEP", "step %d: %s", index, AsToolError(err).Message)
	}
	return nil
}

// rejectCredentialShapes keeps the promise that a plan never stores credential
// input: URL userinfo and a short list of credential key names are refused at
// preview. The check is narrow and fail-closed rather than a general secret
// classifier, and it never strips a field: a plan that would carry one is
// refused, so nothing is persisted without the operator seeing why.
func rejectCredentialShapes(index int, step ChangeStep) error {
	encoded, err := json.Marshal(step)
	if err != nil {
		return toolErr("INVALID_STEP", "step %d could not be encoded", index)
	}
	shape, err := journal.CredentialShapeJSON(encoded)
	if err != nil {
		return toolErr("INVALID_STEP", "step %d could not be decoded", index)
	}
	if shape != "" {
		return toolErr("INVALID_STEP",
			"step %d: %s is a credential and cannot be stored in a plan; call the secret-bearing tool directly", index, shape)
	}
	return nil
}

// requiresExpectedBefore reports whether an op overwrites an object it can
// fingerprint. These ops must carry a non-empty expected-before value; a plan
// without one (legacy or hand-edited) is refused at apply. Creates and ops
// with no fingerprint source are exempt: there is no earlier object to lose.
func requiresExpectedBefore(op string) bool {
	switch op {
	case "group_settings_update", "group_channel_update", "group_models_update", "group_delete", "settings_update":
		return true
	}
	return false
}

// previewFingerprintError refuses a preview whose expected-before read failed,
// so a plan can never be recorded without the precondition it needs.
func previewFingerprintError(index int, op string, err error) error {
	readCode := AsToolError(err).Code
	return &ToolError{Code: "PRECONDITION_READ_FAILED",
		Message: "step " + itoa64(int64(index)) + ": the object could not be read to record an expected-before fingerprint, so the write could only apply blind; nothing was planned",
		Details: mustJSON(map[string]string{"op": op, "read_error": readCode})}
}

func (a *API) groupFingerprint(ctx context.Context, instanceID string, groupID uint64) (string, error) {
	env, err := a.read(ctx, instanceID, "control.groups.settings.get", map[string]string{"group_id": itoa64(int64(groupID))}, nil)
	if err != nil {
		return "", err
	}
	if problem := groupSettingsProblem(env.RawData()); problem != "" {
		return "", toolErr("PRECONDITION_UNAVAILABLE", "the group settings read returned no usable document to fingerprint: %s", problem)
	}
	fp := documentFingerprint(env.RawData())
	if fp == "" {
		return "", toolErr("PRECONDITION_UNAVAILABLE", "the group settings read returned no usable document to fingerprint")
	}
	return fp, nil
}

func (a *API) settingsFingerprint(ctx context.Context, instanceID string) (string, error) {
	env, err := a.read(ctx, instanceID, "control.settings.get", nil, nil)
	if err != nil {
		return "", err
	}
	if problem := settingsValuesProblem(env.RawData()); problem != "" {
		return "", toolErr("PRECONDITION_UNAVAILABLE", "the global settings read returned no usable values document to fingerprint: %s", problem)
	}
	fp := fingerprintOf(env.RawData(), "values")
	if fp == "" {
		return "", toolErr("PRECONDITION_UNAVAILABLE", "the global settings read returned no values document to fingerprint")
	}
	return fp, nil
}

type ChangeApplyIn struct {
	PlanID      string `json:"plan_id" jsonschema:"plan id from gptload_change_preview"`
	StopOnError bool   `json:"stop_on_error,omitempty" jsonschema:"stop after the first failed step instead of continuing"`
}

type StepResult struct {
	Index     int    `json:"index"`
	Op        string `json:"op"`
	Target    string `json:"target"`
	Status    string `json:"status"`
	ErrorCode string `json:"error_code,omitempty"`
	Message   string `json:"message,omitempty"`
	Readback  bool   `json:"readback_observed"`
	// MutationID identifies this step's journal attempt (the same id is in
	// success meta and in error details). A pre-send refusal has no attempt.
	MutationID string `json:"mutation_id,omitempty"`
	// IdempotencyKey is reported when a failed write may have committed and
	// the route documents a key, so the step can be replayed under that key
	// instead of repeating the intent under a new one.
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type ChangeApplyOut struct {
	PlanID     string       `json:"plan_id"`
	InstanceID string       `json:"instance_id"`
	Status     string       `json:"status"`
	Steps      []StepResult `json:"steps"`
	Warnings   []string     `json:"warnings"`
	Reconcile  string       `json:"reconcile_hint,omitempty"`
}

func (a *API) changeApply(ctx context.Context, in ChangeApplyIn) (ChangeApplyOut, error) {
	if a.Journal == nil {
		return ChangeApplyOut{}, toolErr("JOURNAL_DISABLED", "change sets need a journal")
	}
	ctx, cancel := a.durationContext(ctx)
	defer cancel()
	plan, err := a.Journal.LoadPlan(in.PlanID)
	if err != nil {
		return ChangeApplyOut{}, planLoadError(err)
	}
	if time.Now().UTC().After(plan.ExpiresAt) {
		return ChangeApplyOut{}, toolErr("PLAN_EXPIRED", "plan expired at %s; create a new preview", plan.ExpiresAt.Format(time.RFC3339))
	}
	if plan.Approval == nil {
		if err := a.Policy.AuthorizeApply(); err != nil {
			return ChangeApplyOut{}, err
		}
	}
	// ClaimApply is the single admission point: it re-checks cancel/started
	// state and writes the durable claim under a per-plan lock, so a concurrent
	// apply cannot execute the same plan twice and a cancel cannot slip between
	// the check and the first side effect.
	if err := a.Journal.ClaimApply(plan.ID); err != nil {
		switch {
		case errors.Is(err, journal.ErrPlanCancelled):
			return ChangeApplyOut{}, toolErr("PLAN_CANCELLED", "plan %s was cancelled and is terminal; create a new preview", plan.ID)
		case errors.Is(err, journal.ErrPlanAlreadyStarted):
			return ChangeApplyOut{}, toolErr("PLAN_ALREADY_STARTED", "plan %s already has executed steps or an apply claim; use gptload_operation_reconcile", plan.ID)
		case errors.Is(err, journal.ErrJournalFull):
			return ChangeApplyOut{}, toolErr("JOURNAL_FULL", "%s", err.Error())
		case errors.Is(err, journal.ErrCorrupt):
			return ChangeApplyOut{}, toolErr("JOURNAL_READ_FAILED", "%s", err.Error())
		default:
			return ChangeApplyOut{}, toolErr("JOURNAL_WRITE_FAILED", "%s", err.Error())
		}
	}
	out := ChangeApplyOut{PlanID: plan.ID, InstanceID: plan.Instance, Status: "applied"}
	journalFailed := false
	for _, step := range plan.Steps {
		if err := ctx.Err(); err != nil {
			out.Steps = append(out.Steps, StepResult{Index: step.Index, Op: step.Op, Target: step.Target, Status: "cancelled"})
			out.Status = "partial"
			break
		}
		// The step-scoped journal correlation is passed down to invoke, which
		// writes the single intent/terminal pair. Step-level appends are gone,
		// so a 3-step plan records 6 step entries, not 9 or 12.
		trace := &journalTrace{}
		stepCtx := withPlanJournal(ctx, plan.ID, step.Index, step.Op, trace)
		env, execErr := a.executeStep(stepCtx, plan.Instance, step)
		result := StepResult{Index: step.Index, Op: step.Op, Target: step.Target}
		if execErr != nil {
			te := AsToolError(execErr)
			result.ErrorCode = te.Code
			result.Message = te.Message
			result.IdempotencyKey = idempotencyKeyFrom(te)
			result.MutationID = mutationIDFrom(te)
			switch te.Code {
			case "UPSTREAM_TIMEOUT", "CANCELLED", "UPSTREAM_UNAVAILABLE", "OUTCOME_UNKNOWN":
				result.Status = "unknown"
				out.Status = "partial_unknown"
			default:
				result.Status = "failed"
				if out.Status == "applied" {
					out.Status = "partial"
				}
			}
			switch {
			case trace.intentWritten && !trace.terminalWritten:
				// The send happened but its terminal record is missing: keep
				// the intent and report an incomplete journal, never success.
				journalFailed = true
			case !trace.intentWritten:
				// A pre-send refusal (validation, fingerprint, destination
				// guard) has no attempt yet: record the one failed phase. The
				// journal stores the code, never the upstream message.
				opID := step.Op
				if err := a.Journal.Append(journal.Entry{PlanID: plan.ID, StepIndex: step.Index, Tool: step.Op,
					Operation: opID, Status: journal.StatusFailed, ErrorCode: te.Code}); err != nil {
					journalFailed = true
				}
			}
			out.Steps = append(out.Steps, result)
			if in.StopOnError {
				out.Warnings = append(out.Warnings, "stopped after the first failure; remaining steps were not attempted")
				break
			}
			continue
		}
		result.Status = "applied"
		if env != nil {
			if env.Meta != nil {
				result.MutationID = env.Meta["mutation_id"]
			}
			if env.Readback != nil {
				result.Readback = true
			}
		}
		out.Steps = append(out.Steps, result)
	}
	if out.Status == "applied" {
		if err := a.Journal.Append(journal.Entry{PlanID: plan.ID, StepIndex: -1, Operation: "plan.apply", Status: journal.StatusApplied}); err != nil {
			journalFailed = true
		}
	} else {
		if err := a.Journal.Append(journal.Entry{PlanID: plan.ID, StepIndex: -1, Operation: "plan.apply", Status: journal.StatusPartial, Detail: out.Status}); err != nil {
			journalFailed = true
		}
		out.Reconcile = "run gptload_operation_reconcile with this plan_id before retrying anything"
		out.Warnings = append(out.Warnings, "partial result: this server never reports success for a plan with failed or unknown steps")
	}
	if journalFailed {
		out.Status = "partial_unknown"
		out.Reconcile = "the local journal could not record one or more outcomes; run gptload_operation_reconcile before any retry"
		out.Warnings = append(out.Warnings, "journal write failed: the on-disk record is incomplete, so this plan is reported unknown rather than applied")
	}
	return out, nil
}

func stepStatus(s string) journal.Status {
	switch s {
	case "applied":
		return journal.StatusApplied
	case "unknown":
		return journal.StatusUnknown
	case "cancelled":
		return journal.StatusCancelled
	}
	return journal.StatusFailed
}

// idempotencyKeyFrom extracts the reported key from an OUTCOME_UNKNOWN error.
// It is a random UUID, not a secret, and was already visible on success.
func idempotencyKeyFrom(te *ToolError) string {
	if te == nil || te.Code != "OUTCOME_UNKNOWN" || len(te.Details) == 0 {
		return ""
	}
	var details struct {
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := json.Unmarshal(te.Details, &details); err != nil {
		return ""
	}
	return details.IdempotencyKey
}

// mutationIDFrom extracts the attempt id from a tool error's details.
func mutationIDFrom(te *ToolError) string {
	if te == nil || len(te.Details) == 0 {
		return ""
	}
	var details struct {
		MutationID string `json:"mutation_id"`
	}
	if err := json.Unmarshal(te.Details, &details); err != nil {
		return ""
	}
	return details.MutationID
}

// durationContext bounds one tool call by limits.max_duration_ms.
func (a *API) durationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ms := a.Config.Limits.MaxDurationMS
	if ms <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
}

// checkExpectedBefore re-reads the object a step will overwrite and compares it
// with the fingerprint recorded at preview time. Ops that overwrite an existing
// object must carry that fingerprint: a plan without one (legacy, hand-edited or
// malformed) is refused rather than applied blind. A read that fails or produces
// no fingerprint is unknown, so the write is refused too.
func (a *API) checkExpectedBefore(ctx context.Context, instanceID string, step journal.PlanStep) error {
	if step.ExpectedBefore == "" {
		if requiresExpectedBefore(step.Op) {
			return toolErr("PRECONDITION_UNAVAILABLE", "step %d (%s) has no expected-before fingerprint; refusing a plan that could only apply blind (create a new preview)", step.Index, step.Op)
		}
		return nil
	}
	got, err := a.fingerprintForStep(ctx, instanceID, step)
	if err != nil {
		te := AsToolError(err)
		return &ToolError{Code: "PRECONDITION_READ_FAILED",
			Message: "the object could not be re-read before the write; refusing to apply blind",
			Details: mustJSON(map[string]string{"read_error": te.Code})}
	}
	if got == "" {
		return toolErr("PRECONDITION_UNAVAILABLE", "no fingerprint is available for step %d; refusing to overwrite an unverified object", step.Index)
	}
	if got != step.ExpectedBefore {
		return &ToolError{Code: "PRECONDITION_FAILED",
			Message: "the object changed since the plan was previewed; re-read it and create a new plan",
			Details: mustJSON(map[string]string{"expected": step.ExpectedBefore, "observed": got})}
	}
	return nil
}

// isNotFound reports whether a readback failed because the object is absent.
func isNotFound(err error) bool {
	code := AsToolError(err).Code
	return code == "UPSTREAM_NOT_FOUND" || code == "NOT_FOUND"
}

func (a *API) fingerprintForStep(ctx context.Context, instanceID string, step journal.PlanStep) (string, error) {
	var in ChangeStep
	if err := json.Unmarshal(step.Body, &in); err != nil {
		return "", toolErr("PLAN_CORRUPT", "step %d payload is not decodable", step.Index)
	}
	switch step.Op {
	case "group_settings_update", "group_channel_update", "group_models_update", "group_delete":
		env, err := a.read(ctx, instanceID, "control.groups.settings.get", map[string]string{"group_id": itoa64(int64(in.GroupID))}, nil)
		if err != nil {
			return "", err
		}
		if problem := groupSettingsProblem(env.RawData()); problem != "" {
			return "", toolErr("PRECONDITION_UNAVAILABLE", "the group settings read returned no usable document to fingerprint: %s", problem)
		}
		return documentFingerprint(env.RawData()), nil
	case "settings_update":
		env, err := a.read(ctx, instanceID, "control.settings.get", nil, nil)
		if err != nil {
			return "", err
		}
		if problem := settingsValuesProblem(env.RawData()); problem != "" {
			return "", toolErr("PRECONDITION_UNAVAILABLE", "the global settings read returned no usable values document to fingerprint: %s", problem)
		}
		return fingerprintOf(env.RawData(), "values"), nil
	}
	return "", toolErr("PRECONDITION_UNAVAILABLE", "step op %q has no fingerprint source", step.Op)
}

// planGroupModels decodes the untyped models member of a change step into the
// typed rc.67 group model document. Plan JSON is the only place the document
// stays untyped, so this is where it is checked before a handler sees it.
func planGroupModels(raw any) ([]GroupModelIn, error) {
	if raw == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, toolErr("PLAN_CORRUPT", "step models cannot be re-encoded")
	}
	var models []GroupModelIn
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&models); err != nil {
		return nil, toolErr("INVALID_PARAMETER", "step models do not match the rc.67 group model document: %s", err.Error())
	}
	return models, nil
}

func (a *API) executeStep(ctx context.Context, instanceID string, step journal.PlanStep) (*Envelope, error) {
	var in ChangeStep
	if err := json.Unmarshal(step.Body, &in); err != nil {
		return nil, toolErr("PLAN_CORRUPT", "step %d payload is not decodable", step.Index)
	}
	if err := a.checkExpectedBefore(ctx, instanceID, step); err != nil {
		return nil, err
	}
	switch step.Op {
	case "group_settings_update":
		env, err := a.groupSettingsUpdate(ctx, GroupSettingsUpdateIn{
			InstanceID: instanceID, GroupID: in.GroupID,
			Priority: in.Priority, PriceMultiplier: in.PriceMultiplier, Name: in.Name,
			Params: in.Params, ValidationModel: in.ValidationModel, Enabled: in.Enabled,
			WeightManual: in.WeightManual, Overrides: in.Overrides, Proxy: in.Proxy,
		})
		return &env, err
	case "group_channel_update":
		env, err := a.groupChannelUpdate(ctx, GroupChannelUpdateIn{
			InstanceID: instanceID, GroupID: in.GroupID, ChannelID: in.ChannelID, ConfirmSameTarget: in.ConfirmSameTarget,
		})
		return &env, err
	case "group_models_update":
		models, err := planGroupModels(in.Models)
		if err != nil {
			return nil, err
		}
		env, err := a.groupModelsUpdate(ctx, GroupModelsUpdateIn{InstanceID: instanceID, GroupID: in.GroupID, Models: models})
		return &env, err
	case "group_create":
		models, err := planGroupModels(in.Models)
		if err != nil {
			return nil, err
		}
		createName, nameErr := groupCreateStepName(step.Index, in)
		if nameErr != nil {
			return nil, nameErr
		}
		env, err := a.groupCreate(ctx, GroupCreateIn{
			InstanceID: instanceID, Name: createName, ChannelID: in.ChannelID,
			ConnectionType: in.ConnectionType, Params: in.Params, Models: models,
			Priority: in.Priority, PriceMultiplier: in.PriceMultiplier,
		})
		return &env, err
	case "group_delete":
		env, err := a.groupDelete(ctx, GroupDeleteIn{InstanceID: instanceID, GroupID: in.GroupID, ConfirmName: in.ConfirmName})
		return &env, err
	case "credential_update":
		env, err := a.credentialUpdate(ctx, CredentialUpdateIn{
			InstanceID: instanceID, GroupID: in.GroupID, CredentialID: in.CredentialID,
			Name: in.Name, Status: in.Status, WeightManual: in.WeightManual,
		})
		return &env, err
	case "credential_delete":
		env, err := a.credentialDelete(ctx, CredentialDeleteIn{
			InstanceID: instanceID, GroupID: in.GroupID, CredentialID: in.CredentialID, ConfirmMask: in.ConfirmMask,
		})
		return &env, err
	case "credentials_batch":
		env, err := a.credentialsBatch(ctx, CredentialsBatchIn{
			InstanceID: instanceID, GroupID: in.GroupID, Action: in.Action, CredentialIDs: in.IDs,
		})
		return &env, err
	case "access_key_update":
		env, err := a.accessKeyUpdate(ctx, AccessKeyUpdateIn{
			InstanceID: instanceID, ID: in.AccessKeyID, Name: in.Name, Status: in.Status,
		})
		return &env, err
	case "access_key_cost_limits_reset":
		env, err := a.accessKeyCostLimitsReset(ctx, AccessKeyCostLimitResetIn{InstanceID: instanceID, ID: in.AccessKeyID})
		return &env, err
	case "model_price_update":
		price := PricePatch{}
		if in.Price != nil {
			price = *in.Price
		}
		env, err := a.modelPriceUpdate(ctx, ModelPriceUpdateIn{InstanceID: instanceID, PriceID: in.PriceID, Price: price})
		return &env, err
	case "proxy_update":
		env, err := a.proxySave(ctx, ProxySaveIn{InstanceID: instanceID, ProxyID: in.ProxyID, Name: in.ConfirmName, URL: in.URL})
		return &env, err
	case "proxy_batch":
		env, err := a.proxyBatch(ctx, ProxyBatchIn{
			InstanceID: instanceID, Action: in.Action, IDs: in.IDs, ConfirmDelete: in.Action == "delete",
		})
		return &env, err
	case "settings_update":
		env, err := a.settingsUpdate(ctx, SettingsUpdateIn{InstanceID: instanceID, Settings: in.Settings})
		return &env, err
	}
	return nil, toolErr("UNKNOWN_STEP", "step op %q is not executable", step.Op)
}

type PlanStatusIn struct {
	PlanID string `json:"plan_id" jsonschema:"plan id"`
}

type PlanStatusOut struct {
	Plan     *ChangePlanOut     `json:"plan,omitempty"`
	Status   string             `json:"status"`
	Entries  []journalEntryView `json:"journal,omitempty"`
	Approval string             `json:"approval_state"`
}

func (a *API) changeStatus(ctx context.Context, in PlanStatusIn) (PlanStatusOut, error) {
	_ = ctx
	if a.Journal == nil {
		return PlanStatusOut{}, toolErr("JOURNAL_DISABLED", "no journal configured")
	}
	plan, err := a.Journal.LoadPlan(in.PlanID)
	if err != nil {
		return PlanStatusOut{}, planLoadError(err)
	}
	entries, err := a.Journal.Entries(plan.ID, 0)
	if err != nil {
		return PlanStatusOut{}, toolErr("JOURNAL_READ_FAILED", "%s", err.Error())
	}
	status := "planned"
	for _, e := range entries {
		switch e.Status {
		case journal.StatusIntent:
			if status == "planned" {
				status = "running"
			}
		case journal.StatusRunning:
			status = "running"
		case journal.StatusApplied:
			if status == "planned" || status == "running" {
				status = "applied"
			}
		case journal.StatusReconciled:
			// Reconciliation reads state; it is not an apply. A plan that was
			// only reconciled was never executed, so its state is unknown.
			if status == "planned" || status == "running" {
				status = "unknown"
			}
		case journal.StatusPartial:
			status = "partial"
		case journal.StatusFailed:
			if status != "partial" {
				status = "failed"
			}
		case journal.StatusUnknown:
			status = "unknown"
		case journal.StatusCancelled:
			status = "cancelled"
		}
	}
	approval := "pending"
	if plan.Approval != nil {
		approval = "approved:" + plan.Approval.Actor
	}
	out := PlanStatusOut{Status: status, Approval: approval}
	planOut := planToOut(plan)
	out.Plan = &planOut
	for _, e := range entries {
		out.Entries = append(out.Entries, journalEntryViewFrom(e))
	}
	return out, nil
}

// planLoadError maps a plan-store error to a stable tool code without echoing a
// stored payload.
func planLoadError(err error) error {
	switch {
	case errors.Is(err, journal.ErrPlanNotFound):
		return toolErr("PLAN_NOT_FOUND", "plan not found")
	case errors.Is(err, journal.ErrPlanInsecure):
		return toolErr("PLAN_INSECURE", "the stored plan carries a credential-bearing field and is refused; create a new preview (no stored payload is read out)")
	default:
		return toolErr("PLAN_CORRUPT", "%s", err.Error())
	}
}

func planToOut(plan journal.Plan) ChangePlanOut {
	out := ChangePlanOut{
		PlanID: plan.ID, InstanceID: plan.Instance, ExpiresAt: plan.ExpiresAt.Format(time.RFC3339),
		Reversible: plan.Reversible, Risk: plan.Risk,
	}
	for _, step := range plan.Steps {
		out.Steps = append(out.Steps, PlanStepView{
			Index: step.Index, Op: step.Op, Target: step.Target,
			Irreversible: step.Irreversible, Fingerprint: step.ExpectedBefore,
			Validation: "validated at preview",
		})
	}
	if plan.Approval != nil {
		out.Approval = "approved:" + plan.Approval.Actor
	} else {
		out.Approval = "pending-operator-approval"
	}
	return out
}

type ChangeCancelIn struct {
	PlanID string `json:"plan_id" jsonschema:"plan id to cancel"`
}

type ChangeCancelOut struct {
	PlanID string `json:"plan_id"`
	Status string `json:"status"`
}

func (a *API) changeCancel(ctx context.Context, in ChangeCancelIn) (ChangeCancelOut, error) {
	_ = ctx
	if a.Journal == nil {
		return ChangeCancelOut{}, toolErr("JOURNAL_DISABLED", "no journal configured")
	}
	plan, err := a.Journal.LoadPlan(in.PlanID)
	if err != nil {
		return ChangeCancelOut{}, planLoadError(err)
	}
	if err := a.Journal.ClaimCancel(plan.ID); err != nil {
		switch {
		case errors.Is(err, journal.ErrPlanAlreadyStarted):
			return ChangeCancelOut{}, toolErr("PLAN_ALREADY_STARTED", "plan has executed steps or is executing; cancellation cannot undo them")
		case errors.Is(err, journal.ErrJournalFull):
			return ChangeCancelOut{}, toolErr("JOURNAL_FULL", "%s", err.Error())
		case errors.Is(err, journal.ErrCorrupt):
			return ChangeCancelOut{}, toolErr("JOURNAL_READ_FAILED", "%s", err.Error())
		default:
			return ChangeCancelOut{}, toolErr("JOURNAL_WRITE_FAILED", "%s", err.Error())
		}
	}
	return ChangeCancelOut{PlanID: plan.ID, Status: "cancelled"}, nil
}

type OperationGetIn struct {
	PlanID     string `json:"plan_id,omitempty" jsonschema:"plan id; supply exactly one of plan_id or mutation_id"`
	MutationID string `json:"mutation_id,omitempty" jsonschema:"direct mutation id returned in meta.mutation_id or error details; supply exactly one"`
}

type OperationGetOut struct {
	PlanID     string             `json:"plan_id,omitempty"`
	MutationID string             `json:"mutation_id,omitempty"`
	Entries    []journalEntryView `json:"entries"`
}

func (a *API) operationGet(ctx context.Context, in OperationGetIn) (OperationGetOut, error) {
	_ = ctx
	if a.Journal == nil {
		return OperationGetOut{}, toolErr("JOURNAL_DISABLED", "no journal configured")
	}
	if (in.PlanID == "") == (in.MutationID == "") {
		return OperationGetOut{}, toolErr("INVALID_PARAMETER", "supply exactly one of plan_id or mutation_id")
	}
	var entries []journal.Entry
	var err error
	if in.PlanID != "" {
		entries, err = a.Journal.Entries(in.PlanID, 0)
	} else {
		entries, err = a.Journal.EntriesByMutation(in.MutationID, 0)
	}
	if err != nil {
		return OperationGetOut{}, toolErr("JOURNAL_READ_FAILED", "%s", err.Error())
	}
	out := OperationGetOut{PlanID: in.PlanID, MutationID: in.MutationID}
	for _, e := range entries {
		out.Entries = append(out.Entries, journalEntryViewFrom(e))
	}
	return out, nil
}

type ReconcileIn struct {
	PlanID     string `json:"plan_id,omitempty" jsonschema:"plan id to reconcile; supply exactly one of plan_id or mutation_id"`
	MutationID string `json:"mutation_id,omitempty" jsonschema:"direct mutation id to reconcile read-only; supply exactly one"`
}

type StepReconcile struct {
	Index         int    `json:"index"`
	Op            string `json:"op"`
	JournalStatus string `json:"journal_status"`
	Observed      string `json:"observed"`
	Verdict       string `json:"verdict"` // verified|not_verified|unknown
	Detail        string `json:"detail"`
}

type ReconcileOut struct {
	PlanID     string          `json:"plan_id,omitempty"`
	MutationID string          `json:"mutation_id,omitempty"`
	Steps      []StepReconcile `json:"steps"`
	Verdict    string          `json:"verdict"`
	Notes      []string        `json:"notes"`
}

func (a *API) operationReconcile(ctx context.Context, in ReconcileIn) (ReconcileOut, error) {
	if a.Journal == nil {
		return ReconcileOut{}, toolErr("JOURNAL_DISABLED", "no journal configured")
	}
	if (in.PlanID == "") == (in.MutationID == "") {
		return ReconcileOut{}, toolErr("INVALID_PARAMETER", "supply exactly one of plan_id or mutation_id")
	}
	if in.MutationID != "" {
		return a.reconcileMutation(ctx, in.MutationID)
	}
	plan, err := a.Journal.LoadPlan(in.PlanID)
	if err != nil {
		return ReconcileOut{}, planLoadError(err)
	}
	entries, err := a.Journal.Entries(plan.ID, 0)
	if err != nil {
		return ReconcileOut{}, toolErr("JOURNAL_READ_FAILED", "%s", err.Error())
	}
	lastStatus := map[int]journal.Entry{}
	for _, e := range entries {
		if e.StepIndex >= 0 && e.Status != journal.StatusRunning && e.Status != journal.StatusIntent {
			lastStatus[e.StepIndex] = e
		}
	}
	out := ReconcileOut{PlanID: plan.ID, Verdict: "verified"}
	for _, step := range plan.Steps {
		entry, seen := lastStatus[step.Index]
		journalStatus := "not_started"
		if seen {
			journalStatus = string(entry.Status)
		}
		rec := StepReconcile{Index: step.Index, Op: step.Op, JournalStatus: journalStatus}
		var in ChangeStep
		_ = json.Unmarshal(step.Body, &in)
		switch step.Op {
		case "group_delete":
			_, gerr := a.groupGet(ctx, GroupIn{InstanceID: plan.Instance, GroupID: in.GroupID})
			switch {
			case gerr == nil:
				rec.Observed = "group_present"
				rec.Verdict = "not_verified"
				rec.Detail = "the group still exists: the delete did not take effect"
			case isNotFound(gerr):
				rec.Observed = "group_absent"
				rec.Verdict = "verified"
				rec.Detail = "the group is not readable, consistent with a completed delete"
			default:
				rec.Observed = "unreadable"
				rec.Verdict = "unknown"
				rec.Detail = "the readback failed with " + AsToolError(gerr).Code + "; absence is not proven"
			}
		case "credential_delete":
			_, cerr := a.credentialGet(ctx, CredentialIn{InstanceID: plan.Instance, GroupID: in.GroupID, CredentialID: in.CredentialID})
			switch {
			case cerr == nil:
				rec.Observed = "credential_present"
				rec.Verdict = "not_verified"
				rec.Detail = "the credential still exists: the delete did not take effect"
			case isNotFound(cerr):
				rec.Observed = "credential_absent"
				rec.Verdict = "verified"
				rec.Detail = "the credential is not readable, consistent with a completed delete"
			default:
				rec.Observed = "unreadable"
				rec.Verdict = "unknown"
				rec.Detail = "the readback failed with " + AsToolError(cerr).Code + "; absence is not proven"
			}
		case "group_settings_update", "group_channel_update":
			env, gerr := a.groupSettingsGet(ctx, GroupIn{InstanceID: plan.Instance, GroupID: in.GroupID})
			if gerr != nil {
				rec.Observed = "unreadable"
				rec.Verdict = "unknown"
				rec.Detail = AsToolError(gerr).Code
			} else {
				current := env.Data
				rec.Observed = "settings_read"
				if lastStatus[step.Index].Status == journal.StatusApplied {
					rec.Verdict = "verified"
					rec.Detail = "the object is readable after a successful journal entry; field-level comparison is limited to the settings document hash"
				} else {
					rec.Verdict = "unknown"
					rec.Detail = "the step did not record success; current settings were read but cannot prove the intended write landed"
				}
				_ = current
			}
		case "group_models_update":
			// A settings read cannot observe the models document. Read the
			// carrier the step actually wrote; otherwise "verified" would
			// claim a readback that never happened.
			env, gerr := a.read(ctx, plan.Instance, "control.groups.models.get",
				map[string]string{"group_id": itoa64(int64(in.GroupID))}, nil)
			if gerr != nil {
				rec.Observed = "models_unreadable"
				rec.Verdict = "unknown"
				rec.Detail = "the models readback failed with " + AsToolError(gerr).Code + "; the write is not verified"
			} else {
				var doc struct {
					Items *[]json.RawMessage `json:"items"`
				}
				if json.Unmarshal(env.RawData(), &doc) != nil || doc.Items == nil {
					rec.Observed = "models_unreadable"
					rec.Verdict = "unknown"
					rec.Detail = "the models document has no items member; the write is not verified"
				} else if lastStatus[step.Index].Status == journal.StatusApplied {
					rec.Observed = "models_read"
					rec.Verdict = "verified"
					rec.Detail = "the models document is readable after a successful journal entry; this is not a field-level comparison"
				} else {
					rec.Observed = "models_read"
					rec.Verdict = "unknown"
					rec.Detail = "the step did not record success; the models document was read but cannot prove the intended write landed"
				}
			}
		case "access_key_update", "access_key_cost_limits_reset":
			found, lerr := a.accessKeyPresent(ctx, plan.Instance, in.AccessKeyID)
			if lerr != nil {
				rec.Observed = "unreadable"
				rec.Verdict = "unknown"
			} else if found {
				rec.Observed = "access_key_present"
				rec.Verdict = map[bool]string{true: "verified", false: "unknown"}[lastStatus[step.Index].Status == journal.StatusApplied]
			} else {
				rec.Observed = "access_key_not_on_first_page"
				rec.Verdict = "unknown"
			}
		default:
			rec.Observed = "not_reconcilable"
			rec.Verdict = "unknown"
			rec.Detail = "this step type has no independent readback in rc.67"
		}
		if rec.Verdict != "verified" && out.Verdict == "verified" {
			out.Verdict = "needs_review"
		}
		out.Steps = append(out.Steps, rec)
	}
	out.Notes = append(out.Notes,
		"reconciliation reads current state; it cannot prove that a specific write caused the observed state",
		"unknown steps must not be retried blindly: a retry can duplicate a mutation that already landed")
	_ = a.Journal.Append(journal.Entry{PlanID: plan.ID, Operation: "plan.reconcile", StepIndex: -1, Status: journal.StatusReconciled, Detail: out.Verdict})
	return out, nil
}

func (a *API) accessKeyPresent(ctx context.Context, instanceID string, id uint64) (bool, error) {
	env, err := a.read(ctx, instanceID, "control.access-keys.list", nil, toValues(map[string]string{"page_size": "100"}))
	if err != nil {
		return false, err
	}
	var coll struct {
		Items []struct {
			ID uint64 `json:"id"`
		} `json:"items"`
	}
	_ = json.Unmarshal(env.RawData(), &coll)
	for _, item := range coll.Items {
		if item.ID == id {
			return true, nil
		}
	}
	return false, nil
}

// reconcileMutation is the read-only direct-mutation path. It never writes
// upstream and never retries; it derives what it can from the sanitized target
// ids recorded at intent time. An operation without a recipe is reported as
// unknown, with the record left as evidence.
func (a *API) reconcileMutation(ctx context.Context, mutationID string) (ReconcileOut, error) {
	entries, err := a.Journal.EntriesByMutation(mutationID, 0)
	if err != nil {
		return ReconcileOut{}, toolErr("JOURNAL_READ_FAILED", "%s", err.Error())
	}
	if len(entries) == 0 {
		return ReconcileOut{}, toolErr("MUTATION_NOT_FOUND", "no journal records for mutation %s", mutationID)
	}
	base := entries[0]
	for _, e := range entries {
		if e.Operation != "mutation.reconcile" && e.Operation != "plan.apply" {
			base = e
		}
	}
	latest := entries[len(entries)-1]
	rec := StepReconcile{Index: 0, Op: base.Operation, JournalStatus: string(latest.Status), Verdict: "unknown"}
	switch latest.Status {
	case journal.StatusApplied:
		rec = a.reconcileDirect(ctx, base, rec)
	case journal.StatusFailed:
		rec.Verdict = "not_verified"
		rec.Observed = "journal_failed"
		rec.Detail = "the journal recorded a definite failure; no upstream write is expected, but this is not a readback"
	case journal.StatusReconciled:
		rec.Verdict = "unknown"
		rec.Observed = "already_reconciled"
		rec.Detail = "this mutation was already reconciled by an operator; read the earlier mutation.reconcile entry"
	default:
		rec.Observed = "unresolved"
		rec.Detail = "the journal has no terminal phase; the outcome is unresolved and must not be retried blindly"
	}
	out := ReconcileOut{MutationID: mutationID, Verdict: rec.Verdict, Steps: []StepReconcile{rec}}
	out.Notes = append(out.Notes,
		"reconciliation reads current state; it cannot prove that this mutation caused the observed state",
		"a mutation.reconcile entry records this operator review; it does not retry or repair anything")
	if err := a.Journal.Append(journal.Entry{
		MutationID: mutationID, Instance: base.Instance, Tool: base.Tool,
		Operation: "mutation.reconcile", Status: journal.StatusReconciled,
		Target: base.Target, Detail: rec.Verdict,
	}); err != nil {
		return out, toolErr("JOURNAL_WRITE_FAILED", "the reconcile evidence could not be recorded: %s", err.Error())
	}
	return out, nil
}

func (a *API) reconcileDirect(ctx context.Context, base journal.Entry, rec StepReconcile) StepReconcile {
	instanceID := base.Instance
	target := base.Target
	switch base.Operation {
	case "control.groups.settings.update", "control.groups.channel.update", "control.groups.models.update":
		groupID, ok := targetUint(target, "group_id")
		if !ok {
			rec.Observed, rec.Verdict, rec.Detail = "target_missing", "unknown", "the journal has no group id for this mutation"
			return rec
		}
		env, err := a.groupSettingsGet(ctx, GroupIn{InstanceID: instanceID, GroupID: groupID})
		if err != nil {
			rec.Observed, rec.Verdict, rec.Detail = "unreadable", "unknown", AsToolError(err).Code
			return rec
		}
		_ = env
		rec.Observed, rec.Verdict = "settings_read", "verified"
		rec.Detail = "the object is readable after an applied journal entry; field-level comparison is limited to the settings document hash"
		return rec
	case "control.groups.delete":
		groupID, ok := targetUint(target, "group_id")
		if !ok {
			rec.Observed, rec.Verdict, rec.Detail = "target_missing", "unknown", "the journal has no group id for this mutation"
			return rec
		}
		_, err := a.groupGet(ctx, GroupIn{InstanceID: instanceID, GroupID: groupID})
		switch {
		case err == nil:
			rec.Observed, rec.Verdict, rec.Detail = "group_present", "not_verified", "the group still exists: the delete did not take effect"
		case isNotFound(err):
			rec.Observed, rec.Verdict, rec.Detail = "group_absent", "verified", "the group is not readable, consistent with a completed delete"
		default:
			rec.Observed, rec.Verdict, rec.Detail = "unreadable", "unknown", "the readback failed with "+AsToolError(err).Code
		}
		return rec
	case "control.group-credentials.delete":
		groupID, gok := targetUint(target, "group_id")
		credentialID, cok := targetUint(target, "credential_id")
		if !gok || !cok {
			rec.Observed, rec.Verdict, rec.Detail = "target_missing", "unknown", "the journal has no group/credential id for this mutation"
			return rec
		}
		_, err := a.credentialGet(ctx, CredentialIn{InstanceID: instanceID, GroupID: groupID, CredentialID: credentialID})
		switch {
		case err == nil:
			rec.Observed, rec.Verdict, rec.Detail = "credential_present", "not_verified", "the credential still exists: the delete did not take effect"
		case isNotFound(err):
			rec.Observed, rec.Verdict, rec.Detail = "credential_absent", "verified", "the credential is not readable, consistent with a completed delete"
		default:
			rec.Observed, rec.Verdict, rec.Detail = "unreadable", "unknown", "the readback failed with "+AsToolError(err).Code
		}
		return rec
	case "control.group-credentials.update", "control.group-credentials.restore",
		"control.group-credentials.observation-refresh", "control.group-credentials.test-restore":
		groupID, gok := targetUint(target, "group_id")
		credentialID, cok := targetUint(target, "credential_id")
		if !gok || !cok {
			rec.Observed, rec.Verdict, rec.Detail = "target_missing", "unknown", "the journal has no group/credential id for this mutation"
			return rec
		}
		if _, err := a.credentialGet(ctx, CredentialIn{InstanceID: instanceID, GroupID: groupID, CredentialID: credentialID}); err != nil {
			rec.Observed, rec.Verdict, rec.Detail = "unreadable", "unknown", AsToolError(err).Code
			return rec
		}
		rec.Observed, rec.Verdict = "credential_read", "verified"
		rec.Detail = "the credential is readable after an applied journal entry; field-level comparison is not exposed by rc.67"
		return rec
	case "control.access-keys.update", "control.access-keys.cost-limits.reset":
		keyID, ok := targetUint(target, "access_key_id")
		if !ok {
			rec.Observed, rec.Verdict, rec.Detail = "target_missing", "unknown", "the journal has no access key id for this mutation"
			return rec
		}
		found, err := a.accessKeyPresent(ctx, instanceID, keyID)
		switch {
		case err != nil:
			rec.Observed, rec.Verdict, rec.Detail = "unreadable", "unknown", AsToolError(err).Code
		case found:
			rec.Observed, rec.Verdict = "access_key_present", "verified"
			rec.Detail = "the access key is present after an applied journal entry; limit values are not re-read"
		default:
			rec.Observed, rec.Verdict = "access_key_not_on_first_page", "unknown"
			rec.Detail = "the key was not on the first page; presence is not proven"
		}
		return rec
	case "control.settings.update":
		if _, err := a.settingsGet(ctx, InstanceIn{InstanceID: instanceID}); err != nil {
			rec.Observed, rec.Verdict, rec.Detail = "unreadable", "unknown", AsToolError(err).Code
			return rec
		}
		rec.Observed, rec.Verdict = "settings_read", "verified"
		rec.Detail = "the global settings are readable after an applied journal entry; field-level comparison is limited to the document hash"
		return rec
	case "control.proxies.update":
		proxyID, ok := targetUint(target, "proxy_id")
		if !ok {
			rec.Observed, rec.Verdict, rec.Detail = "target_missing", "unknown", "the journal has no proxy id for this mutation"
			return rec
		}
		env, err := a.proxiesList(ctx, ProxiesListIn{InstanceID: instanceID, PageSize: 100})
		if err != nil {
			rec.Observed, rec.Verdict, rec.Detail = "unreadable", "unknown", AsToolError(err).Code
			return rec
		}
		var coll struct {
			Items []struct {
				ID uint64 `json:"id"`
			} `json:"items"`
		}
		_ = json.Unmarshal(env.RawData(), &coll)
		for _, item := range coll.Items {
			if item.ID == proxyID {
				rec.Observed, rec.Verdict = "proxy_present", "verified"
				rec.Detail = "the proxy is present after an applied journal entry"
				return rec
			}
		}
		rec.Observed, rec.Verdict, rec.Detail = "proxy_not_on_first_page", "unknown", "presence is not proven"
		return rec
	default:
		rec.Observed, rec.Verdict = "not_reconcilable", "unknown"
		rec.Detail = "this operation type has no independent readback recipe"
		return rec
	}
}

func targetUint(target map[string]string, key string) (uint64, bool) {
	raw := target[key]
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || v == 0 {
		return 0, false
	}
	return v, true
}

func RegisterChanges(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_change_preview", Title: "Preview a change set",
		Description: "Validate typed steps, record expected-before fingerprints and store one bounded plan. Credential shapes in any step body are refused; the plan store is capped and expired plans are retired.",
		Annotations: mutating(false, false),
	}, a.changePreview)
	add(s, &mcp.Tool{
		Name: "gptload_change_apply", Title: "Apply an approved plan",
		Description: "Apply a stored plan step by step. Admission is atomic, so two concurrent applies of one plan run once. Requires a local operator approval unless policy delegates it. Never reports success for a partial result.",
		Annotations: mutating(true, false),
	}, a.changeApply)
	add(s, &mcp.Tool{
		Name: "gptload_change_status", Title: "Plan status",
		Description: "Derive the plan status from the local journal.",
		Annotations: readOnly(),
	}, a.changeStatus)
	add(s, &mcp.Tool{
		Name: "gptload_change_cancel", Title: "Cancel a plan",
		Description: "Cancel a plan that has not executed any step. Cancellation is terminal and cannot race an apply.",
		Annotations: mutating(false, true),
	}, a.changeCancel)
	add(s, &mcp.Tool{
		Name: "gptload_operation_get", Title: "Operation journal",
		Description: "Return the journal entries for exactly one plan_id or one mutation_id (supply exactly one). Use gptload_change_status for the derived plan status, or gptload_operation_reconcile to re-read affected resources and classify each step.",
		Annotations: readOnly(),
	}, a.operationGet)
	add(s, &mcp.Tool{
		Name: "gptload_operation_reconcile", Title: "Reconcile a plan",
		Description: "Re-read affected resources and classify each step as verified, not verified or unknown. No blind retry.",
		Annotations: readOnly(),
	}, a.operationReconcile)
	return []string{
		"gptload_change_preview", "gptload_change_apply", "gptload_change_status",
		"gptload_change_cancel", "gptload_operation_get", "gptload_operation_reconcile",
	}
}

var _ = sort.Strings
var _ = strings.TrimSpace

// RegisterArtifacts wires the artifact metadata tools. Payloads are never
// readable through MCP: only the local CLI can open them.
func RegisterArtifacts(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_artifacts_list", Title: "List artifacts",
		Description: "List artifact metadata (kind, bytes, sha256, expiry). Contents are not readable through MCP.",
		Annotations: readOnly(),
	}, a.artifactsList)
	add(s, &mcp.Tool{
		Name: "gptload_artifact_metadata", Title: "Artifact metadata",
		Description: "Return metadata for one artifact id.",
		Annotations: readOnly(),
	}, a.artifactMetadata)
	add(s, &mcp.Tool{
		Name: "gptload_artifact_delete", Title: "Delete an artifact",
		Description: "Delete one artifact by id. Idempotent; the id is not reused.",
		Annotations: mutating(true, true),
	}, a.artifactDelete)
	return []string{"gptload_artifacts_list", "gptload_artifact_metadata", "gptload_artifact_delete"}
}

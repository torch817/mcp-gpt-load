package tools

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ChannelsListIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Q          string `json:"q,omitempty" jsonschema:"search text, at most 200 runes"`
}

func (a *API) channelsList(ctx context.Context, in ChannelsListIn) (Envelope, error) {
	var q map[string]string
	if in.Q != "" {
		q = map[string]string{"q": in.Q}
	}
	env, err := a.read(ctx, in.InstanceID, "control.channels.list", nil, toValues(q))
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

type ModelsListIn struct {
	InstanceID    string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Q             string `json:"q,omitempty" jsonschema:"search text"`
	GroupStatus   string `json:"group_status,omitempty" jsonschema:"enabled|all"`
	PricingStatus string `json:"pricing_status,omitempty" jsonschema:"pending|configured|all"`
	PricingMethod string `json:"pricing_method,omitempty" jsonschema:"pricing method filter accepted by rc.67"`
	Page          int    `json:"page,omitempty"`
	PageSize      int    `json:"page_size,omitempty"`
}

func (a *API) modelsList(ctx context.Context, in ModelsListIn) (Envelope, error) {
	q := pageQuery(in.Page, in.PageSize, a.Config.Limits.MaxPageSize, map[string]string{
		"q": in.Q, "group_status": in.GroupStatus, "pricing_status": in.PricingStatus, "pricing_method": in.PricingMethod,
	})
	env, err := a.read(ctx, in.InstanceID, "control.models.list", nil, q)
	if err != nil {
		return Envelope{}, err
	}
	var doc struct {
		Items      []json.RawMessage `json:"items"`
		Pagination *Pagination       `json:"pagination"`
		Total      int64             `json:"total"`
		Page       int64             `json:"page"`
		PageSize   int64             `json:"page_size"`
	}
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		return Envelope{}, toolErr("RESPONSE_SHAPE", "model collection does not match rc.67: %s", err.Error())
	}
	page := Pagination{Page: doc.Page, PageSize: doc.PageSize, TotalItems: doc.Total}
	if doc.Pagination != nil {
		page = *doc.Pagination
	} else if page.PageSize > 0 && page.TotalItems > 0 {
		page.TotalPages = (page.TotalItems + page.PageSize - 1) / page.PageSize
	}
	env.Pagination = &page
	env.Completeness = collectionCompleteness("project_models", len(doc.Items), page, in.PageSize)
	if in.GroupStatus == "" {
		env.Completeness.DataQuality = append([]string{
			"group_status filter: enabled (upstream default; models that exist only in disabled groups are hidden); pass group_status=all to include them",
		}, env.Completeness.DataQuality...)
	} else {
		env.Completeness.DataQuality = append([]string{
			"group_status filter: group_status=" + in.GroupStatus + " (requested)",
		}, env.Completeness.DataQuality...)
	}
	return *env, nil
}

type ModelsDiscoverIn struct {
	InstanceID         string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ChannelID          string `json:"channel_id" jsonschema:"channel descriptor id"`
	ConnectionType     string `json:"connection_type" jsonschema:"channel connection type: api_key or subscription; it must match the channel"`
	Params             any    `json:"params,omitempty" jsonschema:"channel parameters object"`
	Credentials        string `json:"credentials,omitempty" jsonschema:"one credential used for discovery; never echoed"`
	StagedCredentialID string `json:"staged_credential_id,omitempty" jsonschema:"staged credential id instead of a raw credential"`
	Proxy              any    `json:"proxy,omitempty" jsonschema:"proxy config for the discovery request"`
}

func (a *API) modelsDiscover(ctx context.Context, in ModelsDiscoverIn) (Envelope, error) {
	if err := requireNonEmpty("channel_id", in.ChannelID); err != nil {
		return Envelope{}, err
	}
	body := map[string]any{"channel_id": in.ChannelID, "connection_type": in.ConnectionType}
	if in.Params != nil {
		body["params"] = in.Params
	}
	if in.Credentials != "" {
		body["credentials"] = in.Credentials
	}
	if in.StagedCredentialID != "" {
		body["staged_credential_id"] = in.StagedCredentialID
	}
	if in.Proxy != nil {
		if err := a.guardProbeTargetsRaw(mustJSON(in.Proxy)); err != nil {
			return Envelope{}, err
		}
		body["proxy"] = in.Proxy
	}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.models.discover", nil, body, "")
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "external probe: discovery contacts the provider using the supplied credential and may consume quota")
	return *env, nil
}

func (a *API) groupModelsDiscover(ctx context.Context, in GroupIn) (Envelope, error) {
	p, err := groupParams(in.GroupID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.group-models.discover", p, map[string]any{}, "")
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "external probe: discovery reads the live model list from the provider")
	return *env, nil
}

func (a *API) guardProbeTargetsRaw(raw json.RawMessage) error {
	var proxy struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(raw, &proxy); err != nil {
		return toolErr("INVALID_PARAMETER", "proxy must be an object with an optional url")
	}
	if proxy.URL != "" {
		return a.Policy.CheckTarget(proxy.URL)
	}
	return nil
}

func (a *API) clientCatalogGet(ctx context.Context, in InstanceIn) (Envelope, error) {
	env, err := a.read(ctx, in.InstanceID, "control.models.client-catalog.get", nil, nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

type ClientCatalogIn struct {
	InstanceID     string   `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	KnownModels    []string `json:"known_models,omitempty" jsonschema:"models the client already knows"`
	Models         []string `json:"models,omitempty" jsonschema:"selected client models"`
	ResetDirectory bool     `json:"reset_directory,omitempty" jsonschema:"replace the whole directory instead of merging"`
	Profiles       any      `json:"profiles,omitempty" jsonschema:"profile override documents, array"`
}

func (a *API) clientCatalogPreview(ctx context.Context, in ClientCatalogIn) (Envelope, error) {
	body := map[string]any{
		"known_models":    in.KnownModels,
		"models":          in.Models,
		"reset_directory": in.ResetDirectory,
	}
	if in.Profiles != nil {
		body["profiles"] = in.Profiles
	}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.models.client-catalog.preview", nil, body, "")
	if err != nil {
		return Envelope{}, err
	}
	env.Provenance = "native_api+preview"
	env.Warnings = append(env.Warnings, "preview only: no configuration was written")
	return *env, nil
}

func (a *API) clientCatalogUpdate(ctx context.Context, in ClientCatalogIn) (Envelope, error) {
	body := map[string]any{
		"known_models":    in.KnownModels,
		"models":          in.Models,
		"reset_directory": in.ResetDirectory,
	}
	if in.Profiles != nil {
		body["profiles"] = in.Profiles
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.models.client-catalog.update", nil, body, "", "control.models.client-catalog.get", nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

// ModelProfileGetIn mirrors rc.67/rc.68/rc.69 GET /models/profile, which requires
// exactly one model query parameter and answers with a single profile DTO.
type ModelProfileGetIn struct {
	InstanceID  string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ClientModel string `json:"client_model" jsonschema:"required; the model whose profile is read (rc.67/rc.68/rc.69 reject a request without exactly one model query)"`
}

func (a *API) modelProfileGet(ctx context.Context, in ModelProfileGetIn) (Envelope, error) {
	if err := requireNonEmpty("client_model", in.ClientModel); err != nil {
		return Envelope{}, err
	}
	q := map[string]string{"model": in.ClientModel}
	env, err := a.read(ctx, in.InstanceID, "control.models.profile.get", nil, toValues(q))
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

type ModelProfileUpdateIn struct {
	InstanceID  string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ClientModel string `json:"client_model" jsonschema:"client model name whose profile changes"`
	Overrides   any    `json:"overrides" jsonschema:"profile overrides object; null clears overrides"`
}

func (a *API) modelProfileUpdate(ctx context.Context, in ModelProfileUpdateIn) (Envelope, error) {
	if err := requireNonEmpty("client_model", in.ClientModel); err != nil {
		return Envelope{}, err
	}
	body := map[string]any{"client_model": in.ClientModel}
	if in.Overrides != nil {
		body["overrides"] = in.Overrides
	} else {
		body["overrides"] = nil
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.models.profile.update", nil, body, "",
		"control.models.profile.get", map[string]string{"model": in.ClientModel})
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func RegisterModels(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_channels_list", Title: "List channels",
		Description: "List channel descriptors. rc.67 exposes list only: channels cannot be created or deleted through the control API.",
		Annotations: readOnly(),
	}, a.channelsList)
	add(s, &mcp.Tool{
		Name: "gptload_models_list", Title: "List project models",
		Description: "List project models with the documented filters (group_status, pricing_status, pricing_method, q, page, page_size).",
		Annotations: readOnly(),
	}, a.modelsList)
	add(s, &mcp.Tool{
		Name: "gptload_models_discover", Title: "Discover models (external)",
		Description: "Ask a provider which models a channel+credential can use. External probe; may consume quota.",
		Annotations: probing(),
	}, a.modelsDiscover)
	add(s, &mcp.Tool{
		Name: "gptload_group_models_discover", Title: "Discover group models (external)",
		Description: "Ask the provider for the model list of an existing group. External probe.",
		Annotations: probing(),
	}, a.groupModelsDiscover)
	add(s, &mcp.Tool{
		Name: "gptload_client_catalog_get", Title: "Get client catalog",
		Description: "Return the external client-model catalog (separate from provider models).",
		Annotations: readOnly(),
	}, a.clientCatalogGet)
	add(s, &mcp.Tool{
		Name: "gptload_client_catalog_preview", Title: "Preview client catalog change",
		Description: "Preview the catalog result of a directory change without writing it.",
		Annotations: readOnly(),
	}, a.clientCatalogPreview)
	add(s, &mcp.Tool{
		Name: "gptload_client_catalog_update", Title: "Update client catalog",
		Description: "Write the client catalog directory. Readback is included; this is not an atomic verification.",
		Annotations: mutating(false, false),
	}, a.clientCatalogUpdate)
	add(s, &mcp.Tool{
		Name: "gptload_model_profile_get", Title: "Get a model profile",
		Description: "Return the automatic/effective profile and overrides for one client model. The model is required: rc.67/rc.68/rc.69 GET /models/profile rejects a request without exactly one model query.",
		Annotations: readOnly(),
	}, a.modelProfileGet)
	add(s, &mcp.Tool{
		Name: "gptload_model_profile_update", Title: "Update a model profile",
		Description: "Set or clear overrides for one client model.",
		Annotations: mutating(false, false),
	}, a.modelProfileUpdate)
	return []string{
		"gptload_channels_list", "gptload_models_list", "gptload_models_discover",
		"gptload_group_models_discover", "gptload_client_catalog_get", "gptload_client_catalog_preview",
		"gptload_client_catalog_update", "gptload_model_profile_get", "gptload_model_profile_update",
	}
}

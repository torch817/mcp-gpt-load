package tools

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var decimalPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)

func checkDecimal(name, v string) error {
	if !decimalPattern.MatchString(v) {
		return toolErr("INVALID_PARAMETER", "%s must be a plain decimal string such as \"0.000003\" (no exponent, no float)", name)
	}
	return nil
}

type ModelPricesListIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Usage      string `json:"usage,omitempty" jsonschema:"in_use|unreferenced|all"`
	Status     string `json:"status,omitempty" jsonschema:"pending|configured|all"`
	Search     string `json:"search,omitempty" jsonschema:"search text"`
	Page       int    `json:"page,omitempty"`
	PageSize   int    `json:"page_size,omitempty"`
}

func (a *API) modelPricesList(ctx context.Context, in ModelPricesListIn) (Envelope, error) {
	q := pageQuery(in.Page, in.PageSize, a.Config.Limits.MaxPageSize, map[string]string{
		"usage": in.Usage, "status": in.Status, "search": in.Search,
	})
	env, err := a.read(ctx, in.InstanceID, "control.model-prices.list", nil, q)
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
		return Envelope{}, toolErr("RESPONSE_SHAPE", "model price collection does not match rc.67: %s", err.Error())
	}
	page := Pagination{Page: doc.Page, PageSize: doc.PageSize, TotalItems: doc.Total}
	if doc.Pagination != nil {
		page = *doc.Pagination
	} else if page.PageSize > 0 && page.TotalItems > 0 {
		page.TotalPages = (page.TotalItems + page.PageSize - 1) / page.PageSize
	}
	env.Pagination = &page
	env.Completeness = collectionCompleteness("model_prices", len(doc.Items), page, in.PageSize)
	if in.Usage == "" {
		env.Completeness.DataQuality = append([]string{
			"usage filter: in_use (upstream default; only prices referenced by a group are returned); pass usage=all to include unreferenced prices",
		}, env.Completeness.DataQuality...)
	} else {
		env.Completeness.DataQuality = append([]string{
			"usage filter: usage=" + in.Usage + " (requested)",
		}, env.Completeness.DataQuality...)
	}
	return *env, nil
}

type PriceIDIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	PriceID    uint64 `json:"price_id" jsonschema:"model price id"`
}

func (a *API) modelPriceGet(ctx context.Context, in PriceIDIn) (Envelope, error) {
	p, err := priceParam(in.PriceID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.read(ctx, in.InstanceID, "control.model-prices.detail", p, nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Completeness = &Completeness{Scope: "model_price", Partial: false,
		DataQuality: []string{
			"prices.input/output/cache_read/cache_write are decimal USD per token strings (not per million tokens, not floats); context_tiers nest the same price slots",
			"reference_count/reference_group_count are current reference counts, not request volume",
		}}
	return *env, nil
}

func (a *API) modelPriceSources(ctx context.Context, in InstanceIn) (Envelope, error) {
	env, err := a.read(ctx, in.InstanceID, "control.model-prices.sources", nil, nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

// PricePatch is a partial price document. Only supplied fields are sent.
type PricePatch struct {
	Input         *string `json:"input,omitempty" jsonschema:"USD per input token, decimal string"`
	Output        *string `json:"output,omitempty" jsonschema:"USD per output token, decimal string"`
	CacheRead     *string `json:"cache_read,omitempty" jsonschema:"USD per cache-read token"`
	CacheWrite    *string `json:"cache_write,omitempty" jsonschema:"USD per cache-write token"`
	ContextTiers  any     `json:"context_tiers,omitempty" jsonschema:"tier list document"`
	ModeSchedules any     `json:"mode_schedules,omitempty" jsonschema:"mode schedule map document"`
}

func (p PricePatch) body(confirmUnpriced bool) (map[string]any, error) {
	body := map[string]any{}
	for name, v := range map[string]*string{"input": p.Input, "output": p.Output, "cache_read": p.CacheRead, "cache_write": p.CacheWrite} {
		if v != nil {
			if err := checkDecimal(name, *v); err != nil {
				return nil, err
			}
			body[name] = *v
		}
	}
	if p.ContextTiers != nil {
		body["context_tiers"] = p.ContextTiers
	}
	if p.ModeSchedules != nil {
		body["mode_schedules"] = p.ModeSchedules
	}
	if confirmUnpriced {
		body["confirm_unpriced"] = true
	}
	if len(body) == 0 {
		return nil, toolErr("INVALID_PARAMETER", "no price field supplied")
	}
	return body, nil
}

type ModelPriceUpdateIn struct {
	InstanceID      string     `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	PriceID         uint64     `json:"price_id" jsonschema:"model price id"`
	Price           PricePatch `json:"price" jsonschema:"fields to write"`
	ConfirmUnpriced bool       `json:"confirm_unpriced,omitempty" jsonschema:"required when intentionally clearing every price to unpriced"`
}

func (a *API) modelPriceUpdate(ctx context.Context, in ModelPriceUpdateIn) (Envelope, error) {
	p, err := priceParam(in.PriceID)
	if err != nil {
		return Envelope{}, err
	}
	body, err := in.Price.body(in.ConfirmUnpriced)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.model-prices.update", p, body, "", "control.model-prices.detail", p)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings,
		"changing a price affects future estimates only; historical usage and provider invoices are not recalculated")
	return *env, nil
}

type ModelPriceBatchIn struct {
	InstanceID string      `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Mode       string      `json:"mode" jsonschema:"copy (write the same price to all ids) or link (link ids to a reference price)"`
	IDs        []uint64    `json:"ids" jsonschema:"target price ids"`
	Price      *PricePatch `json:"price,omitempty" jsonschema:"required for mode=copy"`
	Reference  *uint64     `json:"reference_price_id,omitempty" jsonschema:"required for mode=link"`
}

func (a *API) modelPriceBatch(ctx context.Context, in ModelPriceBatchIn) (Envelope, error) {
	if len(in.IDs) == 0 {
		return Envelope{}, toolErr("INVALID_PARAMETER", "ids is required")
	}
	if len(in.IDs) > a.Config.Limits.MaxBatch {
		return Envelope{}, toolErr("LIMIT_EXCEEDED", "at most %d ids per batch", a.Config.Limits.MaxBatch)
	}
	body := map[string]any{"mode": in.Mode, "ids": in.IDs}
	switch in.Mode {
	case "copy":
		if in.Price == nil {
			return Envelope{}, toolErr("INVALID_PARAMETER", "price is required for mode=copy")
		}
		priceBody, err := in.Price.body(false)
		if err != nil {
			return Envelope{}, err
		}
		body["price"] = priceBody
	case "link":
		if in.Reference == nil || *in.Reference == 0 {
			return Envelope{}, toolErr("INVALID_PARAMETER", "reference_price_id is required for mode=link")
		}
		body["reference"] = map[string]any{"price_id": *in.Reference}
	default:
		return Envelope{}, toolErr("INVALID_PARAMETER", "mode must be copy or link")
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.model-prices.batch", nil, body, "", "", nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func (a *API) modelPriceReset(ctx context.Context, in PriceIDIn) (Envelope, error) {
	p, err := priceParam(in.PriceID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.model-prices.reset", p, map[string]any{}, "", "control.model-prices.detail", p)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func (a *API) modelPriceDelete(ctx context.Context, in PriceIDIn) (Envelope, error) {
	p, err := priceParam(in.PriceID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.model-prices.delete", p, nil, "", "", nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "deleting a price override is destructive; the model becomes unpriced until a new price exists")
	return *env, nil
}

func (a *API) modelPriceSync(ctx context.Context, in InstanceIn) (Envelope, error) {
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.model-prices.sync", nil, nil, "")
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "external sync: prices are refreshed from the configured upstream sources and manual overrides may lose their source link")
	return *env, nil
}

func priceParam(id uint64) (map[string]string, error) {
	v, err := uintParam("price_id", id)
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": v}, nil
}

func RegisterPrices(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_model_prices_list", Title: "List model prices",
		Description: "List model prices with usage/status/search filters and pagination.",
		Annotations: readOnly(),
	}, a.modelPricesList)
	add(s, &mcp.Tool{
		Name: "gptload_model_price_get", Title: "Get a model price",
		Description: "Return one price record with source/manual markers and schedules.",
		Annotations: readOnly(),
	}, a.modelPriceGet)
	add(s, &mcp.Tool{
		Name: "gptload_model_price_sources", Title: "List price sources",
		Description: "Return the price sources known by this release.",
		Annotations: readOnly(),
	}, a.modelPriceSources)
	add(s, &mcp.Tool{
		Name: "gptload_model_price_update", Title: "Update a model price",
		Description: "Write decimal-string prices. Money never passes through a float; historical usage is not recalculated.",
		Annotations: mutating(false, false),
	}, a.modelPriceUpdate)
	add(s, &mcp.Tool{
		Name: "gptload_model_price_batch", Title: "Batch update model prices",
		Description: "Copy one price document to many ids, or link ids to a reference price (mode=copy|link).",
		Annotations: mutating(false, false),
	}, a.modelPriceBatch)
	add(s, &mcp.Tool{
		Name: "gptload_model_price_reset", Title: "Reset a model price",
		Description: "Reset a manual price override to the source-derived value.",
		Annotations: mutating(false, false),
	}, a.modelPriceReset)
	add(s, &mcp.Tool{
		Name: "gptload_model_price_delete", Title: "Delete a model price",
		Description: "Delete a price record. Destructive: the model becomes unpriced until a new price exists.",
		Annotations: mutating(true, false),
	}, a.modelPriceDelete)
	add(s, &mcp.Tool{
		Name: "gptload_model_price_sync", Title: "Sync model prices (external)",
		Description: "Refresh prices from external sources. External probe; manual overrides may lose their source link.",
		Annotations: probing(),
	}, a.modelPriceSync)
	return []string{
		"gptload_model_prices_list", "gptload_model_price_get", "gptload_model_price_sources",
		"gptload_model_price_update", "gptload_model_price_batch", "gptload_model_price_reset",
		"gptload_model_price_delete", "gptload_model_price_sync",
	}
}

var _ = strings.TrimSpace

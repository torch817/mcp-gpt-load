package tools

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/artifacts"
)

type ProxiesListIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Q          string `json:"q,omitempty" jsonschema:"search text"`
	State      string `json:"state,omitempty" jsonschema:"enabled|disabled (value accepted by rc.67)"`
	Scheme     string `json:"scheme,omitempty" jsonschema:"http|https|socks5"`
	Used       string `json:"used,omitempty" jsonschema:"used|unused"`
	Test       string `json:"test,omitempty" jsonschema:"test state filter accepted by rc.67"`
	Sort       string `json:"sort,omitempty" jsonschema:"sort key accepted by rc.67"`
	Page       int    `json:"page,omitempty"`
	PageSize   int    `json:"page_size,omitempty"`
}

func (a *API) proxiesList(ctx context.Context, in ProxiesListIn) (Envelope, error) {
	q := pageQuery(in.Page, in.PageSize, a.Config.Limits.MaxPageSize, map[string]string{
		"q": in.Q, "state": in.State, "scheme": in.Scheme, "used": in.Used, "test": in.Test, "sort": in.Sort,
	})
	env, err := a.read(ctx, in.InstanceID, "control.proxies.list", nil, q)
	if err != nil {
		return Envelope{}, err
	}
	var list struct {
		Items    []json.RawMessage `json:"items"`
		Total    int64             `json:"total"`
		Page     int64             `json:"page"`
		PageSize int64             `json:"page_size"`
	}
	if err := json.Unmarshal(env.RawData(), &list); err != nil {
		return Envelope{}, toolErr("RESPONSE_SHAPE", "proxy list does not match rc.67: %s", err.Error())
	}
	pageSize := list.PageSize
	if pageSize == 0 {
		pageSize = int64(in.PageSize)
	}
	totalPages := int64(0)
	if pageSize > 0 && list.Total > 0 {
		totalPages = (list.Total + pageSize - 1) / pageSize
	}
	page := Pagination{Page: list.Page, PageSize: pageSize, TotalItems: list.Total, TotalPages: totalPages}
	env.Pagination = &page
	env.Completeness = collectionCompleteness("proxies", len(list.Items), page, in.PageSize)
	return *env, nil
}

type ProxySaveIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ProxyID    uint64 `json:"proxy_id,omitempty" jsonschema:"0 or omitted creates a new proxy; otherwise updates this id"`
	Name       string `json:"name" jsonschema:"proxy display name"`
	URL        string `json:"url" jsonschema:"proxy URL including scheme and optional userinfo; http|https|socks5, where https needs upstream rc.69+ (rc.67/rc.68 answer 400 VALIDATION_FAILED); the URL is a credential"`
}

func (a *API) proxySave(ctx context.Context, in ProxySaveIn) (Envelope, error) {
	if err := requireNonEmpty("name", in.Name); err != nil {
		return Envelope{}, err
	}
	if err := requireNonEmpty("url", in.URL); err != nil {
		return Envelope{}, err
	}
	if err := a.Policy.CheckTarget(in.URL); err != nil {
		return Envelope{}, err
	}
	body := map[string]any{"name": in.Name, "url": in.URL}
	if in.ProxyID == 0 {
		env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.proxies.create", nil, body, "")
		if err != nil {
			return Envelope{}, err
		}
		env.Warnings = append(env.Warnings, "the proxy URL is stored by GPT Load, not by this server; responses are masked")
		return *env, nil
	}
	p, err := proxyParam(in.ProxyID)
	if err != nil {
		return Envelope{}, err
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.proxies.update", p, body, "", "", nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "changing a proxy URL can redirect provider traffic; credentials and groups referencing it are not revalidated")
	return *env, nil
}

type ProxyIDIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ProxyID    uint64 `json:"proxy_id" jsonschema:"proxy id"`
}

func (a *API) proxyReveal(ctx context.Context, in ProxyIDIn) (Envelope, error) {
	p, err := proxyParam(in.ProxyID)
	if err != nil {
		return Envelope{}, err
	}
	if a.Artifacts == nil {
		return Envelope{}, toolErr("ARTIFACTS_DISABLED", "proxy reveal needs an artifact root")
	}
	_, env, err := a.invokeWithPost(ctx, in.InstanceID, "control.proxies.reveal", p, nil, nil, "", func(env *Envelope) (string, string, error) {
		meta, perr := a.Artifacts.Put(artifacts.KindSecret, env.RawData(), artifacts.Meta{
			Operation: "control.proxies.reveal", Instance: env.InstanceID, Source: "proxy reveal",
			ContentType: "application/json", Note: "proxy URL with credentials",
		})
		if perr != nil {
			return "", "", toolErr("ARTIFACT_WRITE_FAILED", "%s", perr.Error())
		}
		env.Artifact = &meta
		env.SetData(mustJSON(map[string]any{"proxy_id": in.ProxyID, "redacted": true}))
		env.Warnings = append(env.Warnings, "proxy credentials are stored in an operator-only artifact")
		return meta.SHA256, meta.ID, nil
	})
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

type ProxyImpactIn struct {
	InstanceID string   `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	IDs        []uint64 `json:"ids" jsonschema:"proxy ids to analyse"`
}

func (a *API) proxyImpact(ctx context.Context, in ProxyImpactIn) (Envelope, error) {
	if len(in.IDs) == 0 {
		return Envelope{}, toolErr("INVALID_PARAMETER", "ids is required")
	}
	if len(in.IDs) > a.Config.Limits.MaxBatch {
		return Envelope{}, toolErr("LIMIT_EXCEEDED", "at most %d ids", a.Config.Limits.MaxBatch)
	}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.proxies.impact", nil, map[string]any{"ids": in.IDs}, "")
	if err != nil {
		return Envelope{}, err
	}
	env.Provenance = "native_api+static_analysis"
	env.Warnings = append(env.Warnings,
		"impact is a static reference scan; it is not a guarantee about future routing",
		"the upstream impact response has no per-id status: an id with no references is indistinguishable from an id that does not exist, so verify ids with gptload_proxies_list before deleting")
	return *env, nil
}

type ProxyBatchIn struct {
	InstanceID    string   `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Action        string   `json:"action" jsonschema:"enable|disable|delete"`
	IDs           []uint64 `json:"ids" jsonschema:"proxy ids"`
	ConfirmDelete bool     `json:"confirm_delete,omitempty" jsonschema:"required when action=delete; deletion goes through the batch action because no DELETE route exists"`
}

func (a *API) proxyBatch(ctx context.Context, in ProxyBatchIn) (Envelope, error) {
	switch in.Action {
	case "enable", "disable":
	case "delete":
		if !in.ConfirmDelete {
			return Envelope{}, toolErr("CONFIRMATION_REQUIRED", "action=delete requires confirm_delete=true")
		}
	default:
		return Envelope{}, toolErr("INVALID_PARAMETER", "action must be enable, disable or delete")
	}
	if len(in.IDs) == 0 {
		return Envelope{}, toolErr("INVALID_PARAMETER", "ids is required")
	}
	if len(in.IDs) > a.Config.Limits.MaxBatch {
		return Envelope{}, toolErr("LIMIT_EXCEEDED", "at most %d ids per batch", a.Config.Limits.MaxBatch)
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.proxies.batch", nil, map[string]any{"ids": in.IDs, "action": in.Action}, "", "", nil)
	if err != nil {
		return Envelope{}, err
	}
	if in.Action == "delete" {
		env.Warnings = append(env.Warnings, "proxy deletion is irreversible here; groups/credentials that referenced it fall back to their configured mode")
	}
	return *env, nil
}

type ProxyImportIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Entries    string `json:"entries" jsonschema:"newline-separated proxy URLs (http|https|socks5; https needs upstream rc.69+), at most 1000 lines"`
}

func (a *API) proxyImport(ctx context.Context, in ProxyImportIn) (Envelope, error) {
	if err := requireNonEmpty("entries", in.Entries); err != nil {
		return Envelope{}, err
	}
	for _, line := range splitLines(in.Entries) {
		if line == "" {
			continue
		}
		if err := a.Policy.CheckTarget(line); err != nil {
			return Envelope{}, &ToolError{Code: AsToolError(err).Code, Message: "proxy import refused: " + AsToolError(err).Message}
		}
	}
	env, err := a.mutate(ctx, in.InstanceID, "control.proxies.import", nil, map[string]any{"entries": in.Entries}, "", "", nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "invalid lines are reported by number; the text itself is not echoed")
	return *env, nil
}

type ProxyTestIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	ProxyID    uint64 `json:"proxy_id" jsonschema:"proxy id"`
	URL        string `json:"url" jsonschema:"destination URL to test through the proxy"`
}

func (a *API) proxyTest(ctx context.Context, in ProxyTestIn) (Envelope, error) {
	p, err := proxyParam(in.ProxyID)
	if err != nil {
		return Envelope{}, err
	}
	if err := requireNonEmpty("url", in.URL); err != nil {
		return Envelope{}, err
	}
	if err := a.Policy.CheckTarget(in.URL); err != nil {
		return Envelope{}, err
	}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.proxies.test", p, map[string]any{"url": in.URL}, "")
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "external probe: GPT Load dials the destination through the proxy; this is the documented SSRF surface")
	return *env, nil
}

type ProxyTestURLIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	URL        string `json:"url" jsonschema:"global proxy test URL"`
}

func (a *API) proxyTestURLUpdate(ctx context.Context, in ProxyTestURLIn) (Envelope, error) {
	if err := requireNonEmpty("url", in.URL); err != nil {
		return Envelope{}, err
	}
	if err := a.Policy.CheckTarget(in.URL); err != nil {
		return Envelope{}, err
	}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.proxies.test-url", nil, map[string]any{"url": in.URL}, "")
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "the global test URL is used by every proxy test; a hostile value turns GPT Load into a request relay")
	return *env, nil
}

func proxyParam(id uint64) (map[string]string, error) {
	v, err := uintParam("proxy_id", id)
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": v}, nil
}

func splitLines(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == '\n' {
			out = append(out, trimSpace(cur))
			cur = ""
			continue
		}
		if r == '\r' {
			continue
		}
		cur += string(r)
	}
	out = append(out, trimSpace(cur))
	return out
}

func trimSpace(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\t') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	return s[start:end]
}

func RegisterProxies(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_proxies_list", Title: "List proxies",
		Description: "List outbound proxies. URLs are masked by upstream; use reveal (secret role) for the full value.",
		Annotations: readOnly(),
	}, a.proxiesList)
	add(s, &mcp.Tool{
		Name: "gptload_proxy_create", Title: "Create a proxy",
		Description: "Create a proxy. The URL is validated against the destination policy and stored by GPT Load, not here.",
		Annotations: mutating(false, false),
	}, a.proxySave)
	add(s, &mcp.Tool{
		Name: "gptload_proxy_update", Title: "Update a proxy",
		Description: "Update an existing proxy by id (name/url). Destination policy applies.",
		Annotations: mutating(false, false),
	}, a.proxySave)
	add(s, &mcp.Tool{
		Name: "gptload_proxy_reveal", Title: "Reveal a proxy (secret)",
		Description: "Reveal the proxy URL including credentials into an operator-only artifact.",
		Annotations: mutating(false, false),
	}, a.proxyReveal)
	add(s, &mcp.Tool{
		Name: "gptload_proxy_impact", Title: "Preview proxy deletion impact",
		Description: "Static scan of groups/credentials that reference the given proxies. Not a routing simulation.",
		Annotations: readOnly(),
	}, a.proxyImpact)
	add(s, &mcp.Tool{
		Name: "gptload_proxy_batch", Title: "Batch proxy action",
		Description: "enable/disable/delete proxies. Deleting uses this batch route because rc.67 has no DELETE /proxies/:id.",
		Annotations: mutating(true, false),
	}, a.proxyBatch)
	add(s, &mcp.Tool{
		Name: "gptload_proxy_import", Title: "Import proxies",
		Description: "Import newline-separated proxy URLs (max 1000). Every line is checked against the destination policy before the call.",
		Annotations: mutating(false, false),
	}, a.proxyImport)
	add(s, &mcp.Tool{
		Name: "gptload_proxy_test", Title: "Test a proxy (external)",
		Description: "Ask GPT Load to fetch a URL through the proxy. External probe and the documented SSRF surface.",
		Annotations: probing(),
	}, a.proxyTest)
	add(s, &mcp.Tool{
		Name: "gptload_proxy_test_url_update", Title: "Update proxy test URL",
		Description: "Change the global proxy test URL. Privileged: every proxy test will dial it.",
		Annotations: mutating(false, false),
	}, a.proxyTestURLUpdate)
	return []string{
		"gptload_proxies_list", "gptload_proxy_create", "gptload_proxy_update",
		"gptload_proxy_reveal", "gptload_proxy_impact", "gptload_proxy_batch",
		"gptload_proxy_import", "gptload_proxy_test", "gptload_proxy_test_url_update",
	}
}

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/torch817/mcp-gpt-load/internal/client"
)

// This file is the one destination guard for every request body this server
// can send. rc.67 decodes both the group `proxy` object and the global
// settings `proxy_config` as outboundproxy.Config through encoding/json, which
// matches struct field names case-insensitively. A guard that looked up only
// the exact key "url" therefore let `URL`/`uRl` reach the upstream decoder
// unchecked. The decode here mirrors the upstream decoder, and refuses a body
// whose effective destination depends on member order (two spellings of the
// same field).
//
// `proxy_config.proxy_id` is a reference to a managed proxy entity. rc.67
// stores only the id and resolves the URL from the proxy catalog at load time,
// so the guard resolves the reference through the read-only proxy list
// (`display_url` keeps scheme/host/port and masks the password) and applies the
// same destination policy. This is a read-before-write check, not a pin: an
// administrator can change the managed proxy URL between this check and the
// moment GPT Load dials it. Out-of-band changes to the proxy catalog remain a
// documented residual (docs/security.md).

// destinationProxy is the destination-bearing subset of outboundproxy.Config.
type destinationProxy struct {
	Mode       string
	URL        string
	HasURL     bool
	ProxyID    uint64
	HasProxyID bool
}

const (
	proxyCatalogPageSize = 100
	proxyCatalogMaxPages = 20 // 2000 proxies; beyond this the reference fails closed
)

// guardBodyTargets validates every outbound destination carried in a request
// body: proxy objects, a top-level url, group params carrying a base URL, and
// the rc.67 global settings proxy_config. It runs for every operation, not only
// probes, because ordinary mutations can also make GPT Load dial an address.
func (a *API) guardBodyTargets(ctx context.Context, instanceID string, body any) error {
	if body == nil {
		return nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		// The client refuses an unencodable body before sending anything.
		return nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return nil
	}
	if value, ok, err := foldField(top, "url"); err != nil {
		return err
	} else if ok {
		target, err := destinationString(value, "url")
		if err != nil {
			return err
		}
		if target != "" {
			if err := a.Policy.CheckTarget(target); err != nil {
				return err
			}
		}
	}
	if value, ok, err := foldField(top, "proxy"); err != nil {
		return err
	} else if ok {
		if err := a.guardProxyConfig(ctx, instanceID, value, "proxy"); err != nil {
			return err
		}
	}
	// rc.67 validates channel params with exact keys (objectSchema.validate), so
	// only the declared destination members are checked here. `base_url` is the
	// fixed/overridable preset target; `endpoint` is the azure_openai target,
	// which the executor copies into schemas.AzureKeyConfig.Endpoint and dials.
	// Only azure_openai declares `endpoint`, and the upstream validator rejects
	// an unknown param key, so checking it unconditionally cannot hide a
	// request that would otherwise work: every other channel refuses the body
	// before any destination is used. Checking it unconditionally matters
	// because a group settings step may replace params without naming its
	// channel. Other params are channel-specific and are not scanned for
	// arbitrary URL text.
	if value, ok := top["params"]; ok {
		var params map[string]json.RawMessage
		if err := json.Unmarshal(value, &params); err == nil && params != nil {
			for _, key := range []string{"base_url", "endpoint"} {
				raw, ok := params[key]
				if !ok {
					continue
				}
				target, err := destinationString(raw, "params."+key)
				if err != nil {
					return err
				}
				if target != "" {
					if err := a.Policy.CheckTarget(target); err != nil {
						return err
					}
				}
			}
		}
	}
	if value, ok := top["settings"]; ok {
		if err := a.guardSettingsDocument(ctx, instanceID, value); err != nil {
			return err
		}
	}
	return nil
}

// guardSettingsDocument validates the global settings document. rc.67 matches
// setting keys exactly (normalizeSettingUpdates), so only the exact
// `proxy_config` key is a destination; its inner fields decode through
// encoding/json and are matched case-insensitively.
func (a *API) guardSettingsDocument(ctx context.Context, instanceID string, raw json.RawMessage) error {
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(raw, &settings); err != nil || settings == nil {
		return toolErr("INVALID_PARAMETER", "settings must be a non-null JSON object")
	}
	if value, ok := settings["proxy_config"]; ok {
		return a.guardProxyConfig(ctx, instanceID, value, "settings.proxy_config")
	}
	return nil
}

// guardMultipartTargets applies the destination policy to a multipart proxy
// field, which reaches GPT Load as a JSON string rather than a request body.
func (a *API) guardMultipartTargets(ctx context.Context, instanceID string, mp *client.Multipart) error {
	if mp == nil {
		return nil
	}
	raw := mp.Fields["proxy"]
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return a.guardProxyConfig(ctx, instanceID, json.RawMessage(raw), "proxy")
}

// guardProxyConfig decodes one outboundproxy.Config-shaped destination and
// enforces the policy, resolving a managed proxy reference when present.
func (a *API) guardProxyConfig(ctx context.Context, instanceID string, raw json.RawMessage, field string) error {
	if isJSONNull(raw) {
		// rc.67 treats null as "clear this override"; there is no destination.
		return nil
	}
	cfg, err := decodeDestinationProxy(raw)
	if err != nil {
		return err
	}
	if cfg.HasURL && strings.TrimSpace(cfg.URL) != "" {
		if err := a.Policy.CheckTarget(cfg.URL); err != nil {
			return err
		}
	}
	if cfg.ProxyID != 0 {
		if cfg.HasURL && strings.TrimSpace(cfg.URL) != "" {
			return toolErr("INVALID_PARAMETER", "%s sets both url and proxy_id; rc.67 refuses that combination", field)
		}
		return a.guardManagedProxy(ctx, instanceID, cfg.ProxyID, field)
	}
	return nil
}

// guardManagedProxy resolves a managed proxy reference through the read-only
// catalog and applies the destination policy to its stored URL. It fails
// closed when the entity cannot be resolved.
func (a *API) guardManagedProxy(ctx context.Context, instanceID string, proxyID uint64, field string) error {
	display, enabled, err := a.managedProxyDisplay(ctx, instanceID, proxyID)
	if err != nil {
		return err
	}
	if !enabled {
		return &ToolError{Code: "PROXY_REFERENCE_DISABLED",
			Message: fmt.Sprintf("%s references managed proxy %d, which is disabled; rc.67 refuses that selection", field, proxyID)}
	}
	if strings.TrimSpace(display) == "" {
		return &ToolError{Code: "PROXY_REFERENCE_UNRESOLVED",
			Message: fmt.Sprintf("%s references managed proxy %d, whose effective destination is not readable; refusing a reference this server cannot verify", field, proxyID)}
	}
	if err := a.Policy.CheckTarget(display); err != nil {
		denial := AsToolError(err)
		return &ToolError{Code: denial.Code,
			Message: fmt.Sprintf("%s references managed proxy %d whose stored destination is refused by destination policy; inspect the proxy catalog entry", field, proxyID)}
	}
	return nil
}

// managedProxyDisplay pages through the proxy catalog until the id is found.
// rc.67 has no GET /proxies/:id, so the list is the only read route; the page
// bound keeps the lookup bounded and fails closed beyond it.
func (a *API) managedProxyDisplay(ctx context.Context, instanceID string, proxyID uint64) (string, bool, error) {
	for page := 1; page <= proxyCatalogMaxPages; page++ {
		query := url.Values{
			"page":      {strconv.Itoa(page)},
			"page_size": {strconv.Itoa(proxyCatalogPageSize)},
		}
		env, err := a.read(ctx, instanceID, "control.proxies.list", nil, query)
		if err != nil {
			return "", false, &ToolError{Code: "PROXY_REFERENCE_UNRESOLVED",
				Message: fmt.Sprintf("could not read the proxy catalog to resolve managed proxy %d; refusing a reference this server cannot verify", proxyID),
				Details: mustJSON(map[string]string{"read_error": AsToolError(err).Code})}
		}
		var list struct {
			Items []struct {
				ID         uint64 `json:"id"`
				DisplayURL string `json:"display_url"`
				Enabled    bool   `json:"enabled"`
			} `json:"items"`
			Total    int64 `json:"total"`
			PageSize int64 `json:"page_size"`
		}
		if err := json.Unmarshal(env.RawData(), &list); err != nil {
			return "", false, &ToolError{Code: "PROXY_REFERENCE_UNRESOLVED",
				Message: fmt.Sprintf("the proxy catalog response could not be decoded; refusing managed proxy %d", proxyID)}
		}
		for _, item := range list.Items {
			if item.ID == proxyID {
				return item.DisplayURL, item.Enabled, nil
			}
		}
		size := list.PageSize
		if size <= 0 {
			size = proxyCatalogPageSize
		}
		if int64(page)*size >= list.Total || int64(len(list.Items)) < size {
			break
		}
	}
	return "", false, &ToolError{Code: "PROXY_REFERENCE_UNRESOLVED",
		Message: fmt.Sprintf("managed proxy %d is not present in the readable proxy catalog; refusing a reference this server cannot verify", proxyID)}
}

// foldField returns the value of the single member of obj whose name matches
// name case-insensitively, the way encoding/json matches struct field names.
// Two different spellings make the effective value depend on member order in
// the upstream decoder, so they are refused rather than guessed.
func foldField(obj map[string]json.RawMessage, name string) (json.RawMessage, bool, error) {
	var (
		found  json.RawMessage
		spell  string
		exists bool
	)
	for key, value := range obj {
		if !strings.EqualFold(key, name) {
			continue
		}
		if exists {
			return nil, false, toolErr("INVALID_PARAMETER",
				"object has more than one key that decodes to %q (%q and %q); the effective value would depend on member order", name, spell, key)
		}
		found, spell, exists = value, key, true
	}
	return found, exists, nil
}

// decodeDestinationProxy decodes the destination members of
// outboundproxy.Config exactly as encoding/json would: member names match
// case-insensitively, null resets a member, and a member of the wrong type is
// refused rather than silently ignored.
func decodeDestinationProxy(raw json.RawMessage) (destinationProxy, error) {
	var out destinationProxy
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return out, toolErr("INVALID_PARAMETER", "proxy config must be a JSON object")
	}
	if value, ok, err := foldField(obj, "mode"); err != nil {
		return out, err
	} else if ok && !isJSONNull(value) {
		if err := json.Unmarshal(value, &out.Mode); err != nil {
			return out, toolErr("INVALID_PARAMETER", "proxy config mode must be a string")
		}
	}
	if value, ok, err := foldField(obj, "url"); err != nil {
		return out, err
	} else if ok && !isJSONNull(value) {
		if err := json.Unmarshal(value, &out.URL); err != nil {
			return out, toolErr("INVALID_PARAMETER", "proxy config url must be a string")
		}
		out.HasURL = true
	}
	if value, ok, err := foldField(obj, "proxy_id"); err != nil {
		return out, err
	} else if ok && !isJSONNull(value) {
		if err := json.Unmarshal(value, &out.ProxyID); err != nil {
			return out, toolErr("INVALID_PARAMETER", "proxy config proxy_id must be an unsigned integer")
		}
		out.HasProxyID = true
	}
	return out, nil
}

func destinationString(raw json.RawMessage, field string) (string, error) {
	if isJSONNull(raw) {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", toolErr("INVALID_PARAMETER", "%s must be a string", field)
	}
	return s, nil
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

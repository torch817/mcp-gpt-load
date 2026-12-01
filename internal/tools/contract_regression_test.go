package tools

import (
	"encoding/json"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
)

// TestGroupCreateRejectsMalformedModelDocumentLocally covers D1: rc.67 requires
// a models array whose entries carry alias_enabled, and rejects the invented
// "api" connection type. None of these may reach upstream.
func TestGroupCreateRejectsMalformedModelDocumentLocally(t *testing.T) {
	cases := []struct {
		name string
		in   GroupCreateIn
	}{
		{
			name: "models absent",
			in:   GroupCreateIn{Name: "x", ChannelID: "openai", ConnectionType: "api_key"},
		},
		{
			name: "alias_enabled absent",
			in: GroupCreateIn{Name: "x", ChannelID: "openai", ConnectionType: "api_key",
				Models: []GroupModelIn{{ID: "gpt-x"}}},
		},
		{
			name: "empty model id",
			in: GroupCreateIn{Name: "x", ChannelID: "openai", ConnectionType: "api_key",
				Models: []GroupModelIn{{ID: "  ", AliasEnabled: ptr(false)}}},
		},
		{
			name: "alias_enabled without alias",
			in: GroupCreateIn{Name: "x", ChannelID: "openai", ConnectionType: "api_key",
				Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(true)}}},
		},
		{
			name: "legacy api connection type",
			in: GroupCreateIn{Name: "x", ChannelID: "openai", ConnectionType: "api",
				Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, config.RoleOperator, false)
			_, err := h.api.groupCreate(h.ctx(), tc.in)
			mustCode(t, err, "INVALID_PARAMETER")
			if n := h.fake.RequestCount("POST", "/api/groups"); n != 0 {
				t.Fatalf("malformed create reached upstream %d times", n)
			}
		})
	}
}

func TestGroupCreateAcceptsEmptyModelsArray(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	// rc.67 requires the models field to be present, but an empty array is valid.
	env := mustOK(t)(h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "empty-models", ChannelID: "openai", ConnectionType: "api_key",
		Models: []GroupModelIn{},
	}))
	if env.Data == nil {
		t.Fatal("create returned no data")
	}
	if n := h.fake.RequestCount("POST", "/api/groups"); n != 1 {
		t.Fatalf("valid create expected one upstream call, got %d", n)
	}
}

// TestRouteInspectRequiresAccessKeyLocally covers D2: rc.67 rejects a zero
// access_key_id, so the tool rejects it before calling upstream.
func TestRouteInspectRequiresAccessKeyLocally(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	_, err := h.api.routeInspect(h.ctx(), RouteInspectIn{Protocol: "openai-completions", ExternalModel: "gpt-x"})
	mustCode(t, err, "INVALID_PARAMETER")
	if n := h.fake.RequestCount("POST", "/api/route/inspect"); n != 0 {
		t.Fatalf("route_inspect without a key reached upstream %d times", n)
	}
	_, err = h.api.routeMatrix(h.ctx(), RouteMatrixIn{Protocol: "openai-completions", Models: []string{"gpt-x"}})
	mustCode(t, err, "INVALID_PARAMETER")
}

func TestGroupCreateSendsRc67ModelDocument(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	mustOK(t)(h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "wire", ChannelID: "openai", ConnectionType: "api_key",
		Models: []GroupModelIn{{ID: "gpt-x", Alias: "gpt-x-alias", AliasEnabled: ptr(true)}},
	}))
	req, ok := h.fake.LastRequest("POST", "/api/groups")
	if !ok {
		t.Fatal("create did not reach upstream")
	}
	var body struct {
		Models []struct {
			ID           string `json:"id"`
			Alias        string `json:"alias"`
			AliasEnabled *bool  `json:"alias_enabled"`
		} `json:"models"`
		Priority *int32 `json:"priority"`
	}
	if err := json.Unmarshal(req.Body, &body); err != nil {
		t.Fatalf("upstream body is not JSON: %v", err)
	}
	if len(body.Models) != 1 || body.Models[0].AliasEnabled == nil || !*body.Models[0].AliasEnabled {
		t.Fatalf("models document lost alias_enabled: %s", req.Body)
	}
	if body.Models[0].Alias != "gpt-x-alias" {
		t.Fatalf("alias not sent: %s", req.Body)
	}
}

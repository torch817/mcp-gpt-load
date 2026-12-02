package tools

// rc.68 adds header_rules.default to the settings/group-detail surface and
// accepts it on writes. The local settings allowlist is top-level only, so the
// nested document must be forwarded verbatim rather than rejected or stripped.

import (
	"strings"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
)

func TestSettingsForwardHeaderRulesDefault(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, false)
	rules := map[string]any{
		"request": []any{map[string]any{"header": "X-Trace", "value": "1"}},
		"default": map[string]string{"X-API-Key": "${API_KEY}"},
	}
	env := mustOK(t)(h.api.settingsUpdate(h.ctx(), SettingsUpdateIn{
		Settings: map[string]any{"header_rules": rules},
	}))
	_ = env
	stored, ok := h.fake.Settings["header_rules"]
	if !ok {
		t.Fatal("header_rules was not forwarded to upstream")
	}
	if !strings.Contains(string(stored), `"default"`) || !strings.Contains(string(stored), "${API_KEY}") {
		t.Fatalf("header_rules.default was not forwarded verbatim: %s", stored)
	}

	got := mustOK(t)(h.api.settingsGet(h.ctx(), InstanceIn{}))
	raw := string(got.RawData())
	if !strings.Contains(raw, `"default"`) || !strings.Contains(raw, "${API_KEY}") {
		t.Fatalf("header_rules.default did not survive the read path: %s", raw)
	}
}

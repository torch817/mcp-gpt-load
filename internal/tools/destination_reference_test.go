package tools

// Regressions for R2 and R3: the destination guard read the settings
// proxy_config with an exact `url` key while rc.67 decodes that DTO through
// encoding/json (case-insensitive field matching), so `"URL"`/`"uRl"` reached
// the upstream decoder unchecked; and `proxy_config.proxy_id` references a
// managed proxy whose URL lives in the proxy catalog, which the guard never
// resolved. Synthetic fakeapi only; no network, no real proxy.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/fakeapi"
	"github.com/torch817/mcp-gpt-load/internal/journal"
)

const metadataTarget = "http://169.254.169.254/latest/meta-data"
const allowedTarget = "http://127.0.0.1:3128"

func settingsWithProxy(proxy map[string]any) SettingsUpdateIn {
	return SettingsUpdateIn{Settings: map[string]any{"proxy_config": proxy}}
}

// R2: every case spelling that encoding/json accepts must be guarded.
func TestSettingsProxyConfigCaseVariantsRefused(t *testing.T) {
	for _, key := range []string{"URL", "uRl", "Url", "uRL"} {
		t.Run(key, func(t *testing.T) {
			h := newHarness(t, config.RoleAdmin, true)
			before := len(h.fake.Recorded())
			_, err := h.api.settingsUpdate(h.ctx(), settingsWithProxy(map[string]any{
				"mode": "custom", key: metadataTarget,
			}))
			if err == nil {
				t.Fatalf("%s proxy_config destination was accepted", key)
			}
			if code := codeOf(err); code != "TARGET_METADATA" {
				t.Fatalf("code = %s (%s), want TARGET_METADATA", code, err)
			}
			if writes := mutatingRequests(h, before); len(writes) != 0 {
				t.Fatalf("denied destination wrote upstream: %v", writes)
			}
			if _, ok := h.fake.Settings["proxy_config"]; ok {
				t.Fatal("denied proxy_config reached the upstream settings store")
			}
		})
	}
}

// R2: two keys that decode to the same field make the effective destination
// depend on member order; refuse rather than guess.
func TestSettingsProxyConfigCaseCollisionRefused(t *testing.T) {
	for _, order := range []string{"url-first", "URL-first"} {
		t.Run(order, func(t *testing.T) {
			h := newHarness(t, config.RoleAdmin, true)
			proxy := map[string]any{"mode": "custom", "URL": metadataTarget, "url": allowedTarget}
			if order == "URL-first" {
				proxy = map[string]any{"mode": "custom", "url": allowedTarget, "URL": metadataTarget}
			}
			before := len(h.fake.Recorded())
			_, err := h.api.settingsUpdate(h.ctx(), settingsWithProxy(proxy))
			if err == nil {
				t.Fatal("a case-colliding proxy_config was accepted")
			}
			if code := codeOf(err); code != "INVALID_PARAMETER" {
				t.Fatalf("code = %s (%s), want INVALID_PARAMETER", code, err)
			}
			if writes := mutatingRequests(h, before); len(writes) != 0 {
				t.Fatalf("ambiguous destination wrote upstream: %v", writes)
			}
		})
	}
}

// R2: malformed destination documents are refused locally instead of being
// forwarded to a decoder this server cannot mirror.
func TestMalformedProxyConfigRefused(t *testing.T) {
	cases := map[string]map[string]any{
		"string":           {"proxy_config": "custom"},
		"array":            {"proxy_config": []any{"custom"}},
		"url-not-string":   {"proxy_config": map[string]any{"mode": "custom", "url": 42}},
		"proxy-id-not-num": {"proxy_config": map[string]any{"mode": "custom", "proxy_id": "30"}},
		"url-and-proxy-id": {"proxy_config": map[string]any{"mode": "custom", "url": allowedTarget, "proxy_id": 30}},
	}
	for name, settings := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, config.RoleAdmin, true)
			before := len(h.fake.Recorded())
			_, err := h.api.settingsUpdate(h.ctx(), SettingsUpdateIn{Settings: settings})
			if err == nil {
				t.Fatalf("%s: malformed proxy_config was accepted", name)
			}
			if code := codeOf(err); code != "INVALID_PARAMETER" {
				t.Fatalf("%s: code = %s (%s), want INVALID_PARAMETER", name, code, err)
			}
			if writes := mutatingRequests(h, before); len(writes) != 0 {
				t.Fatalf("%s: malformed destination wrote upstream: %v", name, writes)
			}
		})
	}
}

// R2 control: the folded decode accepts the allowed target, so the fix is an
// alignment with upstream decoding, not a blanket ban on unknown spellings.
func TestSettingsProxyConfigCaseVariantAllowedTarget(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	env, err := h.api.settingsUpdate(h.ctx(), settingsWithProxy(map[string]any{
		"mode": "custom", "uRl": allowedTarget,
	}))
	if err != nil {
		t.Fatalf("allowed target refused: %v", err)
	}
	if env.Operation != "control.settings.update" {
		t.Fatalf("unexpected envelope %+v", env)
	}
	if _, ok := h.fake.Settings["proxy_config"]; !ok {
		t.Fatal("allowed proxy_config did not reach the settings store")
	}
}

// R2: the global settings destination is guarded at preview and at apply.
func TestSettingsProxyConfigCaseVariantRefusedAtPreviewAndApply(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "case variant proxy",
		Steps: []ChangeStep{{Op: "settings_update", Settings: map[string]any{
			"proxy_config": map[string]any{"mode": "custom", "URL": metadataTarget},
		}}},
	})
	if err == nil || codeOf(err) != "TARGET_METADATA" {
		t.Fatalf("preview err = %v (%s), want TARGET_METADATA", err, codeOf(err))
	}
	if files := planFiles(t, h.stateDir); len(files) != 0 {
		t.Fatalf("refused preview wrote plan files: %v", files)
	}

	expected, fpErr := h.api.settingsFingerprint(h.ctx(), "test")
	if fpErr != nil {
		t.Fatalf("settings fingerprint: %v", fpErr)
	}
	body, err := json.Marshal(ChangeStep{Op: "settings_update", Settings: map[string]any{
		"proxy_config": map[string]any{"mode": "custom", "URL": metadataTarget},
	}})
	if err != nil {
		t.Fatal(err)
	}
	plan := journal.Plan{
		ID: journal.NewID(), Instance: "test", CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(30 * time.Minute), Summary: "crafted case variant plan",
		Steps: []journal.PlanStep{{Index: 0, Op: "settings_update", Instance: "test",
			Target: "settings:global", Body: body, ExpectedBefore: expected}},
	}
	if err := h.api.Journal.SavePlan(plan); err != nil {
		t.Fatalf("seed plan: %v", err)
	}
	before := len(h.fake.Recorded())
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.ID})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(out.Steps) != 1 || out.Steps[0].ErrorCode != "TARGET_METADATA" {
		t.Fatalf("crafted plan step = %+v, want TARGET_METADATA", out.Steps)
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("crafted plan wrote upstream: %v", writes)
	}
}

// R2: the group proxy DTO is the same rc.67 Config type. Case variants were
// already matched by the struct decode; prove that stays true and that the
// preview now checks the carrier too.
func TestGroupProxyDestinationCheckedAtPreview(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "group proxy metadata",
		Steps: []ChangeStep{{Op: "group_settings_update", GroupID: 1,
			Proxy: map[string]any{"mode": "custom", "URL": metadataTarget}}},
	})
	if err == nil || codeOf(err) != "TARGET_METADATA" {
		t.Fatalf("preview err = %v (%s), want TARGET_METADATA", err, codeOf(err))
	}
	if files := planFiles(t, h.stateDir); len(files) != 0 {
		t.Fatalf("refused preview wrote plan files: %v", files)
	}

	before := len(h.fake.Recorded())
	_, err = h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{GroupID: 1,
		Proxy: map[string]any{"mode": "custom", "uRl": metadataTarget}})
	if err == nil || codeOf(err) != "TARGET_METADATA" {
		t.Fatalf("direct err = %v (%s), want TARGET_METADATA", err, codeOf(err))
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("denied group proxy wrote upstream: %v", writes)
	}
}

// --- R3: managed proxy references -------------------------------------------

func seedManagedProxy(t *testing.T, h *harness, proxy fakeapi.Proxy) {
	t.Helper()
	h.fake.Proxies[proxy.ID] = &proxy
}

// R3: proxy_id names a stored entity whose URL lives in the proxy catalog;
// the guard must resolve it and apply the same destination policy.
func TestSettingsProxyIDMetadataRefused(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	seedManagedProxy(t, h, fakeapi.Proxy{ID: 31, Name: "meta", URL: metadataTarget,
		DisplayURL: "http://169.254.169.254:3128", Enabled: true})
	before := len(h.fake.Recorded())
	_, err := h.api.settingsUpdate(h.ctx(), settingsWithProxy(map[string]any{
		"mode": "custom", "proxy_id": 31,
	}))
	if err == nil {
		t.Fatal("proxy_id resolving to a metadata destination was accepted")
	}
	if code := codeOf(err); code != "TARGET_METADATA" {
		t.Fatalf("code = %s (%s), want TARGET_METADATA", code, err)
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("denied managed proxy wrote upstream: %v", writes)
	}
	if _, ok := h.fake.Settings["proxy_config"]; ok {
		t.Fatal("denied proxy_id reached the settings store")
	}
}

func TestGroupProxyIDMetadataRefused(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	seedManagedProxy(t, h, fakeapi.Proxy{ID: 31, Name: "meta", URL: metadataTarget,
		DisplayURL: "http://169.254.169.254:3128", Enabled: true})
	before := len(h.fake.Recorded())
	_, err := h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{GroupID: 1,
		Proxy: map[string]any{"mode": "custom", "proxy_id": 31}})
	if err == nil || codeOf(err) != "TARGET_METADATA" {
		t.Fatalf("err = %v (%s), want TARGET_METADATA", err, codeOf(err))
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("denied managed proxy wrote upstream: %v", writes)
	}
}

func TestSettingsProxyIDRefusedAtPreviewAndApply(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	seedManagedProxy(t, h, fakeapi.Proxy{ID: 31, Name: "meta", URL: metadataTarget,
		DisplayURL: "http://169.254.169.254:3128", Enabled: true})
	_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "managed proxy reference",
		Steps: []ChangeStep{{Op: "settings_update", Settings: map[string]any{
			"proxy_config": map[string]any{"mode": "custom", "proxy_id": 31},
		}}},
	})
	if err == nil || codeOf(err) != "TARGET_METADATA" {
		t.Fatalf("preview err = %v (%s), want TARGET_METADATA", err, codeOf(err))
	}
	if files := planFiles(t, h.stateDir); len(files) != 0 {
		t.Fatalf("refused preview wrote plan files: %v", files)
	}

	expected, fpErr := h.api.settingsFingerprint(h.ctx(), "test")
	if fpErr != nil {
		t.Fatalf("settings fingerprint: %v", fpErr)
	}
	body, err := json.Marshal(ChangeStep{Op: "settings_update", Settings: map[string]any{
		"proxy_config": map[string]any{"mode": "custom", "proxy_id": 31},
	}})
	if err != nil {
		t.Fatal(err)
	}
	plan := journal.Plan{
		ID: journal.NewID(), Instance: "test", CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(30 * time.Minute), Summary: "crafted managed proxy plan",
		Steps: []journal.PlanStep{{Index: 0, Op: "settings_update", Instance: "test",
			Target: "settings:global", Body: body, ExpectedBefore: expected}},
	}
	if err := h.api.Journal.SavePlan(plan); err != nil {
		t.Fatalf("seed plan: %v", err)
	}
	before := len(h.fake.Recorded())
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.ID})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(out.Steps) != 1 || out.Steps[0].ErrorCode != "TARGET_METADATA" {
		t.Fatalf("crafted plan step = %+v, want TARGET_METADATA", out.Steps)
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("crafted plan wrote upstream: %v", writes)
	}
}

// R3: an unresolvable or disabled reference fails closed; an allowed managed
// proxy still works.
func TestManagedProxyReferenceResolution(t *testing.T) {
	t.Run("unknown-id", func(t *testing.T) {
		h := newHarness(t, config.RoleAdmin, true)
		before := len(h.fake.Recorded())
		_, err := h.api.settingsUpdate(h.ctx(), settingsWithProxy(map[string]any{
			"mode": "custom", "proxy_id": 99,
		}))
		if err == nil || codeOf(err) != "PROXY_REFERENCE_UNRESOLVED" {
			t.Fatalf("err = %v (%s), want PROXY_REFERENCE_UNRESOLVED", err, codeOf(err))
		}
		if writes := mutatingRequests(h, before); len(writes) != 0 {
			t.Fatalf("unresolved reference wrote upstream: %v", writes)
		}
	})
	t.Run("catalog-read-failed", func(t *testing.T) {
		h := newHarness(t, config.RoleAdmin, true)
		h.fake.FailOnce["GET /proxies"] = 403
		_, err := h.api.settingsUpdate(h.ctx(), settingsWithProxy(map[string]any{
			"mode": "custom", "proxy_id": 30,
		}))
		if err == nil || codeOf(err) != "PROXY_REFERENCE_UNRESOLVED" {
			t.Fatalf("err = %v (%s), want PROXY_REFERENCE_UNRESOLVED", err, codeOf(err))
		}
	})
	t.Run("disabled", func(t *testing.T) {
		h := newHarness(t, config.RoleAdmin, true)
		seedManagedProxy(t, h, fakeapi.Proxy{ID: 32, Name: "off", URL: "http://proxy.example.test:3128",
			DisplayURL: "http://proxy.example.test:3128", Enabled: false})
		_, err := h.api.settingsUpdate(h.ctx(), settingsWithProxy(map[string]any{
			"mode": "custom", "proxy_id": 32,
		}))
		if err == nil || codeOf(err) != "PROXY_REFERENCE_DISABLED" {
			t.Fatalf("err = %v (%s), want PROXY_REFERENCE_DISABLED", err, codeOf(err))
		}
	})
	t.Run("allowed", func(t *testing.T) {
		h := newHarness(t, config.RoleAdmin, true)
		if _, err := h.api.settingsUpdate(h.ctx(), settingsWithProxy(map[string]any{
			"mode": "custom", "proxy_id": 30,
		})); err != nil {
			t.Fatalf("allowed managed proxy refused: %v", err)
		}
		if _, ok := h.fake.Settings["proxy_config"]; !ok {
			t.Fatal("allowed proxy_id did not reach the settings store")
		}
	})
}

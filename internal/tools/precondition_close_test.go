package tools

// Regressions for the two blocking findings of the independent post-fix
// acceptance: (B1) a preview whose expected-before read failed recorded an
// empty fingerprint that apply then skipped, and (B2) settings.proxy_config.url
// bypassed the outbound destination policy. Synthetic fakeapi only.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/journal"
)

// fingerprintOps are the operations that overwrite an object this server can
// fingerprint. group_create and the credential/access-key/price/proxy ops have
// no fingerprint source and must not be forced into one.
var fingerprintOps = []string{
	"group_settings_update", "group_channel_update", "group_models_update", "group_delete", "settings_update",
}

func fingerprintStep(op string) ChangeStep {
	switch op {
	case "group_settings_update":
		return ChangeStep{Op: op, GroupID: 1, Priority: ptr(int32(5))}
	case "group_channel_update":
		return ChangeStep{Op: op, GroupID: 1, ChannelID: "openai"}
	case "group_models_update":
		return ChangeStep{Op: op, GroupID: 1,
			Models: []any{map[string]any{"id": "gpt-x", "alias_enabled": false}}}
	case "group_delete":
		return ChangeStep{Op: op, GroupID: 2, ConfirmName: "beta"}
	case "settings_update":
		return ChangeStep{Op: op, Settings: map[string]any{"retry_count": 3}}
	}
	panic("unknown fingerprint op " + op)
}

func fingerprintReadKey(op string) string {
	if op == "settings_update" {
		return "GET /settings"
	}
	if op == "group_delete" {
		return "GET /groups/2/settings"
	}
	return "GET /groups/1/settings"
}

// malformedBody is a success-status envelope with an unusable body: not JSON at
// all for a group document, and no values document for global settings.
func malformedBody(op string) string {
	if op == "settings_update" {
		return `{"code":0,"message":"ok","data":{"revision":1}}`
	}
	return `<html>not the documented envelope</html>`
}

// injectReadFailure installs one failure mode on the fingerprint read path.
func injectReadFailure(h *harness, op string, mode string) {
	key := fingerprintReadKey(op)
	switch mode {
	case "403":
		h.fake.FailOnce[key] = 403
	case "429":
		h.fake.FailOnce[key] = 429
	case "503-exhausted":
		// maxRetries is 2, so three consecutive 503s exhaust the read retry.
		h.fake.FailQueue[key] = []int{503, 503, 503}
	case "timeout-exhausted":
		// The drop hook matches the full request path (it runs before /api is
		// trimmed). net/http may transparently retry an idempotent request on a
		// connection that closed before the response, so drop more than the
		// client-level retry budget (maxRetries 2) to guarantee every attempt fails.
		h.fake.DropTimes["GET /api"+strings.TrimPrefix(key, "GET ")] = 8
	case "malformed":
		h.fake.RawOnce[key] = malformedBody(op)
	default:
		panic("unknown failure mode " + mode)
	}
}

// mutatingRequests lists non-GET requests issued since index from.
func mutatingRequests(h *harness, from int) []string {
	var out []string
	for _, r := range h.fake.Recorded()[from:] {
		if r.Method != "GET" {
			out = append(out, r.Method+" "+r.Path)
		}
	}
	return out
}

// codeOf returns the stable tool-error code, or "" for success.
func codeOf(err error) string {
	if err == nil {
		return ""
	}
	return AsToolError(err).Code
}

func planFiles(t *testing.T, stateDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(stateDir, "plans"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read plans dir: %v", err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	return names
}

// B1: a failed preview read must refuse the preview, leaving no plan file and
// no upstream write. Covers every fingerprint-dependent op for the fast failure
// modes and both fingerprint sources for retry exhaustion and malformed bodies.
func TestPreviewRefusesFingerprintReadFailures(t *testing.T) {
	allOps := map[string][]string{
		"403": { // non-retryable
			"group_settings_update", "group_channel_update", "group_models_update", "group_delete", "settings_update",
		},
		"429": {
			"group_settings_update", "group_channel_update", "group_models_update", "group_delete", "settings_update",
		},
		"malformed": {
			"group_settings_update", "group_channel_update", "group_models_update", "group_delete", "settings_update",
		},
		"503-exhausted":     {"group_settings_update", "settings_update"},
		"timeout-exhausted": {"group_settings_update", "settings_update"},
	}
	for mode, ops := range allOps {
		for _, op := range ops {
			t.Run(mode+"/"+op, func(t *testing.T) {
				h := newHarness(t, config.RoleAdmin, true)
				before := len(h.fake.Recorded())
				injectReadFailure(h, op, mode)

				_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
					Summary: "precondition read failure",
					Steps:   []ChangeStep{fingerprintStep(op)},
				})
				if err == nil {
					t.Fatalf("preview succeeded after a %s fingerprint read failure", mode)
				}
				te := AsToolError(err)
				if te.Code != "PRECONDITION_READ_FAILED" {
					t.Fatalf("preview code = %s (%s), want PRECONDITION_READ_FAILED", te.Code, te.Message)
				}
				var details map[string]string
				if err := json.Unmarshal([]byte(te.Details), &details); err != nil {
					t.Fatalf("details are not a code map: %s", te.Details)
				}
				if details["read_error"] == "" {
					t.Fatalf("details lost the underlying read error: %s", te.Details)
				}
				if files := planFiles(t, h.stateDir); len(files) != 0 {
					t.Fatalf("a refused preview wrote plan files: %v", files)
				}
				if writes := mutatingRequests(h, before); len(writes) != 0 {
					t.Fatalf("a refused preview wrote upstream: %v", writes)
				}
				if h.fake.Groups[1].Priority == 5 {
					t.Fatalf("group priority changed despite the refused preview")
				}
				if _, ok := h.fake.Groups[2]; !ok {
					t.Fatalf("group 2 was deleted despite the refused preview")
				}
			})
		}
	}
}

// B1: a plan that has no expected-before fingerprint for an overwrite op must
// be refused at apply, before any journal-driven side effect. This is the
// legacy/hand-edited shape; preview can no longer produce it.
func TestApplyRefusesLegacyPlanMissingRequiredFingerprint(t *testing.T) {
	for _, op := range fingerprintOps {
		t.Run(op, func(t *testing.T) {
			h := newHarness(t, config.RoleAdmin, true)
			if op == "group_settings_update" {
				h.fake.Groups[1].Priority = 42
			}
			body, err := json.Marshal(fingerprintStep(op))
			if err != nil {
				t.Fatal(err)
			}
			plan := journal.Plan{
				ID:        journal.NewID(),
				Instance:  "test",
				CreatedAt: time.Now().UTC(),
				ExpiresAt: time.Now().UTC().Add(30 * time.Minute),
				Summary:   "legacy plan without a fingerprint",
				Steps: []journal.PlanStep{{
					Index: 0, Op: op, Instance: "test", Target: "test-target", Body: body,
					ExpectedBefore: "",
				}},
			}
			if err := h.api.Journal.SavePlan(plan); err != nil {
				t.Fatalf("seed legacy plan: %v", err)
			}
			before := len(h.fake.Recorded())

			out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.ID})
			if err != nil {
				t.Fatalf("apply returned a tool error instead of a per-step failure: %v", err)
			}
			if out.Status == "applied" {
				t.Fatalf("legacy plan reported applied")
			}
			if len(out.Steps) != 1 || out.Steps[0].ErrorCode != "PRECONDITION_UNAVAILABLE" {
				t.Fatalf("step result = %+v, want PRECONDITION_UNAVAILABLE", out.Steps)
			}
			if writes := mutatingRequests(h, before); len(writes) != 0 {
				t.Fatalf("legacy plan wrote upstream: %v", writes)
			}
			if h.fake.Groups[1].Priority == 5 {
				t.Fatalf("legacy plan overwrote priority despite the refusal")
			}
			if _, ok := h.fake.Groups[2]; !ok {
				t.Fatalf("legacy plan deleted group 2 despite the refusal")
			}
		})
	}
}

// B1 control: a create step legitimately has no expected-before value and must
// still apply; the missing-fingerprint refusal must not swallow creates.
func TestApplyAllowsCreateWithoutFingerprint(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	step := ChangeStep{Op: "group_create", ConfirmName: "gamma", ChannelID: "openai",
		ConnectionType: "api_key", Models: []any{}}
	body, err := json.Marshal(step)
	if err != nil {
		t.Fatal(err)
	}
	plan := journal.Plan{
		ID: journal.NewID(), Instance: "test", CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(30 * time.Minute), Summary: "legacy create",
		Steps: []journal.PlanStep{{Index: 0, Op: "group_create", Instance: "test", Target: "group:new:gamma", Body: body}},
	}
	if err := h.api.Journal.SavePlan(plan); err != nil {
		t.Fatalf("seed plan: %v", err)
	}
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.ID})
	if err != nil {
		t.Fatalf("apply create: %v", err)
	}
	if out.Status != "applied" {
		t.Fatalf("create plan status = %q steps=%+v, want applied", out.Status, out.Steps)
	}
}

// B1 control: every fingerprint op still previews and applies with a recorded
// fingerprint, so the fail-closed change did not break the valid path.
func TestPreviewApplyFingerprintOpsStillWork(t *testing.T) {
	for _, op := range fingerprintOps {
		t.Run(op, func(t *testing.T) {
			h := newHarness(t, config.RoleAdmin, true)
			plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
				Summary: "valid " + op,
				Steps:   []ChangeStep{fingerprintStep(op)},
			})
			if err != nil {
				t.Fatalf("preview: %v", err)
			}
			stored, err := h.api.Journal.LoadPlan(plan.PlanID)
			if err != nil {
				t.Fatalf("load plan: %v", err)
			}
			if stored.Steps[0].ExpectedBefore == "" {
				t.Fatalf("preview recorded no fingerprint for %s", op)
			}
			out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
			if err != nil {
				t.Fatalf("apply: %v", err)
			}
			if out.Status != "applied" {
				t.Fatalf("apply status = %q steps=%+v, want applied", out.Status, out.Steps)
			}
			if op == "group_delete" {
				if _, ok := h.fake.Groups[2]; ok {
					t.Fatalf("group_delete applied but group 2 still exists")
				}
			}
		})
	}
}

// B2: the direct settings_update tool must apply the destination policy to the
// rc.67 global proxy_config URL and make no upstream call when it refuses.
func TestSettingsProxyConfigDestinationPolicy(t *testing.T) {
	for name, target := range map[string]string{
		"metadata-ip":       "http://169.254.169.254/latest/meta-data",
		"metadata-hostname": "http://metadata.google.internal/computeMetadata/v1/",
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, config.RoleAdmin, true)
			before := len(h.fake.Recorded())
			_, err := h.api.settingsUpdate(h.ctx(), SettingsUpdateIn{Settings: map[string]any{
				"proxy_config": map[string]any{"mode": "custom", "url": target},
			}})
			if err == nil {
				t.Fatalf("settings_update accepted a metadata proxy_config destination")
			}
			if code := codeOf(err); code != "TARGET_METADATA" {
				t.Fatalf("code = %s, want TARGET_METADATA", code)
			}
			if writes := mutatingRequests(h, before); len(writes) != 0 {
				t.Fatalf("denied destination still wrote upstream: %v", writes)
			}
			if _, ok := h.fake.Settings["proxy_config"]; ok {
				t.Fatalf("denied proxy_config reached the upstream settings store")
			}
		})
	}
}

// B2: a change set carrying the same destination is refused at preview; if a
// plan is crafted past preview, apply refuses before the mutation.
func TestChangeSetSettingsProxyConfigRefused(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "global proxy",
		Steps: []ChangeStep{{Op: "settings_update", Settings: map[string]any{
			"proxy_config": map[string]any{"mode": "custom", "url": "http://169.254.169.254/"},
		}}},
	})
	if err == nil || codeOf(err) != "TARGET_METADATA" {
		t.Fatalf("preview err = %v (%s), want TARGET_METADATA", err, codeOf(err))
	}
	if files := planFiles(t, h.stateDir); len(files) != 0 {
		t.Fatalf("refused preview wrote plan files: %v", files)
	}

	// Craft the plan directly to prove the shared request layer refuses too.
	expected, fpErr := h.api.settingsFingerprint(h.ctx(), "test")
	if fpErr != nil {
		t.Fatalf("settings fingerprint: %v", fpErr)
	}
	step := ChangeStep{Op: "settings_update", Settings: map[string]any{
		"proxy_config": map[string]any{"mode": "custom", "url": "http://169.254.169.254/"},
	}}
	body, err := json.Marshal(step)
	if err != nil {
		t.Fatal(err)
	}
	plan := journal.Plan{
		ID: journal.NewID(), Instance: "test", CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(30 * time.Minute), Summary: "crafted proxy plan",
		Steps: []journal.PlanStep{{Index: 0, Op: "settings_update", Instance: "test", Target: "settings:global",
			Body: body, ExpectedBefore: expected}},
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

// B2 control: an allowed private destination still passes, direct and change
// set, so the guard honors policy.allowed_probe_targets.
func TestSettingsProxyConfigAllowedPrivateTarget(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	const allowed = "http://127.0.0.1:3128"
	if _, err := h.api.settingsUpdate(h.ctx(), SettingsUpdateIn{Settings: map[string]any{
		"proxy_config": map[string]any{"mode": "custom", "url": allowed},
	}}); err != nil {
		t.Fatalf("allowed proxy_config refused direct: %v", err)
	}
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "allowed proxy",
		Steps: []ChangeStep{{Op: "settings_update", Settings: map[string]any{
			"proxy_config": map[string]any{"mode": "custom", "url": allowed},
		}}},
	})
	if err != nil {
		t.Fatalf("allowed proxy_config refused at preview: %v", err)
	}
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if out.Status != "applied" {
		t.Fatalf("allowed proxy plan status = %q steps=%+v", out.Status, out.Steps)
	}
}

// B2 control: the guard is scoped to the actual rc.67 destination shape. An
// unrelated nested URL-valued setting is not a destination and must pass;
// proxy_config without a url is not a destination either.
func TestSettingsNonDestinationValuesNotBlocked(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	cases := []map[string]any{
		{"header_rules": []any{map[string]any{"key": "X-Sample", "value": "http://169.254.169.254/not-a-destination"}}},
		{"proxy_config": map[string]any{"mode": "direct"}},
	}
	for i, settings := range cases {
		if _, err := h.api.settingsUpdate(h.ctx(), SettingsUpdateIn{Settings: settings}); err != nil {
			t.Fatalf("case %d: non-destination setting was refused: %v", i, err)
		}
	}
}

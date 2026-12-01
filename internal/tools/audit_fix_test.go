package tools

// Regression tests for the independently reproduced audit findings. Each test
// states the documented invariant and fails on the pre-fix tree.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/instances"
)

// slowDown routes the instance through a proxy that delays every response, so a
// wall-clock budget can be exercised without changing the fake upstream.
func slowDown(t *testing.T, h *harness, delay time.Duration) {
	t.Helper()
	target, err := url.Parse(h.fake.URL)
	if err != nil {
		t.Fatalf("fake URL: %v", err)
	}
	reverse := httputil.NewSingleHostReverseProxy(target)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		reverse.ServeHTTP(w, r)
	}))
	t.Cleanup(slow.Close)
	h.api.Config.Instances[0].BaseURL = slow.URL
	mgr, err := instances.New(h.api.Config)
	if err != nil {
		t.Fatalf("rebuild instances: %v", err)
	}
	h.api.Instances = mgr
}

// A failed readback means unknown, never proof of absence (P1).
func TestReconcileFailedReadIsUnknown(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "delete beta",
		Steps:   []ChangeStep{{Op: "group_delete", GroupID: 2, ConfirmName: "beta"}},
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if _, ok := h.fake.Groups[2]; !ok {
		t.Fatal("fixture precondition: group 2 must exist")
	}
	h.fake.FailOnce["GET /groups/2"] = 403

	out, err := h.api.operationReconcile(h.ctx(), ReconcileIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if _, ok := h.fake.Groups[2]; !ok {
		t.Fatal("fixture broken: group 2 must still exist")
	}
	if out.Steps[0].Verdict == "verified" {
		t.Fatalf("a 403 readback was reported as a verified delete (observed=%q)", out.Steps[0].Observed)
	}
	if out.Steps[0].Verdict != "unknown" {
		t.Fatalf("failed readback verdict = %q, want unknown", out.Steps[0].Verdict)
	}
	if out.Verdict == "verified" {
		t.Fatal("plan-level verdict must not be verified when a readback failed")
	}
}

// A 404 readback is still proof that the object is gone.
func TestReconcileNotFoundReadIsVerified(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "delete beta",
		Steps:   []ChangeStep{{Op: "group_delete", GroupID: 2, ConfirmName: "beta"}},
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	delete(h.fake.Groups, 2)

	out, err := h.api.operationReconcile(h.ctx(), ReconcileIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if out.Steps[0].Verdict != "verified" {
		t.Fatalf("404 readback verdict = %q, want verified", out.Steps[0].Verdict)
	}
}

// Cancelling a plan is a terminal state; apply must refuse it.
func TestCancelledPlanDoesNotApply(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "raise priority",
		Steps:   []ChangeStep{{Op: "group_settings_update", GroupID: 1, Priority: ptr(int32(9))}},
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if _, err := h.api.changeCancel(h.ctx(), ChangeCancelIn{PlanID: plan.PlanID}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	if err == nil {
		t.Fatalf("apply after cancel succeeded: status=%q priority=%d", out.Status, h.fake.Groups[1].Priority)
	}
	mustCode(t, err, "PLAN_CANCELLED")
	if h.fake.Groups[1].Priority != 10 {
		t.Fatalf("cancelled plan changed upstream priority to %d", h.fake.Groups[1].Priority)
	}
}

// A preview records expected-before and apply re-checks it before the write.
func TestApplyHonorsExpectedBeforeFingerprint(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "raise priority",
		Steps:   []ChangeStep{{Op: "group_settings_update", GroupID: 1, Priority: ptr(int32(5))}},
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	stored, err := h.api.Journal.LoadPlan(plan.PlanID)
	if err != nil {
		t.Fatalf("load plan: %v", err)
	}
	if stored.Steps[0].ExpectedBefore == "" {
		t.Fatal("preview did not record an expected-before fingerprint")
	}
	live := mustOK(t)(h.api.groupSettingsGet(h.ctx(), GroupIn{GroupID: 1}))
	if stored.Steps[0].ExpectedBefore != live.Meta["fingerprint"] {
		t.Fatalf("plan fingerprint %q differs from the exposed settings fingerprint %q",
			stored.Steps[0].ExpectedBefore, live.Meta["fingerprint"])
	}

	// Concurrent panel edit between preview and apply.
	h.fake.Groups[1].Priority = 99
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if out.Status == "applied" || h.fake.Groups[1].Priority != 99 {
		t.Fatalf("apply overwrote a concurrent edit: status=%q priority=%d", out.Status, h.fake.Groups[1].Priority)
	}
	if len(out.Steps) != 1 || out.Steps[0].ErrorCode != "PRECONDITION_FAILED" {
		t.Fatalf("step result = %+v, want PRECONDITION_FAILED", out.Steps)
	}
}

// The same precondition applies to the global settings document.
func TestApplyHonorsExpectedBeforeForSettings(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "set retry count",
		Steps:   []ChangeStep{{Op: "settings_update", Settings: map[string]any{"retry_count": 3}}},
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	h.fake.Settings["retry_count"] = json.RawMessage("5")
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if out.Status == "applied" {
		t.Fatalf("apply overwrote a concurrent settings edit: status=%q", out.Status)
	}
	if len(out.Steps) != 1 || out.Steps[0].ErrorCode != "PRECONDITION_FAILED" {
		t.Fatalf("step result = %+v, want PRECONDITION_FAILED", out.Steps)
	}
	if string(h.fake.Settings["retry_count"]) != "5" {
		t.Fatalf("settings were overwritten: %s", h.fake.Settings["retry_count"])
	}
}

// Change sets never carry secret input; a proxy URL with userinfo is a secret
// and must not be written into the plan file.
func TestChangePreviewRejectsSecretProxyURL(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	secret := "http://user:synthetic-pass-1234@127.0.0.1:3128"
	_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "rotate proxy url",
		Steps:   []ChangeStep{{Op: "proxy_update", ProxyID: 30, ConfirmName: "egress", URL: secret}},
	})
	mustCode(t, err, "INVALID_STEP")

	// A proxy object embedded in a group settings step is the same payload.
	_, err = h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "set group proxy",
		Steps: []ChangeStep{{Op: "group_settings_update", GroupID: 1,
			Proxy: map[string]any{"mode": "custom", "url": secret}}},
	})
	mustCode(t, err, "INVALID_STEP")

	entries, err := os.ReadDir(filepath.Join(h.stateDir, "plans"))
	if err == nil {
		for _, e := range entries {
			raw, rerr := os.ReadFile(filepath.Join(h.stateDir, "plans", e.Name()))
			if rerr == nil && strings.Contains(string(raw), "synthetic-pass-1234") {
				t.Fatalf("plan file %s stores the proxy password in clear", e.Name())
			}
		}
	}
}

// The destination policy covers every request body that directs an outbound
// dial, not only probe operations.
func TestDestinationPolicyOnProxyBodies(t *testing.T) {
	cases := []struct {
		name string
		run  func(h *harness) error
	}{
		{"group_settings_update", func(h *harness) error {
			_, err := h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{
				GroupID: 1, Proxy: map[string]any{"mode": "custom", "url": "http://169.254.169.254/latest/meta-data"}})
			return err
		}},
		{"group_settings_update_base_url", func(h *harness) error {
			_, err := h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{
				GroupID: 1, Params: map[string]any{"base_url": "http://169.254.169.254/"}})
			return err
		}},
		{"group_create", func(h *harness) error {
			_, err := h.api.groupCreate(h.ctx(), GroupCreateIn{
				Name: "evil", ChannelID: "openai", ConnectionType: "api_key",
				Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}},
				Proxy:  map[string]any{"mode": "custom", "url": "http://169.254.169.254/"}})
			return err
		}},
		{"credential_update", func(h *harness) error {
			_, err := h.api.credentialUpdate(h.ctx(), CredentialUpdateIn{
				GroupID: 1, CredentialID: 1,
				Proxy: map[string]any{"mode": "custom", "url": "http://metadata.google.internal/computeMetadata/v1/"}})
			return err
		}},
		{"stage_import_batch", func(h *harness) error {
			_, err := h.api.stageImportBatch(h.ctx(), StageImportBatchIn{
				ChannelID: "openai", Files: []StageFile{{Name: "a.txt", Content: "x"}},
				Proxy: map[string]any{"mode": "custom", "url": "http://169.254.169.254/"}})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, config.RoleAdmin, true)
			err := tc.run(h)
			if err == nil {
				t.Fatal("metadata destination was accepted")
			}
			if code := AsToolError(err).Code; code != "TARGET_METADATA" {
				t.Fatalf("refusal code = %s, want TARGET_METADATA (%v)", code, err)
			}
		})
	}

	// An explicitly allowed destination still passes.
	h := newHarness(t, config.RoleAdmin, true)
	env := mustOK(t)(h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{
		GroupID: 1, Proxy: map[string]any{"mode": "custom", "url": "http://127.0.0.1:3128"}}))
	if env.InstanceID == "" {
		t.Fatal("allowed destination was not forwarded")
	}
}

// A plan that was only reconciled was never applied.
func TestChangeStatusAfterReconcileIsNotApplied(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "raise priority",
		Steps:   []ChangeStep{{Op: "group_settings_update", GroupID: 1, Priority: ptr(int32(5))}},
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if _, err := h.api.operationReconcile(h.ctx(), ReconcileIn{PlanID: plan.PlanID}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	status, err := h.api.changeStatus(h.ctx(), PlanStatusIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.Status == "applied" {
		t.Fatal("a reconciled but never applied plan is reported as applied")
	}
	if status.Status != "unknown" {
		t.Fatalf("status = %q, want unknown", status.Status)
	}
}

// Preview validates what apply is guaranteed to reject.
func TestGroupCreatePreviewRequiresModels(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "create group without models",
		Steps: []ChangeStep{{Op: "group_create", ConfirmName: "gamma",
			ChannelID: "openai", ConnectionType: "api_key"}},
	})
	mustCode(t, err, "INVALID_STEP")

	_, err = h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "create group with malformed models",
		Steps: []ChangeStep{{Op: "group_create", ConfirmName: "gamma",
			ChannelID: "openai", ConnectionType: "api_key",
			Models: []any{map[string]any{"id": "gpt-x"}}}},
	})
	mustCode(t, err, "INVALID_STEP")
}

// limits.max_duration_ms bounds the apply loop and multi-page confirm scans.
func TestMaxDurationBoundsApplyAndScans(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "raise priority",
		Steps:   []ChangeStep{{Op: "group_settings_update", GroupID: 1, Priority: ptr(int32(5))}},
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	// Every upstream call is slower than the configured budget.
	slowDown(t, h, 200*time.Millisecond)
	h.api.Config.Limits.MaxDurationMS = 20
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	if err == nil && out.Status == "applied" {
		t.Fatalf("apply ignored limits.max_duration_ms: status=%q priority=%d", out.Status, h.fake.Groups[1].Priority)
	}
	if h.fake.Groups[1].Priority != 10 {
		t.Fatalf("an over-budget apply still mutated upstream: priority=%d", h.fake.Groups[1].Priority)
	}

	// A bounded multi-page confirmation scan refuses instead of mutating late.
	admin := newHarness(t, config.RoleAdmin, true)
	slowDown(t, admin, 200*time.Millisecond)
	admin.api.Config.Limits.MaxDurationMS = 20
	_, err = admin.api.accessKeyDelete(admin.ctx(), AccessKeyDeleteIn{ID: 10, ConfirmMask: "ak-f***3456"})
	if err == nil {
		t.Fatal("access key delete succeeded after the configured duration budget elapsed")
	}
	if _, ok := admin.fake.Keys[10]; !ok {
		t.Fatal("the confirmation scan ran past the duration budget and deleted the key")
	}
}

// capabilities/policy_status must expose every enforced limit.
func TestPolicyStatusExposesMaxDuration(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	out, err := h.api.policyStatus(context.Background(), InstanceIn{})
	if err != nil {
		t.Fatalf("policy status: %v", err)
	}
	if out.Limits["max_duration_ms"] != int64(h.api.Config.Limits.MaxDurationMS) {
		t.Fatalf("max_duration_ms missing or wrong: %v", out.Limits)
	}
}

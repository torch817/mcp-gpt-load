package tools

// Regression coverage for four confirmed defects at the repair baseline
// (baseline.md §2-§5):
//
//   D1  params.endpoint (the azure_openai target) bypassed the shared
//       destination guard on create/discover/update and at preview;
//   D2  a change-set group_create step required confirm_name although the
//       error and the documented field said name;
//   D3  request_diagnose{check_route} sent a route inspect it knew was invalid
//       when the log record carried no access_key_id;
//   D4  usage_report.format selected only the artifact payload, so markdown/csv
//       was a no-op in-band.
//
// Every case runs against the in-process fake API; no network, no real
// provider. The invariant in each denial case is that nothing mutating and no
// probe reached the upstream at all.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/fakeapi"
	"github.com/torch817/mcp-gpt-load/internal/journal"
)

func groupByName(h *harness, name string) (*fakeapi.Group, bool) {
	for _, g := range h.fake.Groups {
		if g.Name == name {
			return g, true
		}
	}
	return nil, false
}

// --- D1: params.endpoint is a destination ----------------------------------

func TestGroupCreateParamsEndpointMetadataRefused(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	before := len(h.fake.Recorded())
	groupsBefore := h.fake.GroupCount()
	_, err := h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "azure-endpoint-metadata", ChannelID: "azure_openai", ConnectionType: "api_key",
		Params: map[string]any{"endpoint": metadataTarget},
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}},
	})
	if code := codeOf(err); code != "TARGET_METADATA" {
		t.Fatalf("code = %s (%v), want TARGET_METADATA", code, err)
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("denied params.endpoint wrote upstream: %v", writes)
	}
	if got := h.fake.GroupCount(); got != groupsBefore {
		t.Fatalf("group count changed from %d to %d", groupsBefore, got)
	}
}

func TestModelsDiscoverParamsEndpointMetadataRefused(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	before := len(h.fake.Recorded())
	_, err := h.api.modelsDiscover(h.ctx(), ModelsDiscoverIn{
		ChannelID: "azure_openai", ConnectionType: "api_key",
		Params: map[string]any{"endpoint": metadataTarget}, Credentials: "sk-fixture",
	})
	if code := codeOf(err); code != "TARGET_METADATA" {
		t.Fatalf("code = %s (%v), want TARGET_METADATA", code, err)
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("denied discovery probed upstream: %v", writes)
	}
}

func TestGroupSettingsUpdateParamsEndpointRefusedDirectAndPreview(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	before := len(h.fake.Recorded())
	_, err := h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{
		GroupID: 1, Params: map[string]any{"endpoint": metadataTarget},
	})
	if code := codeOf(err); code != "TARGET_METADATA" {
		t.Fatalf("direct code = %s (%v), want TARGET_METADATA", code, err)
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("denied direct update wrote upstream: %v", writes)
	}

	_, err = h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "azure endpoint via group settings",
		Steps: []ChangeStep{{Op: "group_settings_update", GroupID: 1,
			Params: map[string]any{"endpoint": metadataTarget}}},
	})
	if code := codeOf(err); code != "TARGET_METADATA" {
		t.Fatalf("preview code = %s (%v), want TARGET_METADATA", code, err)
	}
	if files := planFiles(t, h.stateDir); len(files) != 0 {
		t.Fatalf("refused preview wrote plan files: %v", files)
	}
}

// D1 at preview and apply for group_create: the step body guard keeps a denied
// endpoint out of the plan store, and a crafted plan is refused at apply.
func TestGroupCreateParamsEndpointRefusedAtPreviewAndApply(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	step := ChangeStep{Op: "group_create", Name: ptr("azure-plan"), ChannelID: "azure_openai",
		ConnectionType: "api_key", Models: []any{}, Params: map[string]any{"endpoint": metadataTarget}}
	_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{Summary: "endpoint plan", Steps: []ChangeStep{step}})
	if code := codeOf(err); code != "TARGET_METADATA" {
		t.Fatalf("preview code = %s (%v), want TARGET_METADATA", code, err)
	}
	if files := planFiles(t, h.stateDir); len(files) != 0 {
		t.Fatalf("refused preview wrote plan files: %v", files)
	}

	body, err := json.Marshal(step)
	if err != nil {
		t.Fatal(err)
	}
	plan := journal.Plan{
		ID: journal.NewID(), Instance: "test", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(30 * time.Minute),
		Summary: "crafted endpoint plan",
		Steps: []journal.PlanStep{{Index: 0, Op: "group_create", Instance: "test",
			Target: "group:new:azure-plan", Body: body}},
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

// D1 control: a valid azure endpoint on an allowed target still creates the
// group, and params that are not declared destinations are not scanned for
// URL-shaped text (rc.67 validates params by exact key).
func TestGroupCreateParamsEndpointAllowedControl(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	env, err := h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "azure-endpoint-allowed", ChannelID: "azure_openai", ConnectionType: "api_key",
		Params: map[string]any{"endpoint": allowedTarget},
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}},
	})
	if err != nil {
		t.Fatalf("allowed azure endpoint refused: %v", err)
	}
	if env.Operation != "control.groups.create" {
		t.Fatalf("unexpected envelope %+v", env)
	}
	g, ok := groupByName(h, "azure-endpoint-allowed")
	if !ok {
		t.Fatal("allowed azure group was not created")
	}
	if g.ChannelID != "azure_openai" {
		t.Fatalf("created channel = %s", g.ChannelID)
	}
	if n := countRequests(h, 0, "POST", "/api/groups"); n != 1 {
		t.Fatalf("POST /groups calls = %d, want 1", n)
	}

	// Non-destination params are not scanned: the guard checks exact keys, not
	// arbitrary URL text. The fixture accepts the body (rc.67 would reject the
	// unknown key) so this asserts only that no policy denial is invented.
	if _, err := h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "azure-endpoint-note", ChannelID: "azure_openai", ConnectionType: "api_key",
		Params: map[string]any{"endpoint": allowedTarget, "operator_note": metadataTarget},
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}},
	}); err != nil {
		t.Fatalf("guard scanned a non-destination param: %v", err)
	}
}

// Existing base_url protection must survive the refactor.
func TestGroupCreateParamsBaseURLMetadataStillRefused(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	before := len(h.fake.Recorded())
	_, err := h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "base-url-metadata", ChannelID: "openai", ConnectionType: "api_key",
		Params: map[string]any{"base_url": metadataTarget},
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}},
	})
	if code := codeOf(err); code != "TARGET_METADATA" {
		t.Fatalf("code = %s (%v), want TARGET_METADATA", code, err)
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("denied base_url wrote upstream: %v", writes)
	}
}

// --- D2: group_create accepts name, confirm_name stays an alias --------------

func TestGroupCreateStepAcceptsNameAtPreviewAndApply(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	step := ChangeStep{Op: "group_create", Name: ptr("plan-name-only"),
		ChannelID: "openai", ConnectionType: "api_key", Models: []any{}}
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{Summary: "name only", Steps: []ChangeStep{step}})
	if err != nil {
		t.Fatalf("preview with name refused: %v", err)
	}
	if len(plan.Steps) != 1 || plan.Steps[0].Target != "group:new:plan-name-only" {
		t.Fatalf("plan target = %+v", plan.Steps)
	}
	if _, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if _, ok := groupByName(h, "plan-name-only"); !ok {
		t.Fatal("group was not created under the supplied name")
	}
}

func TestGroupCreateStepKeepsConfirmNameAlias(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	step := ChangeStep{Op: "group_create", ConfirmName: "plan-confirm-only",
		ChannelID: "openai", ConnectionType: "api_key", Models: []any{}}
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{Summary: "legacy confirm_name", Steps: []ChangeStep{step}})
	if err != nil {
		t.Fatalf("legacy confirm_name preview refused: %v", err)
	}
	if plan.Steps[0].Target != "group:new:plan-confirm-only" {
		t.Fatalf("plan target = %+v", plan.Steps)
	}
	if _, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if _, ok := groupByName(h, "plan-confirm-only"); !ok {
		t.Fatal("legacy confirm_name did not create the group")
	}
}

func TestGroupCreateStepRejectsContradictoryNames(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	step := ChangeStep{Op: "group_create", Name: ptr("name-a"), ConfirmName: "name-b",
		ChannelID: "openai", ConnectionType: "api_key", Models: []any{}}
	_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{Summary: "contradictory", Steps: []ChangeStep{step}})
	if code := codeOf(err); code != "INVALID_STEP" {
		t.Fatalf("code = %s (%v), want INVALID_STEP", code, err)
	}
	for _, want := range []string{"name-a", "name-b"} {
		if !strings.Contains(AsToolError(err).Message, want) {
			t.Fatalf("refusal does not name %q: %s", want, AsToolError(err).Message)
		}
	}
	if files := planFiles(t, h.stateDir); len(files) != 0 {
		t.Fatalf("refused preview wrote plan files: %v", files)
	}

	// Equal values are not contradictory.
	same := step
	same.Name = ptr("same-name")
	same.ConfirmName = "same-name"
	if _, err := h.api.changePreview(h.ctx(), ChangePreviewIn{Summary: "same", Steps: []ChangeStep{same}}); err != nil {
		t.Fatalf("equal name and confirm_name refused: %v", err)
	}
}

func TestClonePlanStillAppliesAfterGroupCreateNameFix(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	preview, err := h.api.groupClonePreview(h.ctx(), ClonePreviewIn{GroupID: 1, NewName: "clone-of-alpha"})
	if err != nil {
		t.Fatalf("clone preview: %v", err)
	}
	if preview.PlanID == "" {
		t.Fatal("clone preview returned no plan")
	}
	if _, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: preview.PlanID}); err != nil {
		t.Fatalf("clone apply: %v", err)
	}
	if _, ok := groupByName(h, "clone-of-alpha"); !ok {
		t.Fatal("clone plan did not create the group")
	}
}

// --- D3: no route inspect without a log access key --------------------------

func TestRequestDiagnoseWithoutAccessKeySkipsRouteInspect(t *testing.T) {
	for _, requestID := range []string{"req-1", "req-zero-key"} {
		t.Run(requestID, func(t *testing.T) {
			h := newHarness(t, config.RoleObserver, false)
			before := len(h.fake.Recorded())
			out, err := h.api.requestDiagnose(h.ctx(), DiagnoseIn{RequestID: requestID, CheckRoute: true})
			if err != nil {
				t.Fatalf("diagnose: %v", err)
			}
			if out.Route != nil {
				t.Fatalf("route snapshot returned without a usable access key: %+v", out.Route)
			}
			if n := countRequests(h, before, "POST", "/api/route/inspect"); n != 0 {
				t.Fatalf("route/inspect was called %d time(s) without a usable access_key_id", n)
			}
			if !hasWarning(out.Warnings, "no usable access_key_id") {
				t.Fatalf("warning does not state the missing input: %v", out.Warnings)
			}
			if !hasFact(out.Facts, "route inspection is unavailable") {
				t.Fatalf("missing access_key_id is not reported as a fact: %+v", out.Facts)
			}
		})
	}
}

func TestRequestDiagnoseWithAccessKeyStillInspectsRoute(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	before := len(h.fake.Recorded())
	out, err := h.api.requestDiagnose(h.ctx(), DiagnoseIn{RequestID: "req-keyed", CheckRoute: true})
	if err != nil {
		t.Fatalf("diagnose: %v", err)
	}
	if n := countRequests(h, before, "POST", "/api/route/inspect"); n != 1 {
		t.Fatalf("route/inspect calls = %d, want 1", n)
	}
	if out.Route == nil {
		t.Fatal("route snapshot missing for a keyed log record")
	}
	if hasWarning(out.Warnings, "route/inspect was not called") {
		t.Fatalf("keyed record produced the missing-key warning: %v", out.Warnings)
	}
}

// --- D4: usage_report.format renders in-band --------------------------------

func TestUsageReportMarkdownTextWithoutPersist(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	persist := false
	out, err := h.api.usageReport(h.ctx(), UsageReportIn{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000, Format: "markdown", Persist: &persist,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Artifact != nil {
		t.Fatalf("persist=false wrote an artifact: %+v", out.Artifact)
	}
	if out.Report == nil {
		t.Fatal("structured report missing")
	}
	for _, want := range []string{"# GPT Load usage report", "| Metric | Value |", "| Requests |"} {
		if !strings.Contains(out.ReportText, want) {
			t.Fatalf("report_text is missing %q:\n%s", want, out.ReportText)
		}
	}
}

func TestUsageReportMarkdownTextMatchesArtifact(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	out, err := h.api.usageReport(h.ctx(), UsageReportIn{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000, Format: "markdown",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Artifact == nil {
		t.Fatal("persist default did not write an artifact")
	}
	_, payload, err := h.api.Artifacts.Get(out.Artifact.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.ReportText != string(payload) {
		t.Fatal("report_text and the artifact payload differ")
	}
}

func TestUsageReportCSVTextWithoutPersist(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	persist := false
	out, err := h.api.usageReport(h.ctx(), UsageReportIn{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000, Format: "csv", Persist: &persist,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.ReportText, "instance,generated_at,from_ms,to_ms,metric,value\n") {
		t.Fatalf("csv report_text has no header row:\n%s", out.ReportText)
	}
	if !strings.Contains(out.ReportText, "\ntest,") && !strings.Contains(out.ReportText, ",test,") {
		t.Fatalf("csv report_text has no data row:\n%s", out.ReportText)
	}
	if out.Report == nil {
		t.Fatal("structured report missing")
	}
}

func TestUsageReportJSONTextIsTheStructuredReport(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	persist := false
	out, err := h.api.usageReport(h.ctx(), UsageReportIn{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000, Format: "json", Persist: &persist,
	})
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out.ReportText), &doc); err != nil {
		t.Fatalf("json report_text is not JSON: %v", err)
	}
	for _, key := range []string{"instance", "generated_at", "interval_utc", "usage"} {
		if _, ok := doc[key]; !ok {
			t.Fatalf("json report_text is missing %q", key)
		}
	}
}

func countRequests(h *harness, from int, method, path string) int {
	n := 0
	for _, r := range h.fake.Recorded()[from:] {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

func hasWarning(warnings []string, substr string) bool {
	for _, w := range warnings {
		if strings.Contains(w, substr) {
			return true
		}
	}
	return false
}

func hasFact(facts []Fact, substr string) bool {
	for _, f := range facts {
		if strings.Contains(f.Fact, substr) {
			return true
		}
	}
	return false
}

package tools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
)

func TestStagedAuthorizationFlow(t *testing.T) {
	h := newHarness(t, config.RoleSecretOperator, false)
	begin, err := h.api.authBegin(h.ctx(), AuthBeginIn{ChannelID: "openai"})
	if err != nil {
		t.Fatal(err)
	}
	var summary struct {
		StageID        string `json:"stage_id"`
		Status         string `json:"status"`
		NextPollAtMS   int64  `json:"next_poll_at_ms"`
		VerificationUR string `json:"verification_uri"`
	}
	if err := json.Unmarshal(begin.RawData(), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.StageID == "" || summary.NextPollAtMS == 0 {
		t.Fatalf("stage summary incomplete: %s", begin.RawData())
	}
	if !strings.Contains(string(begin.RawData()), "user_code") {
		t.Fatal("the human-facing user code must be returned")
	}
	if begin.Artifact == nil {
		t.Fatal("raw stage material must be stored in an artifact")
	}

	// Polling earlier than next_poll_at_ms is refused locally.
	_, err = h.api.stageDevicePoll(h.ctx(), StageGetIn{StageID: summary.StageID})
	mustCode(t, err, "POLL_TOO_EARLY")
	if h.fake.RequestCount("POST", "/api/credential-stages/"+summary.StageID+"/device-poll") != 0 {
		t.Fatal("a throttled poll must not reach upstream")
	}

	// OAuth completion never echoes the callback URL.
	done, err := h.api.stageOAuthComplete(h.ctx(), StageOAuthCompleteIn{
		StageID: summary.StageID, CallbackURL: "https://provider.example.test/cb?code=one-time-code&state=xyz",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(done.RawData()), "one-time-code") || strings.Contains(string(done.RawData()), "state=xyz") {
		t.Fatalf("callback material leaked: %s", done.RawData())
	}
	if done.Artifact == nil {
		t.Fatal("oauth completion must be archived")
	}

	if _, err := h.api.stageCancel(h.ctx(), StageGetIn{StageID: summary.StageID}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.api.stageGet(h.ctx(), StageGetIn{StageID: "../etc"}); err == nil {
		t.Fatal("unsafe stage ids must be refused")
	}
}

func TestDoctorReportsChecks(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	out, err := h.api.doctor(h.ctx(), InstanceIn{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Checks) < 5 {
		t.Fatalf("doctor returned too few checks: %+v", out.Checks)
	}
	seen := map[string]string{}
	for _, c := range out.Checks {
		seen[c.Name] = c.Status
		if c.Status == "" || c.Detail == "" {
			t.Fatalf("check %q has no status/detail", c.Name)
		}
	}
	if seen["instance[test].process"] != "ok" || seen["instance[test].auth"] != "ok" {
		t.Fatalf("unexpected doctor checks: %+v", seen)
	}
	if out.Verdict == "" {
		t.Fatal("doctor must state a verdict")
	}
}

func TestPriceDecimalValidation(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	for _, bad := range []string{"1e-6", "0.000001abc", "", "1,5"} {
		patch := PricePatch{Input: ptr(bad)}
		if _, err := h.api.modelPriceUpdate(h.ctx(), ModelPriceUpdateIn{PriceID: 20, Price: patch}); err == nil {
			t.Fatalf("price %q must be rejected", bad)
		}
	}
	out, err := h.api.modelPriceUpdate(h.ctx(), ModelPriceUpdateIn{PriceID: 20, Price: PricePatch{Input: ptr("0.000003")}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Readback == nil {
		t.Fatal("price update must read back")
	}
	if h.fake.Prices[20].Input != "0.000003" {
		t.Fatalf("price not written: %s", h.fake.Prices[20].Input)
	}
}

func TestProxyRevealArtifactAndImpact(t *testing.T) {
	h := newHarness(t, config.RoleSecretOperator, false)
	env, err := h.api.proxyReveal(h.ctx(), ProxyIDIn{ProxyID: 30})
	if err != nil {
		t.Fatal(err)
	}
	if env.Artifact == nil || env.Data == nil {
		t.Fatal("proxy reveal must return metadata only")
	}
	if strings.Contains(string(env.RawData()), "pass@") {
		t.Fatal("proxy credentials leaked into the tool envelope")
	}
	impact, err := h.api.proxyImpact(h.ctx(), ProxyImpactIn{IDs: []uint64{30}})
	if err != nil {
		t.Fatal(err)
	}
	if impact.Provenance != "native_api+static_analysis" {
		t.Fatalf("impact provenance %q", impact.Provenance)
	}
	if _, err := h.api.proxyBatch(h.ctx(), ProxyBatchIn{Action: "delete", IDs: []uint64{30}}); err == nil {
		t.Fatal("proxy delete without confirm_delete must be refused")
	}
}

func TestAuditLogAfterRun(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "enable", Steps: []ChangeStep{{Op: "group_settings_update", GroupID: 1, Enabled: ptr(true)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID}); err != nil {
		t.Fatal(err)
	}
	out, err := h.api.auditLog(h.ctx(), AuditLogIn{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Entries) == 0 {
		t.Fatal("journal must contain the applied step")
	}
	found := false
	for _, e := range out.Entries {
		if e.Operation == "group_settings_update" && e.Status == "applied" {
			found = true
		}
	}
	if !found {
		t.Fatalf("applied step missing from the journal: %+v", out.Entries)
	}
	if strings.Contains(jsonString(t, out), "fixture-credential") {
		t.Fatal("journal must not contain secret material")
	}
}

func TestRouteMatrixBounded(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.api.Config.Limits.MaxProbePerCall = 2
	_, err := h.api.routeMatrix(h.ctx(), RouteMatrixIn{Protocol: "openai-completions", Models: []string{"a", "b", "c"}, AccessKeyIDs: []uint64{10}})
	mustCode(t, err, "LIMIT_EXCEEDED")
	out, err := h.api.routeMatrix(h.ctx(), RouteMatrixIn{Protocol: "openai-completions", Models: []string{"gpt-x", "missing-model"}, AccessKeyIDs: []uint64{10}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Rows) != 2 {
		t.Fatalf("expected two rows, got %d", len(out.Rows))
	}
	if len(out.Revisions) != 1 {
		t.Fatalf("single snapshot expected, got revisions %v", out.Revisions)
	}
	if out.Rows[1].Routable {
		t.Fatal("missing-model must not be routable")
	}
}

func TestUsageReportArtifact(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	out, err := h.api.usageReport(h.ctx(), UsageReportIn{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000, Format: "markdown",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Artifact == nil || out.Artifact.Kind != "report" {
		t.Fatalf("report artifact missing: %+v", out.Artifact)
	}
	meta, payload, err := h.api.Artifacts.Get(out.Artifact.ID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.ContentType != "text/markdown" {
		t.Fatalf("content type %q", meta.ContentType)
	}
	if !strings.Contains(string(payload), "# GPT Load usage report") {
		t.Fatal("report payload is not markdown")
	}
	if _, err := h.api.usageReport(h.ctx(), UsageReportIn{FromMS: 1, ToMS: 2, Format: "pdf"}); err == nil {
		t.Fatal("unsupported report format must be refused")
	}
}

func TestMigrationPreviewAndApply(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	mirror := h.withSecondInstance(t)

	preview, err := h.api.migrationPreview(h.ctx(), MigrationPreviewIn{
		SourceInstanceID: "test", TargetInstanceID: "mirror", NamePrefix: "mirror-",
	})
	if err != nil {
		t.Fatal(err)
	}
	if preview.PlanID == "" {
		t.Fatalf("migration must produce a plan: %+v", preview)
	}
	if len(preview.Items) != 2 {
		t.Fatalf("expected two source groups, got %+v", preview.Items)
	}
	for _, item := range preview.Items {
		if item.Action != "create" {
			t.Fatalf("unexpected migration action %+v", item)
		}
	}

	applied, err := h.api.migrationApply(h.ctx(), MigrationApplyIn{PlanID: preview.PlanID})
	if err != nil {
		t.Fatal(err)
	}
	if applied.Status != "applied" {
		t.Fatalf("migration apply status %q (%+v)", applied.Status, applied.Steps)
	}
	names := map[string]bool{}
	for _, g := range mirror.Groups {
		names[g.Name] = true
		if strings.HasPrefix(g.Name, "mirror-") && len(g.Credentials) != 0 {
			t.Fatalf("credentials must not be migrated: %+v", g.Credentials)
		}
	}
	if !names["mirror-alpha"] || !names["mirror-beta"] {
		t.Fatalf("migrated groups missing on the target: %v", names)
	}

	// A second preview sees the names already present and skips them.
	again, err := h.api.migrationPreview(h.ctx(), MigrationPreviewIn{SourceInstanceID: "test", TargetInstanceID: "mirror", NamePrefix: "mirror-"})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range again.Items {
		if item.Action != "skip" {
			t.Fatalf("expected skips on the second run, got %+v", item)
		}
	}
}

package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/contracts"
	"github.com/torch817/mcp-gpt-load/internal/journal"
)

func TestUnknownVersionBlocksWritesButNotReads(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	h.fake.Version = "9.9.9"
	_, err := h.api.groupsList(h.ctx(), GroupsListIn{})
	if err != nil {
		t.Fatalf("reads must stay available on an unknown version: %v", err)
	}
	_, err = h.api.groupCreate(h.ctx(), GroupCreateIn{Name: "x", ChannelID: "openai", ConnectionType: "api_key",
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}}})
	mustCode(t, err, "UPSTREAM_VERSION_UNVERIFIED")
}

func TestObserverCannotWrite(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	_, err := h.api.groupCreate(h.ctx(), GroupCreateIn{Name: "x", ChannelID: "openai", ConnectionType: "api_key",
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}}})
	mustCode(t, err, "ROLE_DENIED")
	_, err = h.api.credentialTest(h.ctx(), CredentialTestIn{GroupID: 1, CredentialID: 1})
	mustCode(t, err, "ROLE_DENIED")
}

func TestProbeTargetPolicyBlocksMetadata(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	_, err := h.api.proxyTest(h.ctx(), ProxyTestIn{ProxyID: 30, URL: "http://169.254.169.254/latest/meta-data"})
	mustCode(t, err, "TARGET_METADATA")
	if h.fake.RequestCount("POST", "/api/proxies/30/test") != 0 {
		t.Fatal("a denied probe must not reach upstream")
	}
}

func TestSettingsUnknownKeyRejected(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, false)
	_, err := h.api.settingsUpdate(h.ctx(), SettingsUpdateIn{
		Settings: map[string]any{"not_a_real_setting": 1},
	})
	mustCode(t, err, "UNKNOWN_SETTING")
	out := mustOK(t)(h.api.settingsUpdate(h.ctx(), SettingsUpdateIn{
		Settings: map[string]any{"retry_count": 5},
	}))
	if out.Readback == nil {
		t.Fatal("settings update must include a readback")
	}
}

func TestChangePlanRequiresApprovalThenApplies(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "disable alpha", Steps: []ChangeStep{{Op: "group_settings_update", GroupID: 1, Enabled: ptr(false)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.PlanID == "" || plan.Reversible != true {
		t.Fatalf("unexpected plan %+v", plan)
	}
	_, err = h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	mustCode(t, err, "APPROVAL_REQUIRED")

	stored, err := h.api.Journal.LoadPlan(plan.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	stored.Approval = &journal.Approval{Actor: "tester@host", Method: "local-cli"}
	if err := h.api.Journal.SavePlan(stored); err != nil {
		t.Fatal(err)
	}
	applied, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatal(err)
	}
	if applied.Status != "applied" || len(applied.Steps) != 1 || applied.Steps[0].Status != "applied" {
		t.Fatalf("unexpected apply result %+v", applied)
	}
	if h.fake.Groups[1].Enabled {
		t.Fatal("the plan did not disable the group")
	}

	// A second apply must be refused rather than replaying the mutation.
	_, err = h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	mustCode(t, err, "PLAN_ALREADY_STARTED")
}

func TestChangeApplyUnknownAfterDroppedResponse(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "rename", Steps: []ChangeStep{{Op: "group_settings_update", GroupID: 1, Name: ptr("alpha-renamed")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.fake.DropOnce["PUT /api/groups/1/settings"] = true
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "partial_unknown" {
		t.Fatalf("a dropped response must be unknown, got %q (%+v)", out.Status, out.Steps)
	}
	if out.Steps[0].Status != "unknown" {
		t.Fatalf("step status %q", out.Steps[0].Status)
	}
	rec, err := h.api.operationReconcile(h.ctx(), ReconcileIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Verdict != "needs_review" {
		t.Fatalf("reconcile verdict %q", rec.Verdict)
	}
	if len(rec.Steps) != 1 || rec.Steps[0].Verdict == "verified" {
		t.Fatalf("unknown step must not be verified: %+v", rec.Steps)
	}
}

func TestChangePreviewRefusesSecretBearingOps(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "import", Steps: []ChangeStep{{Op: "credentials_import", GroupID: 1}},
	})
	mustCode(t, err, "INVALID_STEP")
}

func TestChangePlanExpiry(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "x", ExpiresMinutes: 1, Steps: []ChangeStep{{Op: "group_settings_update", GroupID: 1, Enabled: ptr(true)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := h.api.Journal.LoadPlan(plan.PlanID)
	stored.ExpiresAt = stored.ExpiresAt.Add(-2 * time.Hour)
	if err := h.api.Journal.SavePlan(stored); err != nil {
		t.Fatal(err)
	}
	_, err = h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	mustCode(t, err, "PLAN_EXPIRED")
}

func TestCredentialDeleteReconcile(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "delete credential", Steps: []ChangeStep{{Op: "credential_delete", GroupID: 1, CredentialID: 2, ConfirmMask: "sk-b****2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Reversible {
		t.Fatal("credential delete must mark the plan irreversible")
	}
	applied, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatal(err)
	}
	if applied.Status != "applied" {
		t.Fatalf("apply status %q (%+v)", applied.Status, applied.Steps)
	}
	rec, err := h.api.operationReconcile(h.ctx(), ReconcileIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Verdict != "verified" || rec.Steps[0].Observed != "credential_absent" {
		t.Fatalf("unexpected reconcile %+v", rec)
	}
}

func TestGroupClonePreviewExcludesCredentials(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	out, err := h.api.groupClonePreview(h.ctx(), ClonePreviewIn{GroupID: 1, NewName: "alpha-copy", IncludeCredentials: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.PlanID == "" {
		t.Fatal("clone preview must create a plan")
	}
	plan, err := h.api.Journal.LoadPlan(out.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	body := string(plan.Steps[0].Body)
	if strings.Contains(body, "sk-alpha-secret") {
		t.Fatal("clone plan contains credential secrets")
	}
	if !strings.Contains(body, "alpha-copy") {
		t.Fatalf("clone plan does not target the new name: %s", body)
	}
	found := false
	for _, w := range out.Warnings {
		if strings.Contains(w, "never clones secrets") {
			found = true
		}
	}
	if !found {
		t.Fatal("include_credentials must be explicitly refused in the warnings")
	}
}

func TestConfigExportAndDiff(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	out, err := h.api.configExport(h.ctx(), ConfigExportIn{IncludeGroupDetails: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Artifact == nil {
		t.Fatal("export must produce a snapshot artifact")
	}
	if out.Counts["groups"] != 2 {
		t.Fatalf("unexpected counts %+v", out.Counts)
	}
	diff, err := h.api.configDiff(h.ctx(), SnapshotQueryIn{ArtifactID: out.Artifact.ID, InstanceID: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, section := range diff.Diff {
		if section.Section == "groups" && (len(section.Added) > 0 || len(section.Removed) > 0) {
			t.Fatalf("self-diff should not add/remove groups: %+v", section)
		}
	}
	// Mutate the live instance, then the same diff must report a change.
	h.fake.Groups[1].Name = "alpha-changed"
	diff2, err := h.api.configDiff(h.ctx(), SnapshotQueryIn{ArtifactID: out.Artifact.ID, InstanceID: "test"})
	if err != nil {
		t.Fatal(err)
	}
	changed := false
	for _, section := range diff2.Diff {
		if section.Section == "groups" && len(section.Added)+len(section.Removed) > 0 {
			changed = true
		}
	}
	if !changed {
		t.Fatal("a renamed group must show up as a diff")
	}
}

func TestRegisteredToolsMatchRegistry(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	names := Register(server, h.api)
	want := contracts.Tools()
	if len(names) != len(want) {
		t.Fatalf("registered %d tools, registry promises %d", len(names), len(want))
	}
	seen := map[string]bool{}
	for _, n := range names {
		seen[n] = true
	}
	for _, w := range want {
		if !seen[w] {
			t.Errorf("registry promises tool %s but it is not registered", w)
		}
	}
	for _, n := range names {
		if !strings.HasPrefix(n, "gptload_") {
			t.Errorf("tool %q lacks the gptload_ prefix", n)
		}
	}
}

func TestArtifactToolsNeverReturnContent(t *testing.T) {
	h := newHarness(t, config.RoleSecretOperator, false)
	env := mustOK(t)(h.api.credentialReveal(h.ctx(), SecretCredentialIn{GroupID: 1, CredentialID: 1}))
	list, err := h.api.artifactsList(h.ctx(), ArtifactsListIn{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("expected one artifact, got %d", len(list.Items))
	}
	meta, err := h.api.artifactMetadata(h.ctx(), ArtifactIDIn{ArtifactID: env.Artifact.ID})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(jsonString(t, meta), "sk-alpha-secret") {
		t.Fatal("metadata leaked the payload")
	}
}

func TestQuotaHistoryWindowLimit(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	_, err := h.api.credentialQuotaHistory(h.ctx(), QuotaHistoryIn{
		GroupID: 1, CredentialID: 1, FromMS: 1, ToMS: 40 * 24 * 3600 * 1000,
	})
	mustCode(t, err, "LIMIT_EXCEEDED")
}

func TestStdioContextCancellationIsNotSuccess(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := h.api.groupsList(ctx, GroupsListIn{})
	if err == nil {
		t.Fatal("a cancelled request must fail")
	}
	if AsToolError(err).Code != "CANCELLED" && AsToolError(err).Code != "UPSTREAM_UNAVAILABLE" {
		t.Fatalf("unexpected cancellation code %s", AsToolError(err).Code)
	}
}

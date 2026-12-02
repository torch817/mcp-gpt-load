package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/artifacts"
	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/fakeapi"
	"github.com/torch817/mcp-gpt-load/internal/instances"
	"github.com/torch817/mcp-gpt-load/internal/journal"
	"github.com/torch817/mcp-gpt-load/internal/policy"
)

const fakeKeyEnv = "GPTLOAD_FAKE_AUTH_KEY"

type harness struct {
	api      *API
	fake     *fakeapi.Server
	artRoot  string
	stateDir string
}

func newHarness(t *testing.T, role config.Role, allowUnapproved bool) *harness {
	return newHarnessWithJournal(t, role, allowUnapproved, nil)
}

func newHarnessWithJournal(t *testing.T, role config.Role, allowUnapproved bool, mutateJournal func(*journal.Options)) *harness {
	t.Helper()
	fake := fakeapi.New().Seed()
	t.Cleanup(fake.Close)
	t.Setenv(fakeKeyEnv, fake.AuthKey)

	stateDir := t.TempDir()
	artRoot := filepath.Join(stateDir, "artifacts")
	cfg := config.Default()
	cfg.Instances = []config.InstanceConfig{{
		ID: "test", BaseURL: fake.URL, AuthKeyEnv: fakeKeyEnv, AllowInsecureHTTP: true,
	}}
	cfg.Policy = config.PolicyConfig{
		Role: role, AllowUnapprovedApply: allowUnapproved,
		AllowedProbeTargets: []string{"127.0.0.1", "10.0.0.0/8"},
	}
	cfg.StateDir = stateDir
	cfg.Artifacts.Root = artRoot
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	inst, err := instances.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pol, err := policy.New(cfg.Policy)
	if err != nil {
		t.Fatal(err)
	}
	store, err := artifacts.New(artifacts.Options{Root: artRoot, TTL: 3600_000_000_000, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	jopts := journal.Options{Dir: stateDir}
	if mutateJournal != nil {
		mutateJournal(&jopts)
	}
	jr, err := journal.OpenWithOptions(jopts)
	if err != nil {
		t.Fatal(err)
	}
	api := New(Options{Config: cfg, Instances: inst, Policy: pol, Artifacts: store, Journal: jr, Version: "test"})
	return &harness{api: api, fake: fake, artRoot: artRoot, stateDir: stateDir}
}

// withSecondInstance adds a second fake target ("mirror") to the harness so
// multi-instance flows (migration) can be exercised.
func (h *harness) withSecondInstance(t *testing.T) *fakeapi.Server {
	t.Helper()
	second := fakeapi.New().Seed()
	t.Cleanup(second.Close)
	t.Setenv("GPTLOAD_FAKE_KEY_2", second.AuthKey)
	h.api.Config.Instances = append(h.api.Config.Instances, config.InstanceConfig{
		ID: "mirror", BaseURL: second.URL, AuthKeyEnv: "GPTLOAD_FAKE_KEY_2", AllowInsecureHTTP: true,
	})
	// Rebuild the manager with both instances; the original client keeps working.
	merged, err := instances.New(h.api.Config)
	if err != nil {
		t.Fatal(err)
	}
	h.api.Instances = merged
	return second
}

func (h *harness) ctx() context.Context { return context.Background() }

// mustOK is curried so a two-value call can be passed as the whole argument
// list: mustOK(t)(h.api.groupsList(...)).
func mustOK(t *testing.T) func(Envelope, error) Envelope {
	return func(env Envelope, err error) Envelope {
		t.Helper()
		if err != nil {
			te := AsToolError(err)
			t.Fatalf("unexpected error %s: %s", te.Code, te.Message)
		}
		return env
	}
}

func mustCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %s, got success", want)
	}
	te := AsToolError(err)
	if te.Code != want {
		t.Fatalf("expected %s, got %s (%s)", want, te.Code, te.Message)
	}
}

func jsonString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestServerInfoAndCapabilities(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, false)
	info, err := h.api.serverInfo(h.ctx(), InstanceIn{})
	if err != nil {
		t.Fatal(err)
	}
	if info.RouteCount != 93 || info.Release != "2.0.0-rc.67" {
		t.Fatalf("unexpected info %+v", info)
	}
	if len(info.Instances) != 1 || info.Instances[0].VersionStatus != "supported" {
		t.Fatalf("instance report %+v", info.Instances)
	}
	if !info.Instances[0].Capabilities.Write {
		t.Fatal("admin against a supported version must be able to write")
	}
	caps, err := h.api.capabilities(h.ctx(), InstanceIn{})
	if err != nil {
		t.Fatal(err)
	}
	if caps.Capabilities.Secrets {
		t.Fatal("admin must not have secret capability")
	}
	if caps.ApprovalMode != "local-cli-approval" {
		t.Fatalf("approval mode = %q", caps.ApprovalMode)
	}
}

func TestGroupsListCreateAndReadback(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	env := mustOK(t)(h.api.groupsList(h.ctx(), GroupsListIn{}))
	if env.Pagination == nil || env.Pagination.TotalItems != 2 {
		t.Fatalf("pagination %+v", env.Pagination)
	}

	created := mustOK(t)(h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "gamma", ChannelID: "openai", ConnectionType: "api_key",
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}},
	}))
	if created.Key == "" {
		t.Fatal("create must report the idempotency key it used")
	}
	var createdData struct {
		GroupID uint64 `json:"group_id"`
	}
	if err := json.Unmarshal(created.RawData(), &createdData); err != nil || createdData.GroupID == 0 {
		t.Fatalf("create response %s", created.Data)
	}
	if created.Readback == nil {
		t.Fatal("create must read the group back")
	}

	// Replaying the same key with the same payload returns the same group.
	again := mustOK(t)(h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "gamma", ChannelID: "openai", ConnectionType: "api_key",
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}}, IdempotencyKey: created.Key,
	}))
	var replay struct {
		GroupID uint64 `json:"group_id"`
	}
	_ = json.Unmarshal(again.RawData(), &replay)
	if replay.GroupID != createdData.GroupID {
		t.Fatalf("idempotent replay created a different group: %d vs %d", replay.GroupID, createdData.GroupID)
	}

	// A different payload with the same key is a conflict.
	_, err := h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "delta", ChannelID: "openai", ConnectionType: "api_key",
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}}, IdempotencyKey: created.Key,
	})
	mustCode(t, err, "IDEMPOTENCY_KEY_REUSED")
}

func TestGroupsValidationRejectsIncompleteCreate(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	_, err := h.api.groupCreate(h.ctx(), GroupCreateIn{Name: "x"})
	mustCode(t, err, "INVALID_PARAMETER")
}

func TestGroupSettingsFingerprintPrecondition(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	env := mustOK(t)(h.api.groupSettingsGet(h.ctx(), GroupIn{GroupID: 1}))
	fp := env.Meta["fingerprint"]
	if fp == "" {
		t.Fatal("settings get must expose a fingerprint")
	}
	// A concurrent panel edit changes the settings document.
	h.fake.Groups[1].Priority = 99

	_, err := h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{
		GroupID: 1, Priority: ptr(int32(5)), ExpectedFingerprint: fp,
	})
	mustCode(t, err, "PRECONDITION_FAILED")

	// A fresh fingerprint accepts the write and reads it back.
	fresh := mustOK(t)(h.api.groupSettingsGet(h.ctx(), GroupIn{GroupID: 1}))
	out := mustOK(t)(h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{
		GroupID: 1, Priority: ptr(int32(7)), ExpectedFingerprint: fresh.Meta["fingerprint"],
	}))
	if out.Readback == nil {
		t.Fatal("settings update must include a readback")
	}
	if h.fake.Groups[1].Priority != 7 {
		t.Fatalf("priority not written: %d", h.fake.Groups[1].Priority)
	}
}

func TestGroupDeleteRequiresMatchingName(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, false)
	_, err := h.api.groupDelete(h.ctx(), GroupDeleteIn{GroupID: 2, ConfirmName: "wrong"})
	mustCode(t, err, "CONFIRMATION_MISMATCH")
	if _, ok := h.fake.Groups[2]; !ok {
		t.Fatal("refused delete must not remove the group")
	}
	mustOK(t)(h.api.groupDelete(h.ctx(), GroupDeleteIn{GroupID: 2, ConfirmName: "beta"}))
	if _, ok := h.fake.Groups[2]; ok {
		t.Fatal("group was not deleted")
	}
}

// TestGroupDeleteDeniesRoleBeforeConfirmationRead pins the F5 ordering: an
// operator must get ROLE_DENIED without the handler reading the group first.
// The supplied confirm_name is correct, so only the role gate can refuse it.
func TestGroupDeleteDeniesRoleBeforeConfirmationRead(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	before := len(h.fake.Recorded())
	_, err := h.api.groupDelete(h.ctx(), GroupDeleteIn{GroupID: 2, ConfirmName: "beta"})
	mustCode(t, err, "ROLE_DENIED")
	for _, r := range h.fake.Recorded()[before:] {
		if r.Method == "GET" && strings.HasPrefix(r.Path, "/api/groups/") {
			t.Fatalf("role-denied delete read upstream: %s %s", r.Method, r.Path)
		}
	}
	if len(h.fake.Recorded()) != before {
		t.Fatalf("role-denied delete made %d upstream request(s), want 0", len(h.fake.Recorded())-before)
	}
	if _, ok := h.fake.Groups[2]; !ok {
		t.Fatal("role-denied delete must not remove the group")
	}
}

func TestCredentialRevealGoesToArtifactOnly(t *testing.T) {
	h := newHarness(t, config.RoleSecretOperator, false)
	env := mustOK(t)(h.api.credentialReveal(h.ctx(), SecretCredentialIn{GroupID: 1, CredentialID: 1}))
	if env.Artifact == nil {
		t.Fatal("reveal must produce a secret artifact")
	}
	if len(env.RawData()) != 0 {
		t.Fatalf("reveal must not return the payload, got %s", env.Data)
	}
	if strings.Contains(jsonString(t, env), "sk-alpha-secret-1") {
		t.Fatal("the secret leaked into the tool envelope")
	}
	meta, payload, err := h.api.Artifacts.Get(env.Artifact.ID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Kind != artifacts.KindSecret {
		t.Fatalf("artifact kind %s", meta.Kind)
	}
	if !strings.Contains(string(payload), "sk-alpha-secret-1") {
		t.Fatalf("artifact does not contain the secret: %s", payload)
	}
}

func TestCredentialRevealDeniedForAdmin(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, false)
	_, err := h.api.credentialReveal(h.ctx(), SecretCredentialIn{GroupID: 1, CredentialID: 1})
	mustCode(t, err, "ROLE_DENIED")
}

func TestAccessKeyCreateHandsOffSecret(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	env := mustOK(t)(h.api.accessKeyCreate(h.ctx(), AccessKeyCreateIn{Name: "new-key"}))
	if env.Artifact == nil {
		t.Fatal("one-time key must be stored in an artifact")
	}
	if strings.Contains(jsonString(t, env), "ak-generated") {
		t.Fatal("the generated key leaked into the tool envelope")
	}
	if env.Meta["masked_key"] == "" {
		t.Fatal("the envelope must report a mask")
	}
	var data map[string]any
	_ = json.Unmarshal(env.RawData(), &data)
	if _, ok := data["key"]; ok {
		t.Fatal("the key field must be removed from the response")
	}
	_, payload, err := h.api.Artifacts.Get(env.Artifact.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), "ak-generated") {
		t.Fatal("artifact does not hold the key")
	}
}

func TestAccessKeyDeleteVerifiesMask(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, false)
	_, err := h.api.accessKeyDelete(h.ctx(), AccessKeyDeleteIn{ID: 10, ConfirmMask: "wrong"})
	mustCode(t, err, "CONFIRMATION_MISMATCH")
	mustOK(t)(h.api.accessKeyDelete(h.ctx(), AccessKeyDeleteIn{ID: 10, ConfirmMask: "ak-f***3456"}))
	if _, ok := h.fake.Keys[10]; ok {
		t.Fatal("access key was not deleted")
	}
}

func TestUsageSummaryExactCostAndDistributionTruth(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	out, err := h.api.usageSummary(h.ctx(), UsageFilters{FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000})
	if err != nil {
		t.Fatal(err)
	}
	if out.Usage.Summary.EstimatedCostNanoUSD != "123456789012345678901" {
		t.Fatalf("cost altered: %s", out.Usage.Summary.EstimatedCostNanoUSD)
	}
	if len(out.Health) == 0 {
		t.Fatal("data-quality notes must not be empty for a fixture with missing/unpriced usage")
	}
	found := false
	for _, d := range out.Distributions {
		if d.Dimension == "group" {
			found = true
			if !d.OtherPresent {
				t.Fatal("Other must be reported as present")
			}
			if d.ItemCount != 7 || !d.Truncated {
				t.Fatalf("expected 7 top items flagged truncated, got %+v", d)
			}
		}
	}
	if !found {
		t.Fatal("group distribution truth missing")
	}
}

func TestUsageCompareRejectsUnequalWindows(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	_, err := h.api.usageCompare(h.ctx(), UsageCompareIn{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000,
		PrevFromMS: 1_600_000_000_000, PrevToMS: 1_600_001_000_000,
	})
	mustCode(t, err, "INVALID_PARAMETER")
}

func TestUsageCompareDefaultWindow(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	out, err := h.api.usageCompare(h.ctx(), UsageCompareIn{FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000})
	if err != nil {
		t.Fatal(err)
	}
	if out.Previous.ToMS != out.Current.FromMS {
		t.Fatalf("default previous window must end at the current start: %+v", out.Previous)
	}
	if out.Comparison.Requests.Percent != "0.00" {
		t.Fatalf("identical fixture windows must compare to 0%%, got %s", out.Comparison.Requests.Percent)
	}
}

func TestRouteInspectTyped(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	out, err := h.api.routeInspect(h.ctx(), RouteInspectIn{Protocol: "openai-completions", ExternalModel: "gpt-x", AccessKeyID: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Routable || out.SnapshotRevision != 7 {
		t.Fatalf("unexpected route %+v", out)
	}
	if len(out.Groups) != 1 || len(out.Groups[0].Credentials) != 1 {
		t.Fatalf("nested groups/credentials not decoded: %+v", out.Groups)
	}
	if out.ObservedAtMS == 0 {
		t.Fatal("observed_at_ms must be preserved")
	}
}

func TestLogsNeverExposeRequestBody(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	list := mustOK(t)(h.api.logsList(h.ctx(), LogsListIn{}))
	if strings.Contains(string(list.RawData()), "do not leak me") {
		t.Fatalf("list leaked the request body: %s", list.Data)
	}
	one := mustOK(t)(h.api.logGet(h.ctx(), LogGetIn{RequestID: "req-1"}))
	if strings.Contains(string(one.RawData()), "do not leak me") {
		t.Fatalf("get leaked the request body: %s", one.Data)
	}
	if _, err := h.api.logGet(h.ctx(), LogGetIn{RequestID: "../etc/passwd"}); err == nil {
		t.Fatal("unsafe request id must be refused")
	}
}

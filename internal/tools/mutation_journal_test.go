package tools

// Unified mutation journal regressions. Direct mutations (JSON and multipart,
// including the secret/download carriers) append a durable intent before the
// request is sent, then exactly one terminal phase. Reads and readbacks are
// never journaled. The mutation id is returned to the caller so a read-only
// reconcile can find the record. Synthetic fakeapi only.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/fakeapi"
	"github.com/torch817/mcp-gpt-load/internal/journal"
)

func mutationIDFromEnv(t *testing.T, env Envelope) string {
	t.Helper()
	id := env.Meta["mutation_id"]
	if id == "" {
		t.Fatalf("successful mutation did not return meta.mutation_id: %+v", env.Meta)
	}
	return id
}

func mutationIDFromErr(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("expected a mutation error")
	}
	te := AsToolError(err)
	var details map[string]any
	if len(te.Details) > 0 {
		_ = json.Unmarshal(te.Details, &details)
	}
	id, _ := details["mutation_id"].(string)
	if id == "" {
		t.Fatalf("error %s did not carry mutation_id: %s", te.Code, te.Details)
	}
	return id
}

func entriesFor(t *testing.T, h *harness, mutationID string) []journal.Entry {
	t.Helper()
	entries, err := h.api.Journal.EntriesByMutation(mutationID, 0)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func countStatus(entries []journal.Entry) map[journal.Status]int {
	out := map[journal.Status]int{}
	for _, e := range entries {
		out[e.Status]++
	}
	return out
}

func journalBytes(t *testing.T, h *harness) string {
	t.Helper()
	out, err := h.api.Journal.Entries("", 0)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestDirectMutationWritesIntentBeforeSend(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	h.fake.DropTimes["POST /api/groups"] = 3
	_, err := h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "gamma", ChannelID: "openai", ConnectionType: "api_key",
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}},
	})
	id := mutationIDFromErr(t, err)
	entries := entriesFor(t, h, id)
	counts := countStatus(entries)
	if counts[journal.StatusIntent] != 1 || counts[journal.StatusUnknown] != 1 || counts[journal.StatusApplied] != 0 {
		t.Fatalf("phases = %v, want one intent + one unknown", counts)
	}
	intent, terminal := entries[0], entries[1]
	if intent.Status != journal.StatusIntent || terminal.Status != journal.StatusUnknown {
		t.Fatalf("order = %s,%s", intent.Status, terminal.Status)
	}
	if intent.Instance != "test" || intent.Tool != "gptload_group_create" || intent.Operation != "control.groups.create" {
		t.Fatalf("intent correlation = %+v", intent)
	}
	if !terminal.MayHaveApplied {
		t.Fatal("the unknown terminal phase must say the write may have applied")
	}
	if terminal.IdempotencyKey == "" {
		t.Fatal("the unknown terminal phase must report the key that was sent")
	}
	// The fake's receipt timestamp is real; the intent must already be durable.
	var receipt time.Time
	for _, r := range h.fake.Recorded() {
		if r.Method == "POST" && r.Path == "/api/groups" && (receipt.IsZero() || r.At.Before(receipt)) {
			receipt = r.At
		}
	}
	if receipt.IsZero() {
		t.Fatal("no create request was recorded")
	}
	if intent.At.After(receipt) {
		t.Fatalf("intent timestamp %s is after the upstream receipt %s", intent.At, receipt)
	}
	if strings.Contains(journalBytes(t, h), `"name":"gamma"`) {
		t.Fatal("the journal stored request-body content")
	}
}

func TestDirectMutationAppliedOutcome(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	env := mustOK(t)(h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{
		GroupID: 1, Name: ptr("alpha-renamed"),
	}))
	id := mutationIDFromEnv(t, env)
	entries := entriesFor(t, h, id)
	counts := countStatus(entries)
	if counts[journal.StatusIntent] != 1 || counts[journal.StatusApplied] != 1 || len(entries) != 2 {
		t.Fatalf("phases = %v (%d entries)", counts, len(entries))
	}
	applied := entries[1]
	if applied.ResultHash == "" {
		t.Fatal("applied entry has no result hash")
	}
	if applied.Target["group_id"] != "1" {
		t.Fatalf("sanitized target = %+v", applied.Target)
	}
	if strings.Contains(journalBytes(t, h), "alpha-renamed") {
		t.Fatal("the journal stored request-body content")
	}
}

func TestDefiniteRefusalWritesIntentAndFailed(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	h.fake.FailOnce["POST /groups"] = 403
	_, err := h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "gamma", ChannelID: "openai", ConnectionType: "api_key",
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}},
	})
	id := mutationIDFromErr(t, err)
	entries := entriesFor(t, h, id)
	counts := countStatus(entries)
	if counts[journal.StatusIntent] != 1 || counts[journal.StatusFailed] != 1 || len(entries) != 2 {
		t.Fatalf("phases = %v, want intent+failed", counts)
	}
	if entries[1].ErrorCode == "" {
		t.Fatal("failed entry has no error code")
	}
	if entries[1].MayHaveApplied {
		t.Fatal("a definite refusal must not be marked may_have_applied")
	}
	if n := h.fake.RequestCount("POST", "/api/groups"); n != 1 {
		t.Fatalf("definite refusal sent %d create requests, want 1", n)
	}
}

func TestJournalIntentFailureBlocksSend(t *testing.T) {
	h := newHarnessWithJournal(t, config.RoleOperator, false, func(o *journal.Options) {
		o.AppendHook = func(e journal.Entry) error {
			if e.Status == journal.StatusIntent {
				return errors.New("injected intent write failure")
			}
			return nil
		}
	})
	before := h.fake.RequestCount("POST", "/api/groups")
	_, err := h.api.groupCreate(h.ctx(), GroupCreateIn{
		Name: "gamma", ChannelID: "openai", ConnectionType: "api_key",
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}},
	})
	mustCode(t, err, "JOURNAL_WRITE_FAILED")
	if got := h.fake.RequestCount("POST", "/api/groups"); got != before {
		t.Fatalf("a mutation was sent after the intent append failed: %d -> %d", before, got)
	}
}

func TestPlanStepsAreNotDoubleJournaled(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	h.fake.Groups[3] = &fakeapi.Group{ID: 3, Name: "gamma", ChannelID: "openai", ConnectionType: "api_key",
		Priority: 1, PriceMultiplier: "1.0", Enabled: true, Credentials: map[uint64]*fakeapi.Credential{}}
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "three settings updates",
		Steps: []ChangeStep{
			{Op: "group_settings_update", GroupID: 1, Priority: ptr(int32(11))},
			{Op: "group_settings_update", GroupID: 2, Priority: ptr(int32(12))},
			{Op: "group_settings_update", GroupID: 3, Priority: ptr(int32(13))},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "applied" {
		t.Fatalf("apply status %q: %+v", out.Status, out.Steps)
	}
	entries, err := h.api.Journal.Entries(plan.PlanID, 0)
	if err != nil {
		t.Fatal(err)
	}
	stepEntries, planEntries := 0, 0
	perStep := map[int]int{}
	for _, e := range entries {
		if e.Operation == "plan.apply" {
			planEntries++
			continue
		}
		stepEntries++
		perStep[e.StepIndex]++
	}
	if stepEntries != 6 {
		t.Fatalf("step entries = %d, want 6 (2 per step, no duplicate logging)", stepEntries)
	}
	for step, n := range perStep {
		if n != 2 {
			t.Fatalf("step %d has %d entries, want 2", step, n)
		}
	}
	if planEntries != 2 {
		t.Fatalf("plan.apply entries = %d, want 2 (claim running + terminal summary)", planEntries)
	}
}

func TestRefusedPlanStepWritesOneFailedEntry(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "stale fingerprint", Steps: []ChangeStep{{Op: "group_settings_update", GroupID: 1, Enabled: ptr(false)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.fake.Groups[1].Priority = 99 // invalidate the recorded fingerprint
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "partial" || out.Steps[0].Status != "failed" {
		t.Fatalf("unexpected apply %+v", out)
	}
	entries, err := h.api.Journal.Entries(plan.PlanID, 0)
	if err != nil {
		t.Fatal(err)
	}
	stepEntries := 0
	for _, e := range entries {
		if e.Operation == "plan.apply" {
			continue
		}
		stepEntries++
		if e.Status != journal.StatusFailed || e.ErrorCode != "PRECONDITION_FAILED" {
			t.Fatalf("pre-send refusal entry = %+v", e)
		}
	}
	if stepEntries != 1 {
		t.Fatalf("pre-send refusal wrote %d step entries, want 1", stepEntries)
	}
}

func TestTerminalJournalFailureNeverReportsSuccess(t *testing.T) {
	h := newHarnessWithJournal(t, config.RoleOperator, false, func(o *journal.Options) {
		o.AppendHook = func(e journal.Entry) error {
			if e.MutationID != "" && e.Status != journal.StatusIntent {
				return errors.New("injected terminal write failure")
			}
			return nil
		}
	})
	_, err := h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{GroupID: 1, Priority: ptr(int32(21))})
	if err == nil {
		t.Fatal("a mutation whose terminal phase could not be recorded was reported as success")
	}
	id := mutationIDFromErr(t, err)
	te := AsToolError(err)
	var details map[string]any
	_ = json.Unmarshal(te.Details, &details)
	if details["may_have_applied"] != true {
		t.Fatalf("details must say the write may have applied: %s", te.Details)
	}
	entries := entriesFor(t, h, id)
	counts := countStatus(entries)
	if counts[journal.StatusIntent] != 1 || len(entries) != 1 {
		t.Fatalf("phases after terminal failure = %v, want only the intent", counts)
	}
	if got, ok := h.fake.GroupPriority(1); !ok || got != 21 {
		t.Fatalf("the upstream write did not land as expected: %d %v", got, ok)
	}
}

func TestStateChangingExternalSyncIsJournaled(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, false)
	env := mustOK(t)(h.api.modelPriceSync(h.ctx(), InstanceIn{}))
	id := mutationIDFromEnv(t, env)
	entries := entriesFor(t, h, id)
	counts := countStatus(entries)
	if counts[journal.StatusIntent] != 1 || counts[journal.StatusApplied] != 1 {
		t.Fatalf("model-prices.sync phases = %v, want intent+applied", counts)
	}
}

func TestReadAndReadbackAreNotJournaled(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	if _, err := h.api.groupsList(h.ctx(), GroupsListIn{}); err != nil {
		t.Fatal(err)
	}
	entries, err := h.api.Journal.Entries("", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a read was journaled: %+v", entries)
	}
	env := mustOK(t)(h.api.credentialUpdate(h.ctx(), CredentialUpdateIn{GroupID: 1, CredentialID: 1, Name: ptr("renamed")}))
	id := mutationIDFromEnv(t, env)
	entries = entriesFor(t, h, id)
	if len(entries) != 2 {
		t.Fatalf("credential update with readback wrote %d entries, want 2", len(entries))
	}
	for _, e := range entries {
		if e.Operation == "control.group-credentials.detail" {
			t.Fatal("the post-mutation readback was journaled as an attempt")
		}
	}
}

func TestSecretRevealJournalHasNoSecret(t *testing.T) {
	h := newHarness(t, config.RoleSecretOperator, false)
	env := mustOK(t)(h.api.credentialReveal(h.ctx(), SecretCredentialIn{GroupID: 1, CredentialID: 1}))
	id := mutationIDFromEnv(t, env)
	if env.Artifact == nil {
		t.Fatal("reveal produced no artifact")
	}
	entries := entriesFor(t, h, id)
	counts := countStatus(entries)
	if counts[journal.StatusIntent] != 1 || counts[journal.StatusApplied] != 1 {
		t.Fatalf("phases = %v", counts)
	}
	applied := entries[1]
	if applied.ArtifactID != env.Artifact.ID || applied.ResultHash != env.Artifact.SHA256 {
		t.Fatalf("journal must carry artifact id/hash, got artifact=%q hash=%q", applied.ArtifactID, applied.ResultHash)
	}
	if strings.Contains(journalBytes(t, h), "«redacted:sk-…»") {
		t.Fatal("the secret literal entered the journal")
	}
}

func TestSecretRevealFailureJournalHasNoSecret(t *testing.T) {
	h := newHarness(t, config.RoleSecretOperator, false)
	h.fake.FailOnce["POST /groups/1/credentials/1/reveal"] = 500
	_, err := h.api.credentialReveal(h.ctx(), SecretCredentialIn{GroupID: 1, CredentialID: 1})
	id := mutationIDFromErr(t, err)
	entries := entriesFor(t, h, id)
	if len(entries) != 2 || entries[1].Status != journal.StatusFailed || entries[1].ErrorCode == "" {
		t.Fatalf("reveal failure phases = %+v", entries)
	}
	if strings.Contains(journalBytes(t, h), "«redacted:sk-…»") || strings.Contains(AsToolError(err).Message, "«redacted") {
		t.Fatal("the secret literal entered the journal or the error message")
	}
}

func TestMultipartJournalStoresFileNamesAndHashesOnly(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	secret := "synthetic-secret-value-123"
	env := mustOK(t)(h.api.stageImport(h.ctx(), StageImportIn{ChannelID: "openai", Content: secret}))
	id := mutationIDFromEnv(t, env)
	entries := entriesFor(t, h, id)
	if len(entries) != 2 || entries[1].Status != journal.StatusApplied {
		t.Fatalf("multipart phases = %+v", entries)
	}
	files := entries[1].Files
	if len(files) != 1 || files[0].Name != "credentials.txt" || files[0].SHA256 == "" || files[0].Bytes != int64(len(secret)) {
		t.Fatalf("multipart file evidence = %+v", files)
	}
	if strings.Contains(journalBytes(t, h), secret) {
		t.Fatal("multipart file bytes entered the journal")
	}
}

func TestReconcileDirectMutation(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	env := mustOK(t)(h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{GroupID: 1, Priority: ptr(int32(31))}))
	id := mutationIDFromEnv(t, env)
	rec, err := h.api.operationReconcile(h.ctx(), ReconcileIn{MutationID: id})
	if err != nil {
		t.Fatal(err)
	}
	if rec.MutationID != id || rec.Verdict != "verified" || len(rec.Steps) != 1 || rec.Steps[0].Verdict != "verified" {
		t.Fatalf("direct reconcile = %+v", rec)
	}
	got, err := h.api.operationGet(h.ctx(), OperationGetIn{MutationID: id})
	if err != nil {
		t.Fatal(err)
	}
	if got.MutationID != id || len(got.Entries) < 2 {
		t.Fatalf("operation_get by mutation = %+v", got)
	}
	if _, err := h.api.operationGet(h.ctx(), OperationGetIn{}); err == nil {
		t.Fatal("operation_get with neither plan_id nor mutation_id must fail")
	}
	if _, err := h.api.operationGet(h.ctx(), OperationGetIn{PlanID: "0123456789abcdef", MutationID: id}); err == nil {
		t.Fatal("operation_get with both identifiers must fail")
	}
	// The read-only reconcile also closes the evidence for compaction.
	entries := entriesFor(t, h, id)
	closed := false
	for _, e := range entries {
		if e.Operation == "mutation.reconcile" && e.Status == journal.StatusReconciled {
			closed = true
		}
	}
	if !closed {
		t.Fatal("direct reconcile did not append a mutation.reconcile evidence entry")
	}
}

func TestReconcileDirectMutationWithoutRecipeIsUnknown(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	env := mustOK(t)(h.api.stageCancel(h.ctx(), StageGetIn{StageID: "stage-1"}))
	id := mutationIDFromEnv(t, env)
	rec, err := h.api.operationReconcile(h.ctx(), ReconcileIn{MutationID: id})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Verdict != "unknown" || rec.Steps[0].Verdict != "unknown" {
		t.Fatalf("reconcile without a recipe must be unknown: %+v", rec)
	}
	if len(rec.Notes) == 0 {
		t.Fatal("unknown reconcile needs an explicit note")
	}
}

// TestEnvelopeValidationFailureAfterUpstreamSuccessTracked pins the SDK
// behaviour: output validation runs after the handler, so the applied journal
// entry must already exist when validation rejects the response.
func TestEnvelopeValidationFailureAfterUpstreamSuccessTracked(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	ctx := context.Background()
	server := mcp.NewServer(&mcp.Implementation{Name: "validation-fault", Version: "test"}, nil)
	Register(server, h.api)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "test_bad_envelope",
		InputSchema: map[string]any{"type": "object"},
		OutputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"n": map[string]any{"type": "string"}},
			"required":   []any{"n"},
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, struct {
		N int `json:"n"`
	}, error) {
		if _, err := h.api.groupSettingsUpdate(ctx, GroupSettingsUpdateIn{GroupID: 1, Priority: ptr(int32(41))}); err != nil {
			return nil, struct {
				N int `json:"n"`
			}{}, err
		}
		return nil, struct {
			N int `json:"n"`
		}{N: 1}, nil
	})
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "test_bad_envelope", Arguments: map[string]any{}}); err == nil {
		t.Fatal("the deliberately invalid output schema was accepted")
	}
	if got, ok := h.fake.GroupPriority(1); !ok || got != 41 {
		t.Fatalf("the upstream mutation did not land: %d %v", got, ok)
	}
	entries, err := h.api.Journal.Entries("", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Status != journal.StatusIntent || entries[1].Status != journal.StatusApplied {
		t.Fatalf("validation failure must leave intent+applied: %+v", entries)
	}
}

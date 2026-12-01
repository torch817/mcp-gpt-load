package tools

// Regressions for R1: a group settings read that returns 200 with no data is
// normalised to `{}` by the client and was hashed as if it were a document, so
// preview recorded sha256("{}") and apply wrote blind. rc.67
// GroupSettingsResponse always emits channel_id, connection_type, name and
// enabled, so an absent-data document is an upstream anomaly, not a valid empty
// settings object. Synthetic fakeapi only.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/journal"
)

const emptyGroupSettingsBody = `{"code":0,"message":"ok","data":{}}`

// A real document may omit only optional members; it must still be usable.
const minimalGroupSettingsBody = `{"code":0,"message":"ok","data":{
	"channel_id":"openai","connection_type":"api_key","name":"alpha",
	"enabled":true,"priority":10,"params":{},"overrides":{},"proxy":{"configured_mode":"inherit"}}}`

func TestPreviewRefusesNoDataGroupSettings(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	h.fake.RawOnce["GET /groups/1/settings"] = emptyGroupSettingsBody
	before := len(h.fake.Recorded())

	_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "blind overwrite",
		Steps:   []ChangeStep{{Op: "group_settings_update", GroupID: 1, Priority: ptr(int32(5))}},
	})
	if err == nil {
		t.Fatal("preview recorded a fingerprint over an absent group settings document")
	}
	if code := codeOf(err); code != "PRECONDITION_READ_FAILED" {
		t.Fatalf("code = %s (%s), want PRECONDITION_READ_FAILED", code, err)
	}
	var details map[string]string
	_ = json.Unmarshal([]byte(AsToolError(err).Details), &details)
	if details["read_error"] != "PRECONDITION_UNAVAILABLE" {
		t.Fatalf("details = %s, want read_error=PRECONDITION_UNAVAILABLE", AsToolError(err).Details)
	}
	if files := planFiles(t, h.stateDir); len(files) != 0 {
		t.Fatalf("a refused preview wrote plan files: %v", files)
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("a refused preview wrote upstream: %v", writes)
	}
}

func TestApplyRefusesNoDataGroupSettings(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	h.fake.Groups[1].Priority = 99
	// A plan produced by the buggy preview carries this fingerprint.
	emptyFingerprint := documentFingerprint(json.RawMessage(`{}`))
	if emptyFingerprint == "" {
		t.Fatal("test setup: expected a hash for {}")
	}
	body, err := json.Marshal(ChangeStep{Op: "group_settings_update", GroupID: 1, Priority: ptr(int32(5))})
	if err != nil {
		t.Fatal(err)
	}
	plan := journal.Plan{
		ID: journal.NewID(), Instance: "test", CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(30 * time.Minute), Summary: "empty-document plan",
		Steps: []journal.PlanStep{{Index: 0, Op: "group_settings_update", Instance: "test",
			Target: "group:1", Body: body, ExpectedBefore: emptyFingerprint}},
	}
	if err := h.api.Journal.SavePlan(plan); err != nil {
		t.Fatalf("seed plan: %v", err)
	}
	h.fake.RawOnce["GET /groups/1/settings"] = emptyGroupSettingsBody
	before := len(h.fake.Recorded())

	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.ID})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if len(out.Steps) != 1 || out.Steps[0].ErrorCode != "PRECONDITION_READ_FAILED" {
		t.Fatalf("step = %+v, want PRECONDITION_READ_FAILED", out.Steps)
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("empty-document plan wrote upstream: %v", writes)
	}
	if got := h.fake.Groups[1].Priority; got != 99 {
		t.Fatalf("priority = %d, want the untouched 99", got)
	}
}

func TestGroupSettingsGetRefusesNoDataDocument(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	h.fake.RawOnce["GET /groups/1/settings"] = emptyGroupSettingsBody
	_, err := h.api.groupSettingsGet(h.ctx(), GroupIn{GroupID: 1})
	if err == nil {
		t.Fatal("settings get exposed a fingerprint for an absent document")
	}
	if code := codeOf(err); code != "RESPONSE_SHAPE" {
		t.Fatalf("code = %s (%s), want RESPONSE_SHAPE", code, err)
	}
}

func TestGroupSettingsUpdateRefusesNoDataDocumentWithFingerprint(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	h.fake.RawOnce["GET /groups/1/settings"] = emptyGroupSettingsBody
	before := len(h.fake.Recorded())
	_, err := h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{
		GroupID: 1, Priority: ptr(int32(5)),
		ExpectedFingerprint: documentFingerprint(json.RawMessage(`{}`)),
	})
	if err == nil {
		t.Fatal("an absent-document read satisfied expected_fingerprint")
	}
	if code := codeOf(err); code != "PRECONDITION_UNAVAILABLE" {
		t.Fatalf("code = %s (%s), want PRECONDITION_UNAVAILABLE", code, err)
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("refused update wrote upstream: %v", writes)
	}
}

// Control: a document that carries the fields rc.67 always emits is used
// normally, so the refusal is not a blanket ban on partial documents.
func TestMinimalRealGroupSettingsDocumentIsUsable(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	h.fake.RawOnce["GET /groups/1/settings"] = minimalGroupSettingsBody
	env, err := h.api.groupSettingsGet(h.ctx(), GroupIn{GroupID: 1})
	if err != nil {
		t.Fatalf("usable document refused: %v", err)
	}
	if env.Meta["fingerprint"] == "" {
		t.Fatal("usable document did not expose a fingerprint")
	}
	// The update re-reads the document to compare the fingerprint; serve the
	// same minimal document once more.
	h.fake.RawOnce["GET /groups/1/settings"] = minimalGroupSettingsBody
	out := mustOK(t)(h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{
		GroupID: 1, Priority: ptr(int32(7)), ExpectedFingerprint: env.Meta["fingerprint"],
	}))
	if out.Readback == nil {
		t.Fatal("valid settings update lost its readback")
	}
}

// The global settings source is the same class: `values` must be a JSON object,
// not null or a scalar, before it may be hashed.
func TestPreviewRefusesNullSettingsValues(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	h.fake.RawOnce["GET /settings"] = `{"code":0,"message":"ok","data":{"values":null}}`
	before := len(h.fake.Recorded())
	_, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "blind global write",
		Steps:   []ChangeStep{{Op: "settings_update", Settings: map[string]any{"retry_count": 3}}},
	})
	if err == nil {
		t.Fatal("preview hashed a null values document")
	}
	if code := codeOf(err); code != "PRECONDITION_READ_FAILED" {
		t.Fatalf("code = %s (%s), want PRECONDITION_READ_FAILED", code, err)
	}
	if files := planFiles(t, h.stateDir); len(files) != 0 {
		t.Fatalf("refused preview wrote plan files: %v", files)
	}
	if writes := mutatingRequests(h, before); len(writes) != 0 {
		t.Fatalf("refused preview wrote upstream: %v", writes)
	}
}

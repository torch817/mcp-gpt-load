package tools

// The change-set path classifies an ambiguous step as unknown and reports the
// key it used, so a manual replay is possible. The reported-key assertion needs
// the StepResult field added with the fix; synthetic fakeapi only.

import (
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
)

// The change-set path must classify the same error as unknown, keep the plan
// non-applied, and report the step key so a manual replay is possible.
func TestChangeSetAmbiguousStepIsUnknownWithKey(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "create despite lost response",
		Steps: []ChangeStep{{Op: "group_create", ConfirmName: "delta", ChannelID: "openai",
			ConnectionType: "api_key", Models: []any{}}},
	})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	_ = plan
	stored, err := h.api.Journal.LoadPlan(plan.PlanID)
	if err != nil {
		t.Fatalf("load plan: %v", err)
	}
	// The preview stores the plan; make the applied create lose its response.
	h.fake.DropTimes["POST /api/groups"] = 3
	out, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: stored.ID})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if out.Status == "applied" {
		t.Fatalf("ambiguous step reported applied: %+v", out)
	}
	if len(out.Steps) != 1 || out.Steps[0].Status != "unknown" || out.Steps[0].ErrorCode != "OUTCOME_UNKNOWN" {
		t.Fatalf("step = %+v, want status=unknown error=OUTCOME_UNKNOWN", out.Steps)
	}
	if out.Steps[0].IdempotencyKey == "" {
		t.Fatal("the unknown step did not report the key it used, so a replay is impossible")
	}
	if out.Reconcile == "" {
		t.Fatal("an unknown plan must carry a reconcile hint")
	}
}

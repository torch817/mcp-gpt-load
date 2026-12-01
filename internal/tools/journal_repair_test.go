package tools

// Tests for the bounds that only exist after the repair: plan-store admission
// caps, the per-plan size cap and the store-level credential refusal. They use
// journal options, so they do not compile on the pre-repair tree by design.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/journal"
)

// The plan store itself refuses a credential-bearing body even if a caller
// bypasses preview validation (defence in depth, no silent stripping).
func TestPlanStoreRefusesCredentialBody(t *testing.T) {
	dir := t.TempDir()
	j, err := journal.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	secret := newSyntheticSecret(t)
	p := journal.Plan{ID: journal.NewID(), Instance: "test", CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(time.Hour), Summary: "bypass", Reversible: true, Risk: "medium",
		Steps: []journal.PlanStep{{Index: 0, Op: "proxy_update",
			Body: json.RawMessage(`{"op":"proxy_update","proxy_id":30,"url":"http://u:` + secret + `@h:1"}`)}}}
	if err := j.SavePlan(p); !errors.Is(err, journal.ErrPlanInsecure) {
		t.Fatalf("expected ErrPlanInsecure, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "plans", p.ID+".json")); !os.IsNotExist(err) {
		t.Fatalf("a credential-bearing plan was written: %v", err)
	}
}

// Plan admission is capped; the cap surfaces as a stable tool error instead of
// evicting an active plan.
func TestPreviewAdmissionCap(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	j, err := journal.OpenWithOptions(journal.Options{Dir: h.stateDir, MaxPlans: 1})
	if err != nil {
		t.Fatal(err)
	}
	h.api.Journal = j
	step := ChangeStep{Op: "group_settings_update", GroupID: 1, Priority: int32Ptr(7)}
	if _, err := h.api.changePreview(h.ctx(), ChangePreviewIn{Summary: "first", Steps: []ChangeStep{step}}); err != nil {
		t.Fatalf("first admission: %v", err)
	}
	_, err = h.api.changePreview(h.ctx(), ChangePreviewIn{Summary: "second", Steps: []ChangeStep{step}})
	mustCode(t, err, "JOURNAL_LIMIT")
	plans, err := j.ListPlans(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 1 {
		t.Fatalf("admission cap must not evict the stored plan: %d plans", len(plans))
	}
}

// One plan body is capped.
func TestPreviewPlanSizeCap(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, true)
	j, err := journal.OpenWithOptions(journal.Options{Dir: h.stateDir, MaxPlanBytes: 900})
	if err != nil {
		t.Fatal(err)
	}
	h.api.Journal = j
	_, err = h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: strings.Repeat("long summary ", 200),
		Steps:   []ChangeStep{{Op: "group_settings_update", GroupID: 1, Priority: int32Ptr(7)}},
	})
	mustCode(t, err, "JOURNAL_LIMIT")
}

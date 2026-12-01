package journal

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAppendAndFilter(t *testing.T) {
	j, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Entry{PlanID: "a", Operation: "op1", Status: StatusApplied}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Entry{PlanID: "b", Operation: "op2", Status: StatusFailed, ErrorCode: "X"}); err != nil {
		t.Fatal(err)
	}
	all, err := j.Entries("", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(all))
	}
	onlyA, _ := j.Entries("a", 0)
	if len(onlyA) != 1 || onlyA[0].Operation != "op1" {
		t.Fatalf("plan filter broken: %+v", onlyA)
	}
	if all[0].At.IsZero() || all[0].Actor == "" {
		t.Fatal("entries must be timestamped and attributed")
	}
}

func TestPlanRoundTripAndValidation(t *testing.T) {
	dir := t.TempDir()
	j, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	plan := Plan{ID: NewID(), Instance: "prod", CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour),
		Summary: "s", Reversible: false, Risk: "critical",
		Steps: []PlanStep{{Index: 0, Op: "group_delete", Target: "group:1", Irreversible: true}}}
	if err := j.SavePlan(plan); err != nil {
		t.Fatal(err)
	}
	loaded, err := j.LoadPlan(plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ID != plan.ID || len(loaded.Steps) != 1 || loaded.Steps[0].Op != "group_delete" {
		t.Fatalf("plan round trip mismatch: %+v", loaded)
	}
	if _, err := j.LoadPlan("../escape"); err == nil {
		t.Fatal("invalid plan id must be rejected")
	}
	info, err := os.Stat(filepath.Join(dir, "plans"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("plans dir must be owner-only, got %o", info.Mode().Perm())
	}
	list, err := j.ListPlans(10)
	if err != nil || len(list) != 1 {
		t.Fatalf("list plans: %v %d", err, len(list))
	}
}

func TestJournalFileIsOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	j, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Entry{Operation: "x", Status: StatusPlanned}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("journal must be owner-only, got %o", info.Mode().Perm())
	}
}

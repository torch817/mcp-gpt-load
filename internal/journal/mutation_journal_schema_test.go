package journal

// Journal schema/compaction regressions for the unified mutation journal.
// v1 entries stay strict; v2 entries tolerate additive fields; unknown statuses
// fail closed; unresolved direct mutations survive compaction.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeJournalLines(t *testing.T, dir string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "journal.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestV1JournalUpgradesToV2WithoutDataLoss(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, nil)

	// A journal written by the previous binary: no schema field, only the v1
	// members.
	v1 := `{"at":"2026-01-01T11:00:00Z","plan_id":"0123456789abcdef","step_index":0,"operation":"group_settings_update","status":"applied","actor":"operator-local"}`
	writeJournalLines(t, dir, v1)

	if err := j.Append(Entry{
		MutationID: NewID(), Instance: "test", Tool: "gptload_group_create",
		Operation: "control.groups.create", Status: StatusApplied,
		IdempotencyKey: "00000000-0000-4000-8000-000000000000", ResultHash: "sha256:abc",
		Target: map[string]string{"group_id": "7"},
	}); err != nil {
		t.Fatalf("append v2 after v1: %v", err)
	}
	entries, err := j.Entries("", 0)
	if err != nil {
		t.Fatalf("read mixed journal: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("mixed journal has %d entries, want 2", len(entries))
	}
	if entries[0].Schema != 0 || entries[1].Schema != 2 {
		t.Fatalf("schema stamps = %d/%d, want 0/2", entries[0].Schema, entries[1].Schema)
	}
	if entries[1].MutationID == "" || entries[1].Tool == "" || entries[1].MayHaveApplied {
		t.Fatalf("v2 fields did not round-trip: %+v", entries[1])
	}
}

func TestV1EntryWithUnknownFieldStillFailsClosed(t *testing.T) {
	dir := t.TempDir()
	j := openJ(t, dir, newClock(), nil)
	writeJournalLines(t, dir, `{"operation":"x","status":"applied","actor":"a","future":"field"}`)
	if _, err := j.Entries("", 0); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("v1 unknown field must fail closed, got %v", err)
	}
}

func TestV2EntryToleratesAdditiveFields(t *testing.T) {
	dir := t.TempDir()
	j := openJ(t, dir, newClock(), nil)
	writeJournalLines(t, dir, `{"schema":2,"operation":"x","status":"applied","actor":"a","future":"field"}`)
	entries, err := j.Entries("", 0)
	if err != nil {
		t.Fatalf("v2 additive field must be tolerated: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("got %d entries", len(entries))
	}
}

func TestUnknownStatusFailsClosed(t *testing.T) {
	dir := t.TempDir()
	j := openJ(t, dir, newClock(), nil)
	for _, status := range []string{"bogus", "succeeded", "running-forever"} {
		writeJournalLines(t, dir, `{"operation":"x","status":"`+status+`","actor":"a"}`)
		if _, err := j.Entries("", 0); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("status %q must be corrupt, got %v", status, err)
		}
	}
	writeJournalLines(t, dir, `{"operation":"x","status":"intent","actor":"a"}`)
	if _, err := j.Entries("", 0); err != nil {
		t.Fatalf("intent must be an allowed status: %v", err)
	}
}

func TestCompactionPinsOpenMutationAndReleasesItAfterReconcile(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, func(o *Options) { o.MaxJournalBytes = 900 })
	id := NewID()
	old := c.Now().Add(-48 * time.Hour)
	if err := j.Append(Entry{At: old, MutationID: id, Operation: "control.groups.create", Status: StatusIntent, Target: map[string]string{"group_id": "7"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if err := j.Append(Entry{At: old, PlanID: NewID(), Operation: "orphan", Status: StatusApplied, Detail: strings.Repeat("x", 30)}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	entries, err := j.Entries("", 0)
	if err != nil {
		t.Fatal(err)
	}
	pinned := false
	for _, e := range entries {
		if e.MutationID == id && e.Status == StatusIntent {
			pinned = true
		}
	}
	if !pinned {
		t.Fatal("compaction dropped the open mutation intent")
	}

	// The operator closes the unknown/intent with a read-only reconcile entry;
	// the old intent is then ordinary history and ages out under retention.
	if err := j.Append(Entry{MutationID: id, Operation: "mutation.reconcile", Status: StatusReconciled, Target: map[string]string{"group_id": "7"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if err := j.Append(Entry{At: old, PlanID: NewID(), Operation: "orphan", Status: StatusApplied, Detail: strings.Repeat("y", 30)}); err != nil {
			t.Fatalf("append after reconcile %d: %v", i, err)
		}
	}
	entries, err = j.Entries("", 0)
	if err != nil {
		t.Fatal(err)
	}
	intent, reconciled := false, false
	for _, e := range entries {
		if e.MutationID != id {
			continue
		}
		switch e.Status {
		case StatusIntent:
			intent = true
		case StatusReconciled:
			reconciled = true
		}
	}
	if !reconciled {
		t.Fatal("the reconciled entry must stay inside the retention window")
	}
	if intent {
		t.Fatal("the old intent should age out once the mutation is reconciled")
	}
}

func TestCompactionPinsPlanStepIntent(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, func(o *Options) { o.MaxJournalBytes = 900 })
	plan := testPlan(NewID(), c.Now().Add(time.Hour), "intent plan")
	if err := j.SavePlan(plan); err != nil {
		t.Fatal(err)
	}
	old := c.Now().Add(-48 * time.Hour)
	if err := j.Append(Entry{At: old, PlanID: plan.ID, StepIndex: 0, MutationID: NewID(), Operation: "group_settings_update", Status: StatusIntent}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if err := j.Append(Entry{At: old, PlanID: NewID(), Operation: "orphan", Status: StatusApplied, Detail: strings.Repeat("z", 30)}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	entries, err := j.Entries(plan.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Status == StatusIntent && e.StepIndex == 0 {
			found = true
		}
	}
	if !found {
		t.Fatal("compaction dropped a plan step whose latest phase is intent")
	}
	if !openPlans(entries, nil)[plan.ID] {
		t.Fatal("a plan with an intent-only step must stay open")
	}
}

func TestSummarizeTreatsIntentAsOpen(t *testing.T) {
	entries := []Entry{
		{PlanID: "0123456789abcdef", StepIndex: 0, Operation: "group_settings_update", Status: StatusIntent},
	}
	states := summarize(entries)
	if !states["0123456789abcdef"].open {
		t.Fatal("a plan step whose latest entry is intent must stay open")
	}
	// A terminal entry closes it.
	entries = append(entries, Entry{PlanID: "0123456789abcdef", StepIndex: 0, Operation: "group_settings_update", Status: StatusFailed})
	if summarize(entries)["0123456789abcdef"].open {
		t.Fatal("a terminal entry after intent must close the step")
	}
}

func TestEntryByMutationFilter(t *testing.T) {
	dir := t.TempDir()
	j := openJ(t, dir, newClock(), nil)
	id := NewID()
	if err := j.Append(Entry{MutationID: id, Operation: "control.groups.create", Status: StatusIntent}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Entry{MutationID: NewID(), Operation: "control.groups.create", Status: StatusApplied}); err != nil {
		t.Fatal(err)
	}
	out, err := j.EntriesByMutation(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].MutationID != id {
		t.Fatalf("mutation filter returned %+v", out)
	}
	raw, _ := json.Marshal(out[0])
	if strings.Contains(string(raw), "intent-") {
		t.Fatalf("unexpected payload: %s", raw)
	}
}

package journal

// Regression tests for the bounded-plan/journal repair: expiry deletion,
// admission and size caps, journal compaction, in-flight evidence preservation,
// legacy credential-bearing plans, loud corruption and atomic admission.
// Each test fails on the pre-repair tree (no TTL, no cap, no claim).

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// clock is a deterministic, movable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func openJ(t *testing.T, dir string, c *clock, mutate func(*Options)) *Journal {
	t.Helper()
	opts := Options{Dir: dir, Now: c.Now, EvidenceRetention: time.Hour}
	if mutate != nil {
		mutate(&opts)
	}
	j, err := OpenWithOptions(opts)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func testPlan(id string, expires time.Time, summary string) Plan {
	return Plan{
		ID: id, Instance: "test", CreatedAt: expires.Add(-time.Hour), ExpiresAt: expires,
		Summary: summary, Reversible: true, Risk: "medium",
		Steps: []PlanStep{{Index: 0, Op: "group_settings_update", Target: "group:1",
			Body: json.RawMessage(`{"op":"group_settings_update","group_id":1,"priority":5}`)}},
	}
}

func planPath(dir, id string) string { return filepath.Join(dir, "plans", id+".json") }

// An expired, settled plan file is retired once the retention window passed;
// a plan with a running or unknown entry is kept as evidence.
func TestPlanExpiryDeletionPreservesInFlightEvidence(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, nil)

	settled := journalPlan(t, j, c, "never started", 0)
	running := journalPlan(t, j, c, "in flight", 0)
	if err := j.Append(Entry{PlanID: running.ID, StepIndex: 0, Operation: "group_settings_update", Status: StatusRunning}); err != nil {
		t.Fatal(err)
	}
	unknown := journalPlan(t, j, c, "unknown outcome", 0)
	if err := j.Append(Entry{PlanID: unknown.ID, StepIndex: 0, Operation: "group_settings_update", Status: StatusUnknown}); err != nil {
		t.Fatal(err)
	}
	applied := journalPlan(t, j, c, "applied", 0)
	if err := j.ClaimApply(applied.ID); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Entry{PlanID: applied.ID, StepIndex: 0, Operation: "group_settings_update", Status: StatusApplied}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Entry{PlanID: applied.ID, StepIndex: -1, Operation: "plan.apply", Status: StatusApplied}); err != nil {
		t.Fatal(err)
	}
	cancelled := journalPlan(t, j, c, "cancelled", 0)
	if err := j.ClaimCancel(cancelled.ID); err != nil {
		t.Fatal(err)
	}

	// Past expiry + retention (1h + 1h). A new admission triggers maintenance.
	c.Advance(3 * time.Hour)
	active := testPlan(NewID(), c.Now().Add(time.Hour), "active")
	if err := j.SavePlan(active); err != nil {
		t.Fatalf("save active plan: %v", err)
	}

	for _, gone := range []Plan{settled, applied, cancelled} {
		if _, err := os.Lstat(planPath(dir, gone.ID)); !os.IsNotExist(err) {
			t.Errorf("expired settled plan %s (%s) was not deleted: %v", gone.ID, gone.Summary, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, "plans", gone.ID+".apply")); !os.IsNotExist(err) {
			t.Errorf("apply claim of retired plan %s was left on disk", gone.ID)
		}
	}
	for _, kept := range []Plan{running, unknown, active} {
		if _, err := os.Lstat(planPath(dir, kept.ID)); err != nil {
			t.Errorf("plan %s (%s) must be preserved: %v", kept.ID, kept.Summary, err)
		}
	}
	// The journal history of the retired plans is still readable.
	if entries, err := j.Entries(applied.ID, 0); err != nil || len(entries) == 0 {
		t.Errorf("journal history after plan deletion: %v %d", err, len(entries))
	}
}

func journalPlan(t *testing.T, j *Journal, c *clock, summary string, offset int) Plan {
	t.Helper()
	p := testPlan(NewID(), c.Now().Add(-2*time.Hour).Add(time.Duration(offset)*time.Minute), summary)
	if err := j.SavePlan(p); err != nil {
		t.Fatalf("save plan %q: %v", summary, err)
	}
	return p
}

// Admission is capped: at the cap with every plan still live, a new plan is
// refused instead of evicting evidence.
func TestPlanAdmissionCapFailsClosed(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, func(o *Options) { o.MaxPlans = 2 })

	for i := 0; i < 2; i++ {
		if err := j.SavePlan(testPlan(NewID(), c.Now().Add(time.Hour), fmt.Sprintf("plan %d", i))); err != nil {
			t.Fatalf("admission %d: %v", i, err)
		}
	}
	err := j.SavePlan(testPlan(NewID(), c.Now().Add(time.Hour), "third"))
	if !errors.Is(err, ErrPlanLimit) {
		t.Fatalf("expected ErrPlanLimit at the cap, got %v", err)
	}
	// A plan past expiry + retention frees a slot on the next admission.
	c.Advance(4 * time.Hour)
	if err := j.SavePlan(testPlan(NewID(), c.Now().Add(time.Hour), "after retirement")); err != nil {
		t.Fatalf("admission after retirement: %v", err)
	}
}

// One plan body is capped, and the refusal leaves nothing on disk.
func TestPlanSizeCapRefusesWithoutWriting(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, func(o *Options) { o.MaxPlanBytes = 600 })
	p := testPlan(NewID(), c.Now().Add(time.Hour), strings.Repeat("s", 2000))
	err := j.SavePlan(p)
	if !errors.Is(err, ErrPlanLimit) {
		t.Fatalf("expected ErrPlanLimit, got %v", err)
	}
	if _, err := os.Lstat(planPath(dir, p.ID)); !os.IsNotExist(err) {
		t.Fatalf("an oversized plan file was written: %v", err)
	}
}

// The journal file stays under its byte cap: old orphan history is compacted
// away, recent entries and in-flight evidence are kept.
func TestJournalCompactionBoundsFile(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, func(o *Options) { o.MaxJournalBytes = 1200 })
	open := testPlan(NewID(), c.Now().Add(-5*time.Hour), "open")
	if err := j.SavePlan(open); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Entry{PlanID: open.ID, StepIndex: 0, Operation: "group_settings_update", Status: StatusUnknown}); err != nil {
		t.Fatal(err)
	}
	old := c.Now().Add(-48 * time.Hour)
	if err := j.Append(Entry{At: old, PlanID: open.ID, StepIndex: 0, Operation: "group_settings_update", Status: StatusUnknown}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 120; i++ {
		if err := j.Append(Entry{At: old, PlanID: NewID(), Operation: "orphan", Status: StatusApplied, Detail: strings.Repeat("x", 40)}); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	info, err := os.Stat(filepath.Join(dir, "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > 1200 {
		t.Fatalf("journal grew to %d bytes, cap is 1200", info.Size())
	}
	entries, err := j.Entries("", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 20 {
		t.Fatalf("compaction retained %d entries, expected the cap to bound history", len(entries))
	}
	orphans := 0
	kept := false
	for _, e := range entries {
		if e.PlanID == open.ID && e.Status == StatusUnknown {
			kept = true
		}
		if e.Operation == "orphan" {
			orphans++
		}
	}
	if orphans == 120 {
		t.Fatal("no orphan history was compacted away")
	}
	if !kept {
		t.Fatal("compaction dropped the unknown-outcome entry of an open plan")
	}
}

// A single entry larger than the cap is refused rather than silently dropped.
func TestJournalRefusesOversizeEntry(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, func(o *Options) { o.MaxJournalBytes = 256 })
	err := j.Append(Entry{Operation: "plan.apply", Status: StatusRunning, Detail: strings.Repeat("x", 400)})
	if !errors.Is(err, ErrJournalFull) {
		t.Fatalf("expected ErrJournalFull, got %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(dir, "journal.jsonl")); !os.IsNotExist(statErr) {
		t.Fatalf("an oversize entry was written anyway: %v", statErr)
	}
}

// A malformed journal line is an error, never a silently empty history.
func TestCorruptJournalFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, nil)
	if err := os.WriteFile(filepath.Join(dir, "journal.jsonl"), []byte("not-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.Entries("", 0); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Entries on a corrupt journal: %v", err)
	}
	if err := j.SavePlan(testPlan(NewID(), c.Now().Add(time.Hour), "x")); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("SavePlan on a corrupt journal: %v", err)
	}
}

// A legacy plan file written by the pre-repair version carries a proxy password
// in the step body. It is refused without echoing the payload; it is deleted
// only once expired, settled and past retention, and never while it is evidence.
func TestLegacySecretPlanRefusedAndRetired(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, nil)
	plans := filepath.Join(dir, "plans")
	if err := os.MkdirAll(plans, 0o700); err != nil {
		t.Fatal(err)
	}
	var k [18]byte
	if _, err := rand.Read(k[:]); err != nil {
		t.Fatal(err)
	}
	secret := "synth-" + hex.EncodeToString(k[:])
	writeLegacy := func(id string, expires time.Time) {
		raw := []byte(fmt.Sprintf(`{"id":%q,"instance":"test","created_at":"2026-01-01T00:00:00Z","expires_at":%q,"summary":"legacy proxy","reversible":true,"risk":"medium","steps":[{"index":0,"op":"proxy_update","operation":"control.proxies.update","target":"proxy:30","body":{"op":"proxy_update","proxy_id":30,"url":"http://user:%s@127.0.0.1:3128"}}]}`,
			id, expires.Format(time.RFC3339), secret))
		if err := os.WriteFile(filepath.Join(plans, id+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	expiredID, liveID := NewID(), NewID()
	writeLegacy(expiredID, c.Now().Add(-72*time.Hour))
	writeLegacy(liveID, c.Now().Add(time.Hour))

	for _, id := range []string{expiredID, liveID} {
		_, err := j.LoadPlan(id)
		if !errors.Is(err, ErrPlanInsecure) {
			t.Fatalf("legacy plan %s: expected ErrPlanInsecure, got %v", id, err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("the refusal leaks the stored payload: %v", err)
		}
	}
	plansOut, err := j.ListPlans(10)
	if !errors.Is(err, ErrPlanInsecure) {
		t.Fatalf("ListPlans refused state: %v", err)
	}
	if len(plansOut) != 0 {
		t.Fatalf("an insecure plan was listed as usable: %+v", plansOut)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("ListPlans error leaks the payload: %v", err)
	}

	// Admission triggers maintenance: the expired legacy file is retired, the
	// unexpired one is preserved for the operator.
	if err := j.SavePlan(testPlan(NewID(), c.Now().Add(time.Hour), "benign")); err != nil {
		t.Fatalf("admission with legacy state: %v", err)
	}
	if _, err := os.Lstat(planPath(dir, expiredID)); !os.IsNotExist(err) {
		t.Fatalf("expired legacy plan was not retired: %v", err)
	}
	if _, err := os.Lstat(planPath(dir, liveID)); err != nil {
		t.Fatalf("unexpired legacy plan must be preserved: %v", err)
	}
}

// A legacy secret plan whose journal state is unresolved is never deleted.
func TestLegacySecretPlanWithOpenStateIsPreserved(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, nil)
	plans := filepath.Join(dir, "plans")
	if err := os.MkdirAll(plans, 0o700); err != nil {
		t.Fatal(err)
	}
	id := NewID()
	raw := []byte(fmt.Sprintf(`{"id":%q,"instance":"test","created_at":"2025-01-01T00:00:00Z","expires_at":"2025-01-02T00:00:00Z","summary":"legacy","reversible":true,"risk":"medium","steps":[{"index":0,"op":"proxy_update","body":{"url":"http://u:p@h:1"}}]}`, id))
	if err := os.WriteFile(filepath.Join(plans, id+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Entry{PlanID: id, StepIndex: 0, Operation: "proxy_update", Status: StatusUnknown}); err != nil {
		t.Fatal(err)
	}
	if err := j.SavePlan(testPlan(NewID(), c.Now().Add(time.Hour), "benign")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(planPath(dir, id)); err != nil {
		t.Fatalf("legacy plan with an unknown outcome was deleted: %v", err)
	}
}

// Apply admission is a single atomic decision.
func TestClaimAdmissionIsSingle(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, nil)
	p := testPlan(NewID(), c.Now().Add(time.Hour), "apply once")
	if err := j.SavePlan(p); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make([]error, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = j.ClaimApply(p.ID)
		}(i)
	}
	close(start)
	wg.Wait()
	ok := 0
	for _, err := range results {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrPlanAlreadyStarted):
		default:
			t.Fatalf("unexpected admission error: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("expected exactly one admitted apply, got %d (%v)", ok, results)
	}
	if err := j.ClaimApply(p.ID); !errors.Is(err, ErrPlanAlreadyStarted) {
		t.Fatalf("third claim: %v", err)
	}
	if err := j.ClaimCancel(p.ID); !errors.Is(err, ErrPlanAlreadyStarted) {
		t.Fatalf("cancel after apply claim must be refused, got %v", err)
	}
	entries, err := j.Entries(p.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	running := 0
	for _, e := range entries {
		if e.Operation == "plan.apply" && e.Status == StatusRunning {
			running++
		}
	}
	if running != 1 {
		t.Fatalf("expected one running plan.apply entry, got %d", running)
	}
	info, err := os.Stat(filepath.Join(dir, "plans", p.ID+".apply"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("apply claim is not owner-only: %o", info.Mode().Perm())
	}
}

// Cancellation is terminal, and it wins only if it is admitted first.
func TestClaimCancelThenApply(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, nil)
	p := testPlan(NewID(), c.Now().Add(time.Hour), "cancel")
	if err := j.SavePlan(p); err != nil {
		t.Fatal(err)
	}
	if err := j.ClaimCancel(p.ID); err != nil {
		t.Fatal(err)
	}
	if err := j.ClaimCancel(p.ID); err != nil {
		t.Fatalf("cancel must be idempotent: %v", err)
	}
	if err := j.ClaimApply(p.ID); !errors.Is(err, ErrPlanCancelled) {
		t.Fatalf("apply after cancel: %v", err)
	}
}

// A symlinked plan file is refused, not followed.
func TestPlanSymlinkRefused(t *testing.T) {
	dir := t.TempDir()
	j := openJ(t, dir, newClock(), nil)
	plans := filepath.Join(dir, "plans")
	if err := os.MkdirAll(plans, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.json")
	raw, _ := json.Marshal(testPlan("0123456789abcdef", time.Now().Add(time.Hour), "outside"))
	if err := os.WriteFile(outside, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(plans, "0123456789abcdef.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := j.LoadPlan("0123456789abcdef"); !errors.Is(err, ErrPlanCorrupt) {
		t.Fatalf("symlinked plan: %v", err)
	}
}

// A corrupt plan file surfaces as an error and does not hide the readable ones.
func TestListPlansReportsCorruptFile(t *testing.T) {
	dir := t.TempDir()
	c := newClock()
	j := openJ(t, dir, c, nil)
	good := testPlan(NewID(), c.Now().Add(time.Hour), "good")
	if err := j.SavePlan(good); err != nil {
		t.Fatal(err)
	}
	bad := NewID()
	if err := os.WriteFile(planPath(dir, bad), []byte("{truncated"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := j.ListPlans(10)
	if !errors.Is(err, ErrPlanCorrupt) || !strings.Contains(err.Error(), bad) {
		t.Fatalf("expected a loud corrupt-file report, got %v", err)
	}
	if len(out) != 1 || out[0].ID != good.ID {
		t.Fatalf("readable plans must still be returned: %+v", out)
	}
}

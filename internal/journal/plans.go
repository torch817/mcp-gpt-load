package journal

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Plan is a stored, previewed change set. It contains exact ids and operation
// names; credential-bearing bodies are refused by SavePlan rather than stored.
type Plan struct {
	ID        string     `json:"id"`
	Instance  string     `json:"instance"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	Steps     []PlanStep `json:"steps"`
	Summary   string     `json:"summary"`
	// Reversible is false when any step cannot be undone by this server.
	Reversible bool   `json:"reversible"`
	Risk       string `json:"risk"`
	// Approval is filled by the local CLI, not by the model.
	Approval *Approval `json:"approval,omitempty"`
}

type PlanStep struct {
	Index          int             `json:"index"`
	Op             string          `json:"op"`
	Operation      string          `json:"operation"` // upstream operation id, when applicable
	Instance       string          `json:"instance,omitempty"`
	Target         string          `json:"target,omitempty"`
	Body           json.RawMessage `json:"body,omitempty"`
	IdemKey        string          `json:"idempotency_key,omitempty"`
	Irreversible   bool            `json:"irreversible,omitempty"`
	ExpectedBefore string          `json:"expected_before_fingerprint,omitempty"`
}

type Approval struct {
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Method string    `json:"method"` // local-cli
}

var (
	ErrPlanNotFound       = errors.New("plan not found")
	ErrPlanCorrupt        = errors.New("plan file is corrupt")
	ErrPlanInsecure       = errors.New("plan file carries a credential-bearing value")
	ErrPlanLimit          = errors.New("plan store is at its configured bound")
	ErrPlanAlreadyStarted = errors.New("plan already started")
	ErrPlanCancelled      = errors.New("plan is cancelled")
)

const (
	applySuffix     = ".apply"
	cancelSuffix    = ".cancel"
	lockSuffix      = ".lock"
	journalReserve  = 512
	staleTempWindow = time.Hour
)

func (j *Journal) plansDir() string { return filepath.Join(j.dir, "plans") }

func (j *Journal) ensurePlansDirLocked() error {
	if err := os.MkdirAll(j.plansDir(), 0o700); err != nil {
		return err
	}
	return os.Chmod(j.plansDir(), 0o700)
}

// SavePlan persists a plan atomically. It refuses a body over the size cap or
// one that carries a credential shape, and it admits at most maxPlans files:
// when every stored plan is still needed, admission fails instead of evicting
// evidence.
func (j *Journal) SavePlan(p Plan) error {
	if !validPlanID(p.ID) {
		return errors.New("plan id required")
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	if int64(len(raw)) > j.maxPlanBytes {
		return fmt.Errorf("%w: plan body is %d bytes, limit is %d; shorten the step bodies or raise journal.max_plan_bytes", ErrPlanLimit, len(raw), j.maxPlanBytes)
	}
	if shape, err := CredentialShapeJSON(raw); err != nil {
		return fmt.Errorf("%w: plan body is not decodable", ErrPlanCorrupt)
	} else if shape != "" {
		return fmt.Errorf("%w: refused %s; a plan store does not accept credential shapes", ErrPlanInsecure, shape)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ensurePlansDirLocked(); err != nil {
		return err
	}
	if j.markerExistsLocked(p.ID, applySuffix) {
		return fmt.Errorf("%w: plan %s is executing and cannot be rewritten", ErrPlanAlreadyStarted, p.ID)
	}
	if err := j.maintainLocked(); err != nil {
		return err
	}
	ids, err := j.planIDsLocked()
	if err != nil {
		return err
	}
	if _, exists := ids[p.ID]; !exists && len(ids) >= j.maxPlans {
		return fmt.Errorf("%w: %d plan files stored, limit is %d; apply, cancel or reconcile them so expired plans can be retired, or raise journal.max_plans", ErrPlanLimit, len(ids), j.maxPlans)
	}
	if err := j.ensureRoomLocked(journalReserve); err != nil {
		return err
	}
	return j.writePlanLocked(p.ID, raw)
}

func (j *Journal) writePlanLocked(id string, raw []byte) error {
	dir := j.plansDir()
	f, err := os.CreateTemp(dir, ".plan-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, id+".json")); err != nil {
		return err
	}
	return syncDir(dir)
}

// LoadPlan reads one plan. A symlink, an oversize file, an id mismatch, invalid
// JSON or a legacy credential-bearing body is refused with a typed error that
// never repeats the payload.
func (j *Journal) LoadPlan(id string) (Plan, error) {
	if !validPlanID(id) {
		return Plan{}, ErrPlanNotFound
	}
	p := filepath.Join(j.plansDir(), id+".json")
	info, err := os.Lstat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return Plan{}, ErrPlanNotFound
		}
		return Plan{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return Plan{}, fmt.Errorf("%w: plan %s is not a regular file", ErrPlanCorrupt, id)
	}
	if info.Size() > j.maxPlanBytes {
		return Plan{}, fmt.Errorf("%w: plan %s is %d bytes, over the %d byte limit", ErrPlanCorrupt, id, info.Size(), j.maxPlanBytes)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return Plan{}, err
	}
	var plan Plan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return Plan{}, fmt.Errorf("%w: plan %s does not parse", ErrPlanCorrupt, id)
	}
	if plan.ID != id {
		return Plan{}, fmt.Errorf("%w: plan %s has a mismatched id", ErrPlanCorrupt, id)
	}
	if shape, err := CredentialShapeJSON(raw); err != nil {
		return Plan{}, fmt.Errorf("%w: plan %s does not parse", ErrPlanCorrupt, id)
	} else if shape != "" {
		return Plan{}, fmt.Errorf("%w: plan %s was written by an older version and contains %s; it is refused without being loaded", ErrPlanInsecure, id, shape)
	}
	return plan, nil
}

// ListPlans returns stored plans, newest first. Refused files are reported as
// an error naming their ids (never their content); they are not hidden.
func (j *Journal) ListPlans(limit int) ([]Plan, error) {
	entries, err := os.ReadDir(j.plansDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Plan
	var corrupt, insecure []string
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		p, err := j.LoadPlan(id)
		if err != nil {
			switch {
			case errors.Is(err, ErrPlanNotFound):
			case errors.Is(err, ErrPlanInsecure):
				insecure = append(insecure, id)
			default:
				corrupt = append(corrupt, id)
			}
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].CreatedAt.After(out[k].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	sort.Strings(corrupt)
	sort.Strings(insecure)
	if len(corrupt) > 0 {
		return out, fmt.Errorf("%w: %d plan file(s) unreadable: %s", ErrPlanCorrupt, len(corrupt), strings.Join(corrupt, ","))
	}
	if len(insecure) > 0 {
		return out, fmt.Errorf("%w: %d legacy plan file(s) refused: %s", ErrPlanInsecure, len(insecure), strings.Join(insecure, ","))
	}
	return out, nil
}

// planState is the evidence-backed view of one plan.
type planState struct {
	started   bool
	open      bool
	applied   bool
	cancelled bool
	partial   bool
}

// finished reports whether the journal recorded a plan-level outcome, so a
// stale apply claim is history rather than evidence of an unfinished apply.
func (s planState) finished() bool { return s.applied || s.cancelled || s.partial }

// settled reports whether an expired plan file may be retired. An apply claim
// without a recorded outcome keeps it alive: the process may have died mid-write.
func (s planState) settled(claimed bool) bool {
	if s.open {
		return false
	}
	return !claimed || s.finished()
}

// summarize reduces entries to the latest status of each (plan, step) pair, so
// a running entry followed by a terminal entry does not look in-flight forever.
func summarize(entries []Entry) map[string]planState {
	latest := map[string]Entry{}
	var keys []string
	for _, e := range entries {
		if e.PlanID == "" {
			continue
		}
		k := e.PlanID + "\x00" + strconv.Itoa(e.StepIndex)
		if _, ok := latest[k]; !ok {
			keys = append(keys, k)
		}
		latest[k] = e
	}
	out := map[string]planState{}
	for _, k := range keys {
		e := latest[k]
		st := out[e.PlanID]
		switch {
		case e.Operation == "plan.apply" && e.Status == StatusApplied:
			st.applied = true
		case e.Operation == "plan.apply" && e.Status == StatusPartial:
			st.partial = true
		case e.Operation == "plan.cancel" && e.Status == StatusCancelled:
			st.cancelled = true
		}
		if e.Status == StatusRunning || e.Status == StatusUnknown || e.Status == StatusIntent {
			st.open = true
		}
		if e.Operation == "plan.apply" || e.StepIndex >= 0 {
			st.started = true
		}
		out[e.PlanID] = st
	}
	return out
}

func openPlans(entries []Entry, claimed map[string]bool) map[string]bool {
	states := summarize(entries)
	open := map[string]bool{}
	for id, st := range states {
		if st.open {
			open[id] = true
		}
	}
	for id := range claimed {
		if !states[id].finished() {
			open[id] = true
		}
	}
	return open
}

// openMutations pins direct mutation attempts whose latest phase is intent or
// unknown. They have no plan file, so without this they would be treated as
// orphan history and dropped after the retention window while the outcome is
// still unresolved. A terminal applied/failed entry, or an operator
// mutation.reconcile entry, settles them.
func openMutations(entries []Entry) map[string]bool {
	latest := map[string]Entry{}
	for _, e := range entries {
		if e.MutationID != "" {
			latest[e.MutationID] = e
		}
	}
	open := map[string]bool{}
	for id, e := range latest {
		if e.Status == StatusIntent || e.Status == StatusUnknown {
			open[id] = true
		}
	}
	return open
}

// planFilesLocked lists stored plan ids (files only).
func (j *Journal) planFilesLocked() (map[string]bool, error) {
	out := map[string]bool{}
	entries, err := j.readPlansDirLocked()
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if validPlanID(id) {
			out[id] = true
		}
	}
	return out, nil
}

// applyClaimsLocked lists plans with a durable apply claim on disk.
func (j *Journal) applyClaimsLocked() (map[string]bool, error) {
	out := map[string]bool{}
	entries, err := j.readPlansDirLocked()
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), applySuffix) {
			continue
		}
		id := strings.TrimSuffix(e.Name(), applySuffix)
		if validPlanID(id) {
			out[id] = true
		}
	}
	return out, nil
}

func (j *Journal) readPlansDirLocked() ([]os.DirEntry, error) {
	entries, err := os.ReadDir(j.plansDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return entries, nil
}

func (j *Journal) planIDsLocked() (map[string]bool, error) { return j.planFilesLocked() }

// maintainLocked retires expired plan files that the journal proves settled,
// including legacy files with a credential-bearing body. In-flight or unknown
// plans are never deleted, and a corrupt file is reported instead of skipped.
func (j *Journal) maintainLocked() error {
	dir := j.plansDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	jentries, err := j.readEntriesLocked()
	if err != nil {
		return err
	}
	states := summarize(jentries)
	now := j.now().UTC()
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(dir, name)
		if strings.HasSuffix(name, ".tmp") {
			if info, ierr := e.Info(); ierr == nil && now.Sub(info.ModTime()) > staleTempWindow {
				if rerr := os.Remove(path); rerr != nil && !os.IsNotExist(rerr) {
					return rerr
				}
			}
			continue
		}
		if e.IsDir() || filepath.Ext(name) != ".json" {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !validPlanID(id) {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			// Never follow or delete a foreign file; it stays visible to the
			// operator and LoadPlan refuses it.
			continue
		}
		if info.Size() > j.maxPlanBytes {
			return fmt.Errorf("%w: plan %s is %d bytes, over the %d byte limit", ErrPlanCorrupt, id, info.Size(), j.maxPlanBytes)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var p Plan
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("%w: plan %s does not parse; remove it from %s after checking it", ErrPlanCorrupt, id, dir)
		}
		if p.ID != id {
			return fmt.Errorf("%w: plan %s has a mismatched id", ErrPlanCorrupt, id)
		}
		if !states[id].settled(j.markerExistsLocked(id, applySuffix)) {
			continue
		}
		if now.Before(p.ExpiresAt.Add(j.retention)) {
			continue
		}
		if err := j.removePlanFilesLocked(id); err != nil {
			return err
		}
	}
	return nil
}

func (j *Journal) removePlanFilesLocked(id string) error {
	dir := j.plansDir()
	for _, suffix := range []string{".json", applySuffix, cancelSuffix, lockSuffix} {
		if err := os.Remove(filepath.Join(dir, id+suffix)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return syncDir(dir)
}

func (j *Journal) markerExistsLocked(id, suffix string) bool {
	_, err := os.Lstat(filepath.Join(j.plansDir(), id+suffix))
	return err == nil
}

func (j *Journal) createMarkerLocked(id, suffix string) error {
	path := filepath.Join(j.plansDir(), id+suffix)
	f, err := openNoFollow(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	body, _ := json.Marshal(map[string]string{"at": j.now().UTC().Format(time.RFC3339Nano), "pid": strconv.Itoa(os.Getpid())})
	if _, err := f.Write(body); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return syncDir(j.plansDir())
}

// ClaimApply is the single admission point for executing a plan. Under an
// exclusive per-plan lock it checks the journal and the on-disk claim, then
// writes the durable claim and the running entry. Two concurrent applies, or a
// cancel racing an apply, cannot both be admitted.
func (j *Journal) ClaimApply(planID string) error {
	if !validPlanID(planID) {
		return ErrPlanNotFound
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ensurePlansDirLocked(); err != nil {
		return err
	}
	return j.withPlanLockLocked(planID, func() error {
		if j.markerExistsLocked(planID, cancelSuffix) {
			return ErrPlanCancelled
		}
		all, err := j.readEntriesLocked()
		if err != nil {
			return err
		}
		st := summarize(all)[planID]
		if st.cancelled {
			return ErrPlanCancelled
		}
		if st.open || st.applied || j.markerExistsLocked(planID, applySuffix) {
			return ErrPlanAlreadyStarted
		}
		if err := j.ensureRoomLocked(journalReserve); err != nil {
			return err
		}
		if err := j.createMarkerLocked(planID, applySuffix); err != nil {
			return err
		}
		return j.appendEntryLocked(Entry{PlanID: planID, StepIndex: -1, Operation: "plan.apply", Status: StatusRunning})
	})
}

// ClaimCancel is the single admission point for cancelling a plan. It is
// idempotent and refuses while a plan is executing or has executed.
func (j *Journal) ClaimCancel(planID string) error {
	if !validPlanID(planID) {
		return ErrPlanNotFound
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ensurePlansDirLocked(); err != nil {
		return err
	}
	return j.withPlanLockLocked(planID, func() error {
		all, err := j.readEntriesLocked()
		if err != nil {
			return err
		}
		st := summarize(all)[planID]
		if st.cancelled || j.markerExistsLocked(planID, cancelSuffix) {
			return nil
		}
		if st.open || st.applied || st.started || j.markerExistsLocked(planID, applySuffix) {
			return ErrPlanAlreadyStarted
		}
		if err := j.ensureRoomLocked(journalReserve); err != nil {
			return err
		}
		if err := j.createMarkerLocked(planID, cancelSuffix); err != nil {
			return err
		}
		return j.appendEntryLocked(Entry{PlanID: planID, StepIndex: -1, Operation: "plan.cancel", Status: StatusCancelled})
	})
}

// withPlanLockLocked serialises admission for one plan across goroutines and
// (on unix) across processes that use this state directory.
func (j *Journal) withPlanLockLocked(planID string, fn func() error) error {
	f, err := openNoFollow(filepath.Join(j.plansDir(), planID+lockSuffix), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lockExclusive(f); err != nil {
		return err
	}
	defer func() { _ = unlock(f) }()
	return fn()
}

func validPlanID(id string) bool {
	if len(id) != 16 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

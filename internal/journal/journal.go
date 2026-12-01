// Package journal is the small durable record this server keeps about its own
// mutation attempts. Plans store the typed step definition (ids, target fields
// and the operation body minus secret input); the journal stores only ids,
// statuses, hashes and stable error codes. Secrets never enter either.
package journal

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type Status string

const (
	StatusPlanned    Status = "planned"
	StatusApproved   Status = "approved"
	StatusRunning    Status = "running"
	StatusApplied    Status = "applied"
	StatusFailed     Status = "failed"
	StatusPartial    Status = "partial"
	StatusUnknown    Status = "unknown"
	StatusCancelled  Status = "cancelled"
	StatusReconciled Status = "reconciled"
)

type Entry struct {
	At         time.Time `json:"at"`
	PlanID     string    `json:"plan_id,omitempty"`
	StepIndex  int       `json:"step_index,omitempty"`
	Operation  string    `json:"operation"`
	Status     Status    `json:"status"`
	ErrorCode  string    `json:"error_code,omitempty"`
	ResultHash string    `json:"result_hash,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	Actor      string    `json:"actor"`
}

type Journal struct {
	dir  string
	mu   sync.Mutex
	path string
	now  func() time.Time
}

func Open(dir string) (*Journal, error) {
	if dir == "" {
		return nil, errors.New("journal directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	return &Journal{dir: dir, path: filepath.Join(dir, "journal.jsonl"), now: time.Now}, nil
}

func (j *Journal) Dir() string { return j.dir }

// Append writes one line atomically under a write lock.
func (j *Journal) Append(e Entry) error {
	if e.At.IsZero() {
		e.At = j.now().UTC()
	}
	if e.Actor == "" {
		e.Actor = "operator-local"
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := os.OpenFile(j.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

// Entries returns journal entries, oldest first, optionally filtered by plan.
func (j *Journal) Entries(planID string, limit int) ([]Entry, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := os.Open(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			continue
		}
		if planID != "" && e.PlanID != planID {
			continue
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

// Plan is a stored, previewed change set. It contains exact ids and operation
// names, never secrets.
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

func NewID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand unavailable")
	}
	return hex.EncodeToString(b[:])
}

func (j *Journal) plansDir() string { return filepath.Join(j.dir, "plans") }

// SavePlan persists a plan atomically.
func (j *Journal) SavePlan(p Plan) error {
	if p.ID == "" {
		return errors.New("plan id required")
	}
	dir := j.plansDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+p.ID+".tmp")
	final := filepath.Join(dir, p.ID+".json")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, final)
}

func (j *Journal) LoadPlan(id string) (Plan, error) {
	if !validPlanID(id) {
		return Plan{}, errors.New("invalid plan id")
	}
	raw, err := os.ReadFile(filepath.Join(j.plansDir(), id+".json"))
	if err != nil {
		if os.IsNotExist(err) {
			return Plan{}, ErrPlanNotFound
		}
		return Plan{}, err
	}
	var p Plan
	if err := json.Unmarshal(raw, &p); err != nil {
		return Plan{}, fmt.Errorf("plan %s is corrupt", id)
	}
	return p, nil
}

var ErrPlanNotFound = errors.New("plan not found")

func (j *Journal) ListPlans(limit int) ([]Plan, error) {
	entries, err := os.ReadDir(j.plansDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Plan
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		p, err := j.LoadPlan(e.Name()[:len(e.Name())-5])
		if err != nil {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].CreatedAt.After(out[k].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func validPlanID(id string) bool {
	if len(id) != 16 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

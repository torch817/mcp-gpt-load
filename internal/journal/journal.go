// Package journal is the small durable record this server keeps about its own
// mutation attempts. Plans store the typed step definition (ids, target fields
// and the operation body); the journal stores only ids, statuses, hashes and
// stable error codes.
//
// Stored data is bounded and the bounds are enforced, not documented only:
//
//   - plans expire (Plan.ExpiresAt); an expired plan file is deleted once the
//     journal proves no step of it is still in flight or unresolved, and once
//     the evidence retention window has passed;
//   - the number of plan files and the size of one plan are capped; admission
//     fails closed instead of evicting evidence;
//   - the journal file is compacted when it reaches its byte cap, keeping every
//     entry of a plan that is still in flight plus the newest entry of each
//     (plan, step) pair and recent history; if protected evidence alone exceeds
//     the cap, appends fail loudly instead of dropping it.
//
// Persisted bodies are checked for the two credential shapes this project knows
// how to recognise (URL userinfo and a short list of credential key names). That
// is a narrow fail-closed check, not a general secret classifier.
package journal

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Status string

const (
	StatusPlanned    Status = "planned"
	StatusApproved   Status = "approved"
	StatusIntent     Status = "intent"
	StatusRunning    Status = "running"
	StatusApplied    Status = "applied"
	StatusFailed     Status = "failed"
	StatusPartial    Status = "partial"
	StatusUnknown    Status = "unknown"
	StatusCancelled  Status = "cancelled"
	StatusReconciled Status = "reconciled"
)

// allowedStatuses is the closed set the reader accepts. An unknown status is a
// corrupt record, not an extension point: a typo must not turn an attempt into
// a silent no-op.
var allowedStatuses = map[Status]bool{
	StatusPlanned: true, StatusApproved: true, StatusIntent: true, StatusRunning: true,
	StatusApplied: true, StatusFailed: true, StatusPartial: true, StatusUnknown: true,
	StatusCancelled: true, StatusReconciled: true,
}

// FileRef is the multipart-file evidence stored instead of file bytes.
type FileRef struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// Entry is one journal record.
//
// Schema 0 entries are the legacy v1 shape and are decoded with unknown fields
// refused. Schema 2 entries are written by the unified mutation journal: they
// add mutation correlation, a sanitized target, artifact ids/hashes and
// multipart file names/hashes, and tolerate additive fields so a future minor
// field does not make the journal unreadable. The upgrade is one-way: an older
// binary refuses a schema-2 file (back it up before downgrading).
//
// The journal never stores request bodies, headers, secret values or upstream
// detail messages for mutations. Target is an allowlisted map of path ids and
// Files carries names and sha256s only.
type Entry struct {
	Schema         int               `json:"schema,omitempty"`
	At             time.Time         `json:"at"`
	PlanID         string            `json:"plan_id,omitempty"`
	StepIndex      int               `json:"step_index,omitempty"`
	MutationID     string            `json:"mutation_id,omitempty"`
	Instance       string            `json:"instance,omitempty"`
	Tool           string            `json:"tool,omitempty"`
	Operation      string            `json:"operation"`
	Status         Status            `json:"status"`
	ErrorCode      string            `json:"error_code,omitempty"`
	ResultHash     string            `json:"result_hash,omitempty"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
	MayHaveApplied bool              `json:"may_have_applied,omitempty"`
	Target         map[string]string `json:"target,omitempty"`
	ArtifactID     string            `json:"artifact_id,omitempty"`
	Files          []FileRef         `json:"files,omitempty"`
	Detail         string            `json:"detail,omitempty"`
	Actor          string            `json:"actor"`
}

// Bounds. They are the safe defaults; config and Options override them.
const (
	// DefaultMaxPlans is the number of stored plan files admitted at once.
	DefaultMaxPlans = 128
	// DefaultMaxPlanBytes is the size of one plan file.
	DefaultMaxPlanBytes = 256 << 10
	// DefaultMaxJournalBytes is the size of the append-only journal file.
	DefaultMaxJournalBytes = 8 << 20
	// DefaultEvidenceRetention is how long a settled plan and its journal
	// history are kept after the plan expiry before deletion.
	DefaultEvidenceRetention = 7 * 24 * time.Hour
)

var (
	// ErrCorrupt means stored state could not be parsed. Callers must surface
	// it; the package never skips a broken record silently.
	ErrCorrupt = errors.New("journal state is corrupt")
	// ErrJournalFull means the journal cannot accept another entry without
	// discarding evidence that is still needed.
	ErrJournalFull = errors.New("journal is at its configured size bound")
)

type Options struct {
	Dir               string
	MaxPlans          int
	MaxPlanBytes      int64
	MaxJournalBytes   int64
	EvidenceRetention time.Duration
	// Now is injectable for deterministic retention tests; nil means time.Now.
	Now func() time.Time
	// AppendHook injects a durable-write failure for fault tests. It runs
	// under the journal lock after the entry is normalized and before the
	// bytes are written; a non-nil error aborts the append. Production leaves
	// it nil.
	AppendHook func(Entry) error
}

type Journal struct {
	dir             string
	mu              sync.Mutex
	path            string
	now             func() time.Time
	maxPlans        int
	maxPlanBytes    int64
	maxJournalBytes int64
	retention       time.Duration
	appendHook      func(Entry) error
}

func Open(dir string) (*Journal, error) {
	return OpenWithOptions(Options{Dir: dir})
}

func OpenWithOptions(opts Options) (*Journal, error) {
	if opts.Dir == "" {
		return nil, errors.New("journal directory is required")
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(opts.Dir, 0o700); err != nil {
		return nil, err
	}
	j := &Journal{
		dir:             opts.Dir,
		path:            filepath.Join(opts.Dir, "journal.jsonl"),
		now:             opts.Now,
		maxPlans:        opts.MaxPlans,
		maxPlanBytes:    opts.MaxPlanBytes,
		maxJournalBytes: opts.MaxJournalBytes,
		retention:       opts.EvidenceRetention,
		appendHook:      opts.AppendHook,
	}
	if j.now == nil {
		j.now = time.Now
	}
	if j.maxPlans <= 0 {
		j.maxPlans = DefaultMaxPlans
	}
	if j.maxPlanBytes <= 0 {
		j.maxPlanBytes = DefaultMaxPlanBytes
	}
	if j.maxJournalBytes <= 0 {
		j.maxJournalBytes = DefaultMaxJournalBytes
	}
	if j.retention <= 0 {
		j.retention = DefaultEvidenceRetention
	}
	j.cleanStaleTemps()
	return j, nil
}

// cleanStaleTemps removes journal rewrite leftovers from a crashed compaction.
// It never touches a temp file younger than an hour, so a concurrent writer in
// another process is safe.
func (j *Journal) cleanStaleTemps() {
	entries, err := os.ReadDir(j.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, ".journal-") || !strings.HasSuffix(name, ".tmp") {
			continue
		}
		info, err := e.Info()
		if err != nil || j.now().Sub(info.ModTime()) < time.Hour {
			continue
		}
		_ = os.Remove(filepath.Join(j.dir, name))
	}
}

func (j *Journal) Dir() string { return j.dir }

// Limits reports the effective bounds for tool output.
func (j *Journal) Limits() map[string]int64 {
	return map[string]int64{
		"max_plans":              int64(j.maxPlans),
		"max_plan_bytes":         j.maxPlanBytes,
		"max_journal_bytes":      j.maxJournalBytes,
		"evidence_retention_sec": int64(j.retention / time.Second),
	}
}

// Append writes one line atomically under a write lock.
func (j *Journal) Append(e Entry) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.appendEntryLocked(e); err != nil {
		return err
	}
	return nil
}

func (j *Journal) appendEntryLocked(e Entry) error {
	e.Schema = 2
	if e.At.IsZero() {
		e.At = j.now().UTC()
	} else {
		e.At = e.At.UTC()
	}
	if e.Actor == "" {
		e.Actor = "operator-local"
	}
	if j.appendHook != nil {
		if err := j.appendHook(e); err != nil {
			return err
		}
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if int64(len(line)) > j.maxJournalBytes {
		return fmt.Errorf("%w: one entry needs %d bytes, limit %d", ErrJournalFull, len(line), j.maxJournalBytes)
	}
	if err := j.ensureRoomLocked(len(line)); err != nil {
		return err
	}
	return j.writeJournalLocked(line)
}

// Entries returns journal entries, oldest first, optionally filtered by plan.
// A malformed record is an error, not a skipped line.
func (j *Journal) Entries(planID string, limit int) ([]Entry, error) {
	entries, _, err := j.entriesFilter(planID, "", limit)
	return entries, err
}

// EntriesWithTotal returns the newest limit matching entries and the total
// number that matched, so a caller can say that older records were omitted.
func (j *Journal) EntriesWithTotal(planID string, limit int) ([]Entry, int, error) {
	return j.entriesFilter(planID, "", limit)
}

// EntriesByMutation returns the records of one mutation attempt, oldest first.
func (j *Journal) EntriesByMutation(mutationID string, limit int) ([]Entry, error) {
	if mutationID == "" {
		return nil, errors.New("mutation id is required")
	}
	entries, _, err := j.entriesFilter("", mutationID, limit)
	return entries, err
}

func (j *Journal) entriesFilter(planID, mutationID string, limit int) ([]Entry, int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	all, err := j.readEntriesLocked()
	if err != nil {
		return nil, 0, err
	}
	var out []Entry
	for _, e := range all {
		if planID != "" && e.PlanID != planID {
			continue
		}
		if mutationID != "" && e.MutationID != mutationID {
			continue
		}
		out = append(out, e)
	}
	total := len(out)
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, total, nil
}

func (j *Journal) readEntriesLocked() ([]Entry, error) {
	f, err := openNoFollow(j.path, os.O_RDONLY, 0)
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
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e Entry
		// Schema is the compatibility switch: v1 lines stay strict, v2 lines
		// tolerate additive fields. Peek first so an unknown v1 field is still
		// refused exactly as before.
		var probe struct {
			Schema int `json:"schema"`
		}
		_ = json.Unmarshal(line, &probe)
		dec := json.NewDecoder(bytes.NewReader(line))
		if probe.Schema < 2 {
			dec.DisallowUnknownFields()
		}
		if err := dec.Decode(&e); err != nil || (e.Operation == "" && e.PlanID == "") {
			return nil, fmt.Errorf("%w: line %d of %s is not a journal entry", ErrCorrupt, lineNo, j.path)
		}
		if !allowedStatuses[e.Status] {
			return nil, fmt.Errorf("%w: line %d of %s has unknown status %q", ErrCorrupt, lineNo, j.path, e.Status)
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (j *Journal) writeJournalLocked(line []byte) error {
	f, err := openNoFollow(j.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(line); err != nil {
		return err
	}
	return f.Sync()
}

// ensureRoomLocked compacts when the journal is at its cap and fails closed
// when the protected evidence alone does not fit.
func (j *Journal) ensureRoomLocked(n int) error {
	st, err := os.Lstat(j.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return fmt.Errorf("%w: journal path is not a regular file", ErrCorrupt)
	}
	if st.Size()+int64(n) <= j.maxJournalBytes {
		return nil
	}
	if err := j.compactLocked(); err != nil {
		return err
	}
	st, err = os.Lstat(j.path)
	if err != nil {
		return err
	}
	if st.Size()+int64(n) > j.maxJournalBytes {
		return fmt.Errorf("%w: %d of %d bytes used, %d more needed; compacting keeps in-flight evidence, so raise journal.max_journal_bytes or reconcile the open plans", ErrJournalFull, st.Size(), j.maxJournalBytes, n)
	}
	return nil
}

// compactLocked rewrites the journal, dropping history that is no longer
// needed. Retention is deterministic:
//
//   - every entry of a plan that is still in flight (running/unknown entry or an
//     apply claim on disk) is kept, in order;
//   - for a plan whose file still exists, the newest entry per (plan, step) is
//     kept so a terminal status is never lost;
//   - orphan history (no plan file) is kept only inside the evidence retention
//     window.
func (j *Journal) compactLocked() error {
	entries, err := j.readEntriesLocked()
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return fmt.Errorf("%w: journal is empty but at its byte cap", ErrJournalFull)
	}
	files, err := j.planFilesLocked()
	if err != nil {
		return err
	}
	claims, err := j.applyClaimsLocked()
	if err != nil {
		return err
	}
	open := openPlans(entries, claims)
	mutations := openMutations(entries)
	cutoff := j.now().UTC().Add(-j.retention)
	keep := make([]Entry, 0, len(entries))
	seen := map[string]bool{}
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		key := e.PlanID + "\x00" + strconv.Itoa(e.StepIndex)
		switch {
		case e.MutationID != "" && mutations[e.MutationID]:
			keep = append(keep, e)
		case open[e.PlanID]:
			keep = append(keep, e)
		case files[e.PlanID]:
			if seen[key] {
				continue
			}
			seen[key] = true
			keep = append(keep, e)
		case !e.At.Before(cutoff):
			keep = append(keep, e)
		}
	}
	for i, k := 0, len(keep)-1; i < k; i, k = i+1, k-1 {
		keep[i], keep[k] = keep[k], keep[i]
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, e := range keep {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	before := 0
	if st, err := os.Stat(j.path); err == nil {
		before = int(st.Size())
	}
	if err := j.replaceJournalLocked(buf.Bytes()); err != nil {
		return err
	}
	if buf.Len() >= before && before > int(j.maxJournalBytes)/2 {
		return fmt.Errorf("%w: compaction freed nothing (%d -> %d bytes); in-flight evidence is all that is left", ErrJournalFull, before, buf.Len())
	}
	return nil
}

func (j *Journal) replaceJournalLocked(raw []byte) error {
	dir := filepath.Dir(j.path)
	f, err := os.CreateTemp(dir, ".journal-*.tmp")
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
	if err := os.Rename(tmp, j.path); err != nil {
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func NewID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand unavailable")
	}
	return hex.EncodeToString(b[:])
}

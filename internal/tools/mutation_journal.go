package tools

// Shared mutation-journal plumbing. Every actual upstream mutation carrier
// funnels through invoke/invokeMultipart; the only exceptions are explicit
// post-send secret artifact handoffs, which are passed to invoke so the journal
// terminal phase records the artifact id and sha256 rather than secret bytes.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/torch817/mcp-gpt-load/internal/client"
	"github.com/torch817/mcp-gpt-load/internal/compat"
	"github.com/torch817/mcp-gpt-load/internal/contracts"
	"github.com/torch817/mcp-gpt-load/internal/instances"
	"github.com/torch817/mcp-gpt-load/internal/journal"
)

// planJournalContext correlates a plan step with the single intent/terminal
// pair written by invoke. Step-level appends are gone; this is how executeStep
// keeps plan_id/step_index without double logging.
type planJournalContext struct {
	PlanID    string
	StepIndex int
	Tool      string
	Trace     *journalTrace
}

// journalTrace records what invoke actually wrote, so changeApply can append
// one failed entry only for a pre-send refusal and never duplicates a terminal.
type journalTrace struct {
	intentWritten   bool
	terminalWritten bool
}

type planJournalKey struct{}

func withPlanJournal(ctx context.Context, planID string, stepIndex int, tool string, trace *journalTrace) context.Context {
	return context.WithValue(ctx, planJournalKey{}, planJournalContext{PlanID: planID, StepIndex: stepIndex, Tool: tool, Trace: trace})
}

func planJournalFrom(ctx context.Context) (planJournalContext, bool) {
	pc, ok := ctx.Value(planJournalKey{}).(planJournalContext)
	return pc, ok
}

// postSend runs after an upstream success and before the applied entry is
// written. It may move secret material into an artifact and must return the
// hash/id to journal; an error means the call is not a success.
type postSend func(*Envelope) (resultHash, artifactID string, err error)

var targetValue = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// sanitizedTarget keeps only allowlisted path ids. Body, query, headers, file
// names and secret values are never recorded.
func sanitizedTarget(op compat.Operation, params map[string]string) map[string]string {
	out := map[string]string{}
	for key, value := range params {
		if !targetValue.MatchString(value) {
			continue
		}
		switch key {
		case "group_id", "credential_id", "stage_id", "request_id":
			out[key] = value
		case "id":
			switch {
			case strings.HasPrefix(op.Path, "/access-keys/"):
				out["access_key_id"] = value
			case strings.HasPrefix(op.Path, "/proxies/"):
				out["proxy_id"] = value
			case strings.HasPrefix(op.Path, "/model-prices/"):
				out["price_id"] = value
			default:
				out["id"] = value
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func multipartFileRefs(mp *client.Multipart) []journal.FileRef {
	if mp == nil {
		return nil
	}
	out := make([]journal.FileRef, 0, len(mp.Files))
	for _, f := range mp.Files {
		sum := sha256.Sum256(f.Bytes)
		out = append(out, journal.FileRef{Name: f.Name, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(f.Bytes))})
	}
	return out
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func journalToolName(op compat.Operation) string {
	if tool := contracts.ToolForOperation(op.ID); tool != "" {
		return tool
	}
	return op.ID
}

func journalKey(op compat.Operation, key string) string {
	if !op.IdemKey {
		return ""
	}
	return key
}

// beginMutation writes the durable intent. It is called after every local gate
// (role/version, destination guard, query clamp, idempotency validation) and
// immediately before the request is sent. A failure means nothing is sent.
func (a *API) beginMutation(ctx context.Context, inst *instances.Instance, op compat.Operation, params map[string]string, idemKey string, files []journal.FileRef) (journal.Entry, string, error) {
	if a.Journal == nil || !op.Write() {
		return journal.Entry{}, "", nil
	}
	mid := journal.NewID()
	e := journal.Entry{
		MutationID:     mid,
		Instance:       inst.ID,
		Tool:           journalToolName(op),
		Operation:      op.ID,
		Status:         journal.StatusIntent,
		Target:         sanitizedTarget(op, params),
		IdempotencyKey: journalKey(op, idemKey),
		Files:          files,
	}
	if pc, ok := planJournalFrom(ctx); ok && pc.PlanID != "" {
		e.PlanID = pc.PlanID
		e.StepIndex = pc.StepIndex
		if pc.Tool != "" {
			// Plan-step entries keep the change-op name as Operation, matching
			// the pre-upgrade journal shape; the upstream operation is already
			// stored in the plan step.
			e.Tool = pc.Tool
			e.Operation = pc.Tool
		}
	}
	if err := a.Journal.Append(e); err != nil {
		return journal.Entry{}, mid, err
	}
	if pc, ok := planJournalFrom(ctx); ok && pc.Trace != nil {
		pc.Trace.intentWritten = true
	}
	return e, mid, nil
}

// finishMutation appends the single terminal phase. It never returns success on
// failure; callers must surface the error.
func (a *API) finishMutation(ctx context.Context, base journal.Entry, status journal.Status, errorCode, resultHash, artifactID string, mayHaveApplied bool) error {
	if base.MutationID == "" || a.Journal == nil {
		return nil
	}
	base.Status = status
	base.ErrorCode = errorCode
	base.ResultHash = resultHash
	base.ArtifactID = artifactID
	base.MayHaveApplied = mayHaveApplied
	if err := a.Journal.Append(base); err != nil {
		return err
	}
	if pc, ok := planJournalFrom(ctx); ok && pc.Trace != nil {
		pc.Trace.terminalWritten = true
	}
	return nil
}

func journalErrorCode(err error) string {
	if errors.Is(err, journal.ErrJournalFull) {
		return "JOURNAL_FULL"
	}
	return AsToolError(err).Code
}

func journalIntentFailure(op compat.Operation, mid string, err error) error {
	return &ToolError{
		Code:    "JOURNAL_WRITE_FAILED",
		Message: "the mutation intent could not be recorded durably, so nothing was sent; treat the operation as not attempted and inspect the journal before retrying",
		Details: mustJSON(map[string]any{
			"operation":     op.ID,
			"mutation_id":   mid,
			"journal_error": journalErrorCode(err),
		}),
	}
}

func journalTerminalFailure(op compat.Operation, mid string, mayHaveApplied bool, err error) error {
	details := map[string]any{
		"operation":        op.ID,
		"mutation_id":      mid,
		"may_have_applied": mayHaveApplied,
		"journal_error":    journalErrorCode(err),
	}
	return &ToolError{
		Code:      "OUTCOME_UNKNOWN",
		Message:   "the request was sent but its terminal journal record could not be written; the local evidence is incomplete, so this is not success and is not safely retryable",
		Details:   mustJSON(details),
		Retryable: false,
	}
}

// mutationFailurePhase classifies a failed send exactly like writeFailure:
// definite refusals are failed, ambiguous transport/5xx outcomes are unknown.
func mutationFailurePhase(op compat.Operation, err error) (journal.Status, string, bool) {
	code := AsToolError(err).Code
	if !op.AmbiguousWrite() {
		return journal.StatusFailed, code, false
	}
	var ce *client.Error
	if !errors.As(err, &ce) || !ce.Ambiguous() {
		return journal.StatusFailed, code, false
	}
	return journal.StatusUnknown, code, true
}

// attachMutationID merges the mutation id (and optional may-have-applied flag)
// into a tool error's details. It never adds a secret or an upstream message.
func attachMutationID(err error, mid string, mayHaveApplied bool) error {
	if mid == "" {
		return err
	}
	te := AsToolError(err)
	details := map[string]any{}
	if len(te.Details) > 0 {
		_ = json.Unmarshal(te.Details, &details)
	}
	details["mutation_id"] = mid
	if mayHaveApplied {
		details["may_have_applied"] = true
	}
	te.Details = mustJSON(details)
	return te
}

// Package tools exposes the typed MCP tool surface.
//
// Every tool maps to a registry operation (internal/contracts binding table),
// resolves an operator-configured instance and returns the common envelope:
// instance, operation, observation time, provenance, effect and data.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/artifacts"
	"github.com/torch817/mcp-gpt-load/internal/client"
	"github.com/torch817/mcp-gpt-load/internal/compat"
	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/instances"
	"github.com/torch817/mcp-gpt-load/internal/journal"
	"github.com/torch817/mcp-gpt-load/internal/policy"
)

// API is the dependency bundle shared by all tools.
type API struct {
	Config    config.Config
	Instances *instances.Manager
	Policy    *policy.Policy
	Artifacts *artifacts.Store
	Journal   *journal.Journal
	Version   string
	StartedAt time.Time
}

type Options struct {
	Config    config.Config
	Instances *instances.Manager
	Policy    *policy.Policy
	Artifacts *artifacts.Store
	Journal   *journal.Journal
	Version   string
}

func New(opts Options) *API {
	return &API{
		Config:    opts.Config,
		Instances: opts.Instances,
		Policy:    opts.Policy,
		Artifacts: opts.Artifacts,
		Journal:   opts.Journal,
		Version:   opts.Version,
		StartedAt: time.Now().UTC(),
	}
}

// Pagination mirrors the upstream collection envelope.
type Pagination struct {
	Page       int64 `json:"page"`
	PageSize   int64 `json:"page_size"`
	TotalItems int64 `json:"total_items"`
	TotalPages int64 `json:"total_pages"`
}

// Completeness states what is known about coverage of the returned data.
type Completeness struct {
	Scope       string   `json:"scope,omitempty"`
	Interval    string   `json:"interval,omitempty"`
	Records     int64    `json:"records,omitempty"`
	Partial     bool     `json:"partial"`
	Missing     bool     `json:"missing,omitempty"`
	Truncated   bool     `json:"truncated,omitempty"`
	DataQuality []string `json:"data_quality,omitempty"`
}

// Envelope is the common result of every tool.
//
// Report is deliberately absent: the only structured analytics document is
// UsageReportOut.Report, which is actually populated. An earlier dead
// Envelope.Report field cost 84 copies of the 8.6 KB analytics.Report schema in
// every tools/list (721 KB of discovery traffic) while never being assigned.
type Envelope struct {
	InstanceID      string            `json:"instance_id"`
	Operation       string            `json:"operation"`
	ObservedAt      string            `json:"observed_at"`
	UpstreamVersion string            `json:"upstream_version,omitempty"`
	Provenance      string            `json:"provenance"`
	Effect          string            `json:"effect"`
	Key             string            `json:"idempotency_key,omitempty"`
	Data            any               `json:"data,omitempty"`
	Pagination      *Pagination       `json:"pagination,omitempty"`
	Completeness    *Completeness     `json:"completeness,omitempty"`
	Warnings        []string          `json:"warnings,omitempty"`
	Readback        any               `json:"readback,omitempty"`
	Artifact        *artifacts.Meta   `json:"artifact,omitempty"`
	Computed        any               `json:"computed,omitempty"`
	Meta            map[string]string `json:"meta,omitempty"`

	// dataRaw keeps the exact upstream bytes so typed decoding never round-trips
	// through float64. It is not marshalled itself.
	dataRaw json.RawMessage
}

// SetData stores both the exact bytes and the protocol value. Numbers are kept
// as json.Number so large nano-USD integers survive structuredContent.
func (e *Envelope) SetData(raw json.RawMessage) {
	e.dataRaw = raw
	e.Data = decodeAny(raw)
}

// RawData returns the exact upstream bytes for typed decoding.
func (e Envelope) RawData() json.RawMessage {
	if e.dataRaw != nil {
		return e.dataRaw
	}
	if e.Data == nil {
		return nil
	}
	encoded, err := json.Marshal(e.Data)
	if err != nil {
		return nil
	}
	return encoded
}

// SetReadback stores exact bytes for the optional post-mutation readback.
func (e *Envelope) SetReadback(raw json.RawMessage) {
	e.Readback = decodeAny(raw)
}

func decodeAny(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil
	}
	return v
}

// ToolError is a business failure with a stable code, returned as an MCP tool
// error (isError=true) rather than a protocol error.
type ToolError struct {
	Code              string          `json:"code"`
	Message           string          `json:"message"`
	Details           json.RawMessage `json:"details,omitempty"`
	Retryable         bool            `json:"retryable"`
	RetryAfterSeconds int             `json:"retry_after_seconds,omitempty"`
}

func (e *ToolError) Error() string { return e.Code + ": " + e.Message }

func toolErr(code, format string, args ...any) *ToolError {
	return &ToolError{Code: code, Message: fmt.Sprintf(format, args...), Retryable: false}
}

// AsToolError converts internal error types into stable tool errors.
func AsToolError(err error) *ToolError {
	if err == nil {
		return nil
	}
	var te *ToolError
	if errors.As(err, &te) {
		return te
	}
	var d *policy.Denial
	if errors.As(err, &d) {
		return &ToolError{Code: d.Code, Message: d.Message}
	}
	var ce *client.Error
	if errors.As(err, &ce) {
		out := &ToolError{Code: ce.Code, Message: ce.Message, RetryAfterSeconds: ce.RetryAfterSeconds}
		out.Retryable = ce.Code == "UPSTREAM_UNAVAILABLE" || ce.Code == "UPSTREAM_TIMEOUT"
		if len(ce.Data) > 0 && ce.Code != "UPSTREAM_AUTH_FAILED" {
			out.Details = ce.Data
		}
		return out
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &ToolError{Code: "UPSTREAM_TIMEOUT", Message: "request deadline exceeded", Retryable: true}
	}
	if errors.Is(err, context.Canceled) {
		return &ToolError{Code: "CANCELLED", Message: "request cancelled"}
	}
	return &ToolError{Code: "INTERNAL", Message: err.Error()}
}

// add registers a typed tool and converts handler errors into isError results
// with a stable JSON error body.
func add[In, Out any](s *mcp.Server, t *mcp.Tool, fn func(context.Context, In) (Out, error)) {
	mcp.AddTool(s, t, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		out, err := fn(ctx, in)
		if err != nil {
			var zero Out
			te := AsToolError(err)
			body, _ := json.Marshal(te)
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
			}, zero, nil
		}
		return nil, out, nil
	})
}

func readOnly() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)}
}

func mutating(destructive, idempotent bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: ptr(destructive),
		IdempotentHint:  idempotent,
		OpenWorldHint:   ptr(false),
	}
}

func probing() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: ptr(false), OpenWorldHint: ptr(true)}
}

func ptr[T any](v T) *T { return &v }

// prepare resolves the instance and applies every pre-flight gate.
func (a *API) prepare(ctx context.Context, instanceID, opID string) (*instances.Instance, compat.Operation, string, error) {
	inst, err := a.Instances.Resolve(instanceID)
	if err != nil {
		return nil, compat.Operation{}, "", toolErr("INSTANCE_NOT_FOUND", "%s", err.Error())
	}
	if !inst.Ready() {
		return nil, compat.Operation{}, "", toolErr("INSTANCE_NOT_READY", "instance %q is not usable: %s", inst.ID, inst.LoadErr)
	}
	op, ok := compat.Lookup(opID)
	if !ok {
		return nil, compat.Operation{}, "", toolErr("UNKNOWN_OPERATION", "operation %q is not in the %s registry", opID, compat.Release)
	}
	if op.Retired {
		return nil, compat.Operation{}, "", toolErr("RETIRED_ROUTE", "%s is retired in %s; use the settings/channel/models subroutes", opID, compat.Release)
	}
	version, status, versionErr := a.Instances.Version(ctx, inst)
	if err := a.Policy.Authorize(op, status); err != nil {
		return nil, compat.Operation{}, "", err
	}
	return inst, op, version + "\x00" + versionErr, nil
}

func splitVersion(packed string) (version, warning string) {
	for i := 0; i < len(packed); i++ {
		if packed[i] == 0 {
			return packed[:i], packed[i+1:]
		}
	}
	return packed, ""
}

func (a *API) newEnvelope(inst *instances.Instance, op compat.Operation, resp *client.Response, packedVersion string) *Envelope {
	version, versionErr := splitVersion(packedVersion)
	env := &Envelope{
		InstanceID:      inst.ID,
		Operation:       op.ID,
		ObservedAt:      resp.ObservedAt.Format(time.RFC3339Nano),
		UpstreamVersion: version,
		Provenance:      "native_api",
		Effect:          string(op.Effect),
		Data:            decodeAny(resp.Data),
		Key:             resp.Idempotency,
		Meta:            map[string]string{"base_url_host": hostOf(inst.BaseURL)},
		dataRaw:         resp.Data,
	}
	if versionErr != "" {
		env.Warnings = append(env.Warnings, "version probe failed: "+versionErr)
	}
	return env
}

// invoke executes one upstream operation with policy and version gates.
func (a *API) invoke(ctx context.Context, instanceID, opID string, params map[string]string, query url.Values, body any, idemKey string) (*instances.Instance, *Envelope, error) {
	return a.invokeWithPost(ctx, instanceID, opID, params, query, body, idemKey, nil)
}

// invokeWithPost is the single mutation boundary. It writes a durable intent
// immediately before the request is sent, then exactly one terminal phase
// (applied/failed/unknown). Reads and readbacks take the same path but are not
// journaled. postSend lets a secret carrier store its artifact before the
// applied entry, so the journal records the artifact id/sha256 rather than
// secret bytes.
func (a *API) invokeWithPost(ctx context.Context, instanceID, opID string, params map[string]string, query url.Values, body any, idemKey string, post postSend) (*instances.Instance, *Envelope, error) {
	inst, op, packed, err := a.prepare(ctx, instanceID, opID)
	if err != nil {
		return nil, nil, err
	}
	if err := a.guardBodyTargets(ctx, inst.ID, body); err != nil {
		return nil, nil, err
	}
	if query == nil {
		query = url.Values{}
	}
	a.clampQuery(query)
	base, mid, jerr := a.beginMutation(ctx, inst, op, params, idemKey, nil)
	if jerr != nil {
		return nil, nil, journalIntentFailure(op, mid, jerr)
	}
	resp, err := inst.Client.Do(ctx, client.Call{Op: op, Params: params, Query: query, Body: body, IdempotencyKey: idemKey, NoRetry: op.Probe()})
	if err != nil {
		status, code, may := mutationFailurePhase(op, err)
		if base.MutationID != "" {
			if terr := a.finishMutation(ctx, base, status, code, "", "", may); terr != nil {
				return nil, nil, journalTerminalFailure(op, mid, may, terr)
			}
		}
		return nil, nil, attachMutationID(a.writeFailure(op, idemKey, err), mid, may)
	}
	env := a.newEnvelope(inst, op, resp, packed)
	if mid != "" {
		env.Meta = mergeMeta(env.Meta, map[string]string{"mutation_id": mid})
	}
	resultHash, artifactID := "", ""
	if post != nil {
		resultHash, artifactID, err = post(env)
		if err != nil {
			code := AsToolError(err).Code
			if base.MutationID != "" {
				if terr := a.finishMutation(ctx, base, journal.StatusFailed, code, "", artifactID, true); terr != nil {
					return nil, nil, journalTerminalFailure(op, mid, true, terr)
				}
			}
			return nil, nil, attachMutationID(err, mid, true)
		}
	}
	if base.MutationID != "" {
		if resultHash == "" {
			resultHash = hashBytes(resp.Data)
		}
		if terr := a.finishMutation(ctx, base, journal.StatusApplied, "", resultHash, artifactID, false); terr != nil {
			return nil, nil, journalTerminalFailure(op, mid, true, terr)
		}
	}
	return inst, env, nil
}

// invokeMultipart executes one multipart upload (credential stage imports).
// The journal stores file names, sizes and sha256s only, never file bytes.
func (a *API) invokeMultipart(ctx context.Context, instanceID, opID string, mp *client.Multipart) (*Envelope, error) {
	inst, op, packed, err := a.prepare(ctx, instanceID, opID)
	if err != nil {
		return nil, err
	}
	if err := a.guardMultipartTargets(ctx, inst.ID, mp); err != nil {
		return nil, err
	}
	var params map[string]string
	if mp != nil {
		params = sanitizedTarget(op, mp.Fields)
	}
	base, mid, jerr := a.beginMutation(ctx, inst, op, params, "", multipartFileRefs(mp))
	if jerr != nil {
		return nil, journalIntentFailure(op, mid, jerr)
	}
	resp, err := inst.Client.Do(ctx, client.Call{Op: op, Multipart: mp, NoRetry: true})
	if err != nil {
		status, code, may := mutationFailurePhase(op, err)
		if base.MutationID != "" {
			if terr := a.finishMutation(ctx, base, status, code, "", "", may); terr != nil {
				return nil, journalTerminalFailure(op, mid, may, terr)
			}
		}
		return nil, attachMutationID(a.writeFailure(op, "", err), mid, may)
	}
	env := a.newEnvelope(inst, op, resp, packed)
	if mid != "" {
		env.Meta = mergeMeta(env.Meta, map[string]string{"mutation_id": mid})
		if terr := a.finishMutation(ctx, base, journal.StatusApplied, "", hashBytes(resp.Data), "", false); terr != nil {
			return nil, journalTerminalFailure(op, mid, true, terr)
		}
	}
	return env, nil
}

// writeFailure normalizes a failed write that may still have committed
// upstream. A transport failure, a 5xx/408 answer or an undecodable success
// response cannot prove the write did not land, so it is reported as a
// non-retryable OUTCOME_UNKNOWN that names the operation and, where the route
// documents an Idempotency-Key, the key that was actually sent. A retrying
// caller can then replay that key instead of repeating the intent under a new
// one, which is what created duplicate objects. Routes without a key say so and
// require a readback. Definite refusals (4xx, request-level errors) keep their
// original code and stay non-retryable.
func (a *API) writeFailure(op compat.Operation, key string, err error) error {
	if !op.AmbiguousWrite() {
		return err
	}
	var ce *client.Error
	if !errors.As(err, &ce) || !ce.Ambiguous() {
		return err
	}
	details := map[string]any{
		"operation":        op.ID,
		"effect":           string(op.Effect),
		"cause":            ce.Code,
		"may_have_applied": true,
	}
	if ce.Status > 0 {
		details["http_status"] = ce.Status
	}
	if op.IdemKey && key != "" {
		details["idempotency_key"] = key
		details["retry"] = "reuse this idempotency_key with the identical body (rc.67 replays the stored result) or read the resource back before retrying; a new key repeats the intent"
	} else {
		details["retry"] = "read the affected resource back before retrying; this route has no Idempotency-Key, so a repeated request can duplicate the effect"
	}
	return &ToolError{
		Code:      "OUTCOME_UNKNOWN",
		Message:   "the request was sent but no usable response arrived; GPT Load may have committed it, so the outcome is unknown and this failure is not safely retryable on its own",
		Details:   mustJSON(details),
		Retryable: false,
	}
}

func (a *API) clampQuery(q url.Values) {
	for _, key := range []string{"page_size", "limit"} {
		raw := q.Get(key)
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			continue
		}
		if key == "page_size" && n > a.Config.Limits.MaxPageSize {
			q.Set(key, strconv.Itoa(a.Config.Limits.MaxPageSize))
		}
		if key == "limit" && n > a.Config.Limits.MaxRows {
			q.Set(key, strconv.Itoa(a.Config.Limits.MaxRows))
		}
	}
	if raw := q.Get("page"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n < 1 {
			q.Set("page", "1")
		}
	}
}

func hostOf(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return u.Host
}

// decode unmarshals the envelope data into a typed value.
func decode[T any](env *Envelope) (T, error) {
	var out T
	if env == nil || len(env.RawData()) == 0 {
		return out, toolErr("EMPTY_RESPONSE", "upstream returned no data")
	}
	if err := json.Unmarshal(env.RawData(), &out); err != nil {
		return out, toolErr("RESPONSE_SHAPE", "upstream response does not match the %s contract: %s", compat.Release, err.Error())
	}
	return out, nil
}

// read runs a read operation and decodes the payload.
func (a *API) read(ctx context.Context, instanceID, opID string, params map[string]string, query url.Values) (*Envelope, error) {
	_, env, err := a.invoke(ctx, instanceID, opID, params, query, nil, "")
	if err != nil {
		return nil, err
	}
	return env, nil
}

// mutate runs a mutation and optionally reads the object back.
func (a *API) mutate(ctx context.Context, instanceID, opID string, params map[string]string, body any, idemKey string, readbackOp string, readbackParams map[string]string) (*Envelope, error) {
	_, env, err := a.invoke(ctx, instanceID, opID, params, nil, body, idemKey)
	if err != nil {
		return nil, err
	}
	if readbackOp != "" {
		rb, rbErr := a.read(ctx, instanceID, readbackOp, readbackParams, nil)
		if rbErr != nil {
			env.Warnings = append(env.Warnings, "readback failed: "+AsToolError(rbErr).Code)
		} else {
			env.SetReadback(rb.RawData())
			env.Warnings = append(env.Warnings, "readback observed after the mutation; it is not an atomic verification")
		}
	}
	return env, nil
}

// idemKeyFor returns the caller-supplied key when valid, otherwise a fresh one
// for operations that require it.
func idemKeyFor(op compat.Operation, provided string) (string, error) {
	if !op.IdemKey {
		return "", nil
	}
	if provided == "" {
		return client.NewIdempotencyKey(), nil
	}
	if !client.IsCanonicalUUIDv4(provided) {
		return "", toolErr("INVALID_IDEMPOTENCY_KEY", "idempotency_key must be a canonical lowercase UUID v4")
	}
	return provided, nil
}

func uintParam(name string, v uint64) (string, error) {
	if v == 0 || v > math.MaxUint32 {
		return "", toolErr("INVALID_PARAMETER", "%s must be a positive 32-bit integer", name)
	}
	return strconv.FormatUint(v, 10), nil
}

func requireNonEmpty(name, v string) error {
	if strings.TrimSpace(v) == "" {
		return toolErr("INVALID_PARAMETER", "%s must not be empty", name)
	}
	return nil
}

// collectionCompleteness states what a collection page actually covers. A page
// of a multi-page collection is never "complete", and an upstream page_size
// that differs from the request is reported instead of assumed away.
func collectionCompleteness(scope string, records int, p Pagination, requestedPageSize int) *Completeness {
	c := &Completeness{Scope: scope, Records: int64(records)}
	if p.Page == 0 && p.PageSize == 0 && p.TotalItems == 0 && p.TotalPages == 0 && records > 0 {
		c.Partial = true
		c.DataQuality = append(c.DataQuality,
			"the response carried no pagination member; coverage cannot be established, so this is not claimed as the whole collection")
		return c
	}
	if p.TotalPages > 1 {
		c.Partial = true
		c.Truncated = p.Page < p.TotalPages
		c.DataQuality = append(c.DataQuality, fmt.Sprintf(
			"page %d of %d (total_items %d); this is one page of a paginated collection, not the whole set",
			p.Page, p.TotalPages, p.TotalItems))
		if p.Page > p.TotalPages {
			c.DataQuality = append(c.DataQuality, "the requested page is beyond total_pages; the item list is empty")
		}
		if !c.Truncated && p.TotalItems > 0 && p.PageSize > 0 && int64(records) < p.PageSize {
			c.DataQuality = append(c.DataQuality, "this is the last page and carries fewer than page_size items")
		}
	}
	if requestedPageSize > 0 && p.PageSize > 0 && int(p.PageSize) != requestedPageSize {
		c.Partial = true
		if int(p.PageSize) < requestedPageSize {
			c.Truncated = true
		}
		c.DataQuality = append(c.DataQuality, fmt.Sprintf(
			"requested page_size %d, upstream reported page_size %d", requestedPageSize, p.PageSize))
	}
	return c
}

func pageQuery(page, pageSize int, maxPageSize int, filters map[string]string) url.Values {
	q := url.Values{}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	if pageSize > 0 {
		if maxPageSize > 0 && pageSize > maxPageSize {
			pageSize = maxPageSize
		}
		q.Set("page_size", strconv.Itoa(pageSize))
	}
	for k, v := range filters {
		if v != "" {
			q.Set(k, v)
		}
	}
	return q
}

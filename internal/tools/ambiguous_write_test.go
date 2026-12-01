package tools

// Regressions for D1: a direct mutation whose response is lost after the write
// committed reported `retryable: true` with a hidden auto-generated
// Idempotency-Key, so an agent retry created a second object. The invariant:
// an ambiguous write is never advertised as safely retryable; a supported key
// is reported so a retry can replay; a route without a key demands readback.
// Synthetic fakeapi only (DropTimes runs the handler and then closes the
// connection: timeout-after-commit).

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
)

// ambiguousDetails is the stable detail shape of an OUTCOME_UNKNOWN error.
type ambiguousDetails struct {
	Operation      string `json:"operation"`
	Effect         string `json:"effect"`
	Cause          string `json:"cause"`
	HTTPStatus     int    `json:"http_status"`
	MayHaveApplied bool   `json:"may_have_applied"`
	IdempotencyKey string `json:"idempotency_key"`
	Retry          string `json:"retry"`
}

func decodeAmbiguous(t *testing.T, err error) (*ToolError, ambiguousDetails) {
	t.Helper()
	if err == nil {
		t.Fatal("mutation error is nil; a lost response must be an error")
	}
	te := AsToolError(err)
	if te.Code != "OUTCOME_UNKNOWN" {
		t.Fatalf("code = %s (%s), want OUTCOME_UNKNOWN", te.Code, te.Message)
	}
	if te.Retryable {
		t.Fatal("an ambiguous write must not be advertised as retryable")
	}
	var d ambiguousDetails
	if err := json.Unmarshal(te.Details, &d); err != nil {
		t.Fatalf("details are not the documented shape: %s", te.Details)
	}
	if d.Operation == "" || d.Effect == "" || d.Cause == "" || !d.MayHaveApplied || d.Retry == "" {
		t.Fatalf("details lost operation/effect/cause/retry: %s", te.Details)
	}
	return te, d
}

// A committed create whose response is lost must report the key it used and be
// non-retryable; retrying with that key must replay, not duplicate.
func TestMutationTimeoutAfterCommitIsNotRetryable(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	// More than the client retry budget in case net/http retries a request it
	// knows was not written; a POST must still be sent exactly once.
	h.fake.DropTimes["POST /api/groups"] = 3
	before := len(h.fake.Recorded())
	args := GroupCreateIn{Name: "gamma", ChannelID: "openai", ConnectionType: "api_key",
		Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}}}

	_, err := h.api.groupCreate(h.ctx(), args)
	_, details := decodeAmbiguous(t, err)
	if !strings.Contains(details.Retry, "idempotency_key") && !strings.Contains(details.Retry, "Idempotency-Key") {
		t.Fatalf("retry guidance does not require the key: %q", details.Retry)
	}
	if details.IdempotencyKey == "" {
		t.Fatalf("the auto-generated key was not reported: %s", err)
	}

	// net/http may replay a request that carries an Idempotency-Key after a
	// broken reused connection. Any replay carries the same key, which is why
	// the replay below must not duplicate; count only to prove it was sent.
	posts := 0
	for _, r := range h.fake.Recorded()[before:] {
		if r.Method == "POST" && r.Path == "/api/groups" {
			posts++
		}
	}
	if posts == 0 {
		t.Fatal("no create request reached the upstream")
	}
	if got := h.fake.GroupCount(); got != 3 {
		t.Fatalf("upstream groups = %d, want 3 (the first create really committed)", got)
	}

	// A retry is only safe with the reported key. It must replay the stored
	// result instead of creating a second group. Stop dropping responses first:
	// the drop hook matches every attempt, including this deliberate replay.
	delete(h.fake.DropTimes, "POST /api/groups")
	args.IdempotencyKey = details.IdempotencyKey
	replay := mustOK(t)(h.api.groupCreate(h.ctx(), args))
	var created struct {
		GroupID uint64 `json:"group_id"`
	}
	if err := json.Unmarshal(replay.RawData(), &created); err != nil || created.GroupID == 0 {
		t.Fatalf("replay response %s", replay.Data)
	}
	if got := h.fake.GroupCount(); got != 3 {
		t.Fatalf("reusing the reported key created a duplicate group: %d groups", got)
	}
}

// A lost response on a route without an Idempotency-Key (PUT) must say so and
// require a readback; it must never imply a key exists.
func TestMutationWithoutIdempotencyRouteRequiresReadback(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	h.fake.DropTimes["PUT /api/groups/1/settings"] = 3
	before := len(h.fake.Recorded())

	_, err := h.api.groupSettingsUpdate(h.ctx(), GroupSettingsUpdateIn{GroupID: 1, Priority: ptr(int32(5))})
	_, details := decodeAmbiguous(t, err)
	if details.IdempotencyKey != "" {
		t.Fatalf("a route without an Idempotency-Key reported one: %s", err)
	}
	if !strings.Contains(strings.ToLower(details.Retry), "read") {
		t.Fatalf("retry guidance does not require a readback: %q", details.Retry)
	}
	if got, ok := h.fake.GroupPriority(1); !ok || got != 5 {
		t.Fatalf("upstream priority = %d (present=%v), want 5 (the write really committed)", got, ok)
	}
	puts := 0
	for _, r := range h.fake.Recorded()[before:] {
		if r.Method == "PUT" && r.Path == "/api/groups/1/settings" {
			puts++
		}
	}
	if puts != 1 {
		t.Fatalf("ambiguous PUT sent %d requests, want exactly 1", puts)
	}
}

// A definite upstream refusal is not ambiguous: the original code and the
// non-retryable flag survive, and no key is invented.
func TestMutationDefiniteRefusalStaysDefinite(t *testing.T) {
	for _, status := range []int{403, 422} {
		h := newHarness(t, config.RoleOperator, false)
		h.fake.FailOnce["POST /groups"] = status
		_, err := h.api.groupCreate(h.ctx(), GroupCreateIn{Name: "gamma", ChannelID: "openai",
			ConnectionType: "api_key", Models: []GroupModelIn{}})
		if err == nil {
			t.Fatalf("status %d: create succeeded", status)
		}
		te := AsToolError(err)
		// The fake labels its injected failures; the point is that a 4xx is not
		// reclassified as an ambiguous write.
		if te.Code != "INJECTED_FAILURE" {
			t.Fatalf("status %d: code = %s, want the upstream code INJECTED_FAILURE", status, te.Code)
		}
		if te.Retryable {
			t.Fatalf("status %d: a definite refusal was marked retryable", status)
		}
	}
}

// A 5xx from a mutation is ambiguous even though the server answered: it may
// have committed before failing. It must not be advertised as retryable.
func TestMutationServerErrorIsAmbiguous(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	h.fake.FailOnce["POST /groups"] = 500
	_, err := h.api.groupCreate(h.ctx(), GroupCreateIn{Name: "gamma", ChannelID: "openai",
		ConnectionType: "api_key", Models: []GroupModelIn{}})
	_, details := decodeAmbiguous(t, err)
	if details.Cause != "INJECTED_FAILURE" || details.HTTPStatus != 500 {
		t.Fatalf("details = %+v, want cause=INJECTED_FAILURE http_status=500", details)
	}
}

// Reads keep their bounded retry and are never reclassified as write outcomes:
// the write rule must not leak into the read path.
func TestReadFailureStillRetried(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.FailQueue["GET /groups"] = []int{503, 503, 503}
	before := len(h.fake.Recorded())
	_, err := h.api.groupsList(h.ctx(), GroupsListIn{})
	if err == nil {
		t.Fatal("read succeeded despite the injected 503s")
	}
	if code := codeOf(err); code == "OUTCOME_UNKNOWN" {
		t.Fatalf("read failure was reclassified as a write outcome: %v", err)
	}
	gets := 0
	for _, r := range h.fake.Recorded()[before:] {
		if r.Method == "GET" && r.Path == "/api/groups" {
			gets++
		}
	}
	if gets < 2 {
		t.Fatalf("read sent %d requests; the bounded read retry was lost", gets)
	}
}

// The multipart credential import is a mutation too: ambiguous transport
// failures must not be presented as retryable and must not be auto-retried.
func TestMultipartMutationAmbiguity(t *testing.T) {
	h := newHarness(t, config.RoleOperator, false)
	h.fake.DropTimes["POST /api/credential-stages/import"] = 3
	before := len(h.fake.Recorded())
	_, err := h.api.stageImport(h.ctx(), StageImportIn{
		ChannelID: "openai", Content: "sk-synthetic-not-a-real-credential",
	})
	_, details := decodeAmbiguous(t, err)
	if details.IdempotencyKey != "" {
		t.Fatalf("a multipart import reported an idempotency key: %s", err)
	}
	posts := 0
	for _, r := range h.fake.Recorded()[before:] {
		if r.Method == "POST" && r.Path == "/api/credential-stages/import" {
			posts++
		}
	}
	if posts != 1 {
		t.Fatalf("ambiguous multipart import sent %d requests, want exactly 1", posts)
	}
}

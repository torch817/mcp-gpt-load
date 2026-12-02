package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/torch817/mcp-gpt-load/internal/compat"
)

func newClient(t *testing.T, url string) *Client {
	t.Helper()
	c, err := New(Options{BaseURL: url, AuthKey: "secret-token", Timeout: 2 * time.Second, MaxResponseBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEnvelopeDecoding(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			t.Errorf("missing bearer token")
		}
		json.NewEncoder(w).Encode(map[string]any{"code": 200, "message": "ok", "data": map[string]any{"version": "2.0.0-rc.67"}})
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)
	resp, err := c.Do(context.Background(), Call{Op: compat.MustLookup("control.system.info")})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(resp.Data, &got); err != nil {
		t.Fatal(err)
	}
	if got["version"] != "2.0.0-rc.67" {
		t.Fatalf("unexpected data %v", got)
	}
}

func TestErrorMappingAndNoRetryOnAuth(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(401)
		json.NewEncoder(w).Encode(map[string]any{"code": "UNAUTHORIZED", "message": "bad token", "data": map[string]any{"retry_after_seconds": 30}})
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)
	_, err := c.Do(context.Background(), Call{Op: compat.MustLookup("control.groups.list")})
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("expected *Error, got %T", err)
	}
	if ce.Code != "UNAUTHORIZED" || ce.Status != 401 {
		t.Fatalf("unexpected error %+v", ce)
	}
	if ce.RetryAfterSeconds != 30 {
		t.Fatalf("retry_after_seconds not surfaced: %+v", ce)
	}
	if calls != 1 {
		t.Fatalf("auth failures must not be retried, calls=%d", calls)
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatal("error leaked the auth token")
	}
}

func TestReadRetryIsBounded(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(503)
		json.NewEncoder(w).Encode(map[string]any{"code": "UNAVAILABLE", "message": "try later"})
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)
	_, err := c.Do(context.Background(), Call{Op: compat.MustLookup("control.groups.list")})
	if err == nil {
		t.Fatal("expected failure")
	}
	if calls != 3 {
		t.Fatalf("expected 1 attempt + 2 retries, got %d", calls)
	}
}

func TestMutationIsNeverRetried(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(503)
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)
	_, err := c.Do(context.Background(), Call{
		Op: compat.MustLookup("control.groups.delete"), Params: map[string]string{"group_id": "1"},
	})
	if err == nil {
		t.Fatal("expected failure")
	}
	if calls != 1 {
		t.Fatalf("mutations must not be retried, calls=%d", calls)
	}
}

func TestIdempotencyKeyRules(t *testing.T) {
	var sawHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawHeader = r.Header.Get("Idempotency-Key")
		json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{}})
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)

	// Required route without a key: refused before any request.
	_, err := c.Do(context.Background(), Call{Op: compat.MustLookup("control.access-keys.create"), Body: map[string]any{"name": "x"}})
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != "IDEMPOTENCY_KEY_REQUIRED" {
		t.Fatalf("expected IDEMPOTENCY_KEY_REQUIRED, got %v", err)
	}
	if sawHeader != "" {
		t.Fatal("no request should have been sent")
	}

	// Malformed key rejected locally.
	_, err = c.Do(context.Background(), Call{Op: compat.MustLookup("control.access-keys.create"), Body: map[string]any{"name": "x"}, IdempotencyKey: "not-a-uuid"})
	if !errors.As(err, &ce) || ce.Code != "INVALID_IDEMPOTENCY_KEY" {
		t.Fatalf("expected INVALID_IDEMPOTENCY_KEY, got %v", err)
	}

	// Valid key is sent.
	key := NewIdempotencyKey()
	if !IsCanonicalUUIDv4(key) {
		t.Fatalf("generated key %q is not canonical UUID v4", key)
	}
	if _, err := c.Do(context.Background(), Call{Op: compat.MustLookup("control.access-keys.create"), Body: map[string]any{"name": "x"}, IdempotencyKey: key}); err != nil {
		t.Fatal(err)
	}
	if sawHeader != key {
		t.Fatalf("expected header %q, got %q", key, sawHeader)
	}

	// Non-idempotent route: the header is dropped rather than implying a guarantee.
	sawHeader = "unset"
	if _, err := c.Do(context.Background(), Call{Op: compat.MustLookup("control.groups.settings.update"),
		Params: map[string]string{"group_id": "1"}, Body: map[string]any{"enabled": true}, IdempotencyKey: key}); err != nil {
		t.Fatal(err)
	}
	if sawHeader != "" {
		t.Fatalf("idempotency key must not be sent on a non-idempotent route, got %q", sawHeader)
	}
}

func TestCrossOriginRedirectIsRefused(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("request reached the foreign origin")
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)
	_, err := c.Do(context.Background(), Call{Op: compat.MustLookup("control.health")})
	if err == nil {
		t.Fatal("expected redirect refusal")
	}
	if !strings.Contains(err.Error(), "cross-origin") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestResponseSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"code":200,"data":"` + strings.Repeat("x", 4096) + `"}`))
	}))
	defer srv.Close()
	c, err := New(Options{BaseURL: srv.URL, AuthKey: "t", MaxResponseBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Do(context.Background(), Call{Op: compat.MustLookup("control.health")})
	var ce *Error
	if !errors.As(err, &ce) || ce.Code != "RESPONSE_TOO_LARGE" {
		t.Fatalf("expected RESPONSE_TOO_LARGE, got %v", err)
	}
}

func TestSuccessWithStringErrorCodeIsRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"code": "INTERNAL", "message": "boom"})
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)
	_, err := c.Do(context.Background(), Call{Op: compat.MustLookup("control.health")})
	if err == nil {
		t.Fatal("an error payload with HTTP 200 must not be treated as success")
	}
}

func TestProcessHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("process health must not send the auth token")
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "ok", "version": "2.0.0-rc.67"})
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)
	health, err := c.ProcessHealth(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var status string
	_ = json.Unmarshal(health["status"], &status)
	if status != "ok" {
		t.Fatalf("unexpected status %q", status)
	}
}

func TestSecretDownloadAcceptsRawBodyOnlyOnDownloadRoutes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(200)
		_, _ = w.Write([]byte("exported-credential-line\n"))
	}))
	defer srv.Close()
	c := newClient(t, srv.URL)

	resp, err := c.Do(context.Background(), Call{Op: compat.MustLookup("control.group-credentials.download"), Params: map[string]string{"group_id": "1", "credential_id": "1"}})
	if err != nil {
		t.Fatalf("raw download body must be accepted: %v", err)
	}
	if string(resp.Data) != "exported-credential-line\n" {
		t.Fatalf("raw body = %q", resp.Data)
	}

	// A reveal route is expected to return the JSON envelope; a malformed body
	// must stay a hard decode error instead of being accepted as secret data.
	if _, err := c.Do(context.Background(), Call{Op: compat.MustLookup("control.group-credentials.reveal"), Params: map[string]string{"group_id": "1", "credential_id": "1"}}); err == nil {
		t.Fatal("a non-JSON reveal response was accepted")
	} else {
		var ce *Error
		if !errors.As(err, &ce) || ce.Code != "RESPONSE_DECODE" {
			t.Fatalf("expected RESPONSE_DECODE, got %v", err)
		}
	}
}

func TestErrorAmbiguityClassification(t *testing.T) {
	cases := []struct {
		name string
		err  *Error
		want bool
	}{
		{"transport", &Error{Kind: KindTransport, Code: "UPSTREAM_UNAVAILABLE"}, true},
		{"timeout-transport", &Error{Kind: KindTransport, Code: "UPSTREAM_TIMEOUT"}, true},
		{"decode", &Error{Kind: KindDecode, Code: "RESPONSE_DECODE"}, true},
		{"server-500", &Error{Kind: KindHTTP, Status: 500, Code: "UPSTREAM_ERROR"}, true},
		{"server-503", &Error{Kind: KindHTTP, Status: 503, Code: "UPSTREAM_ERROR"}, true},
		{"request-timeout", &Error{Kind: KindHTTP, Status: 408, Code: "UPSTREAM_TIMEOUT"}, true},
		{"validation", &Error{Kind: KindHTTP, Status: 422, Code: "VALIDATION_FAILED"}, false},
		{"auth", &Error{Kind: KindHTTP, Status: 403, Code: "UPSTREAM_AUTH_FAILED"}, false},
		{"conflict", &Error{Kind: KindHTTP, Status: 409, Code: "IDEMPOTENCY_KEY_REUSED"}, false},
		{"request-build", &Error{Kind: KindRequest, Code: "PATH_TEMPLATE"}, false},
	}
	for _, tc := range cases {
		if got := tc.err.Ambiguous(); got != tc.want {
			t.Errorf("%s: Ambiguous() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

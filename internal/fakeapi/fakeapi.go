// Package fakeapi is a local, deterministic stand-in for the GPT Load control
// API. It implements the rc.67 envelope, strict query allowlists, the
// documented Idempotency-Key routes and a handful of failure modes used by the
// test suite. It is never used against a real GPT Load instance.
package fakeapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const Version = "2.0.0-rc.67"

type Credential struct {
	ID     uint64
	Name   string
	Mask   string
	Secret string
	Status string
	Weight int
	// Observation, when set, is the subscription quota observation served on
	// the credential detail route (and, without observed usage, on the list).
	// It is synthetic test data, never a real account.
	Observation *Observation
}

// Observation is a synthetic subscription quota snapshot.
type Observation struct {
	State        string
	ObservedAtMS int64
	PlanName     string
	PlanLevel    string
	ResetCredits *int64
	Windows      []ObservationWindow
}

type ObservationWindow struct {
	SourceID    string
	ID          string
	Label       string
	LabelKey    string
	Scope       string
	Unit        string
	Seconds     *int64
	Used        *float64
	Limit       *float64
	Remaining   *float64
	Utilization *float64
	ResetAtMS   *int64
	State       string
	IsPrimary   bool
	Usage       *WindowUsage
}

// WindowUsage is the observed usage of one window. Only the credential detail
// route carries it upstream, so the list fixture omits it too.
type WindowUsage struct {
	RequestCount    int64
	InputTokens     int64
	OutputTokens    int64
	TotalTokens     int64
	CostNano        string
	DataComplete    bool
	UsageComplete   bool
	PricingComplete bool
	Source          string
	WindowStartMS   int64
	WindowEndMS     int64
}

type Group struct {
	ID              uint64
	Name            string
	ChannelID       string
	ConnectionType  string
	Priority        int32
	PriceMultiplier string
	Enabled         bool
	Params          json.RawMessage
	Models          []json.RawMessage
	Credentials     map[uint64]*Credential
}

type AccessKey struct {
	ID        uint64
	Name      string
	Key       string
	MaskedKey string
	Status    string
}

type Price struct {
	ID      uint64
	Channel string
	Model   string
	Input   string
	Output  string
}

type Proxy struct {
	ID         uint64
	Name       string
	URL        string
	DisplayURL string
	Enabled    bool
}

type recorded struct {
	At     time.Time
	Method string
	Path   string
	Query  string
	Body   []byte
	Idem   string
	Auth   string
}

type stored struct {
	digest string
	status int
	body   []byte
}

type Server struct {
	*httptest.Server
	mu       sync.Mutex
	AuthKey  string
	Version  string
	Groups   map[uint64]*Group
	Keys     map[uint64]*AccessKey
	Prices   map[uint64]*Price
	Proxies  map[uint64]*Proxy
	Settings map[string]json.RawMessage
	Requests []recorded
	idem     map[string]stored
	nextID   uint64
	// FailOnce maps "METHOD path-prefix" to a status/code injected once.
	FailOnce map[string]int
	// FailQueue maps "METHOD path" to statuses injected in order, one per
	// request, before the normal handler runs. It models an exhausted retry.
	FailQueue map[string][]int
	// RawOnce maps "METHOD path" to a raw body returned once with HTTP 200, so a
	// test can exercise a success-status response with an unusable document.
	RawOnce map[string]string
	// DropAfterCommit makes the next matching mutation apply and then close the
	// connection without a response (timeout-after-commit simulation).
	DropOnce map[string]bool
	// DropTimes drops the next N matching requests without a response.
	DropTimes map[string]int
	// FailReads makes the next N GETs on a path fail with 503.
	FailReads map[string]int
	Usage     *UsageFixture
	// UsageSequence, when non-empty, supplies one usage fixture per GET /usage
	// call in order, then falls back to Usage. It lets a two-window comparison
	// see different counters without a bespoke handler.
	UsageSequence []*UsageFixture
	// HomeSubscriptionItems lists credential ids shown by the home widget
	// fixture, in order. It is capped at four like the real endpoint.
	HomeSubscriptionItems []uint64
	dropMu                sync.Mutex
	stageID               int
}

type UsageFixture struct {
	RequestCount     int64
	SuccessCount     int64
	FailureCount     int64
	TotalTokens      int64
	OutputTokens     int64
	CostNano         string
	UsageMissing     int64
	Partial          int64
	Unpriced         int64
	PricingPartial   int64
	DroppedTelemetry uint64
}

func New() *Server {
	s := &Server{
		AuthKey:   "test-auth-key",
		Version:   Version,
		Groups:    map[uint64]*Group{},
		Keys:      map[uint64]*AccessKey{},
		Prices:    map[uint64]*Price{},
		Proxies:   map[uint64]*Proxy{},
		Settings:  map[string]json.RawMessage{"retry_count": json.RawMessage("2")},
		idem:      map[string]stored{},
		nextID:    100,
		FailOnce:  map[string]int{},
		FailQueue: map[string][]int{},
		RawOnce:   map[string]string{},
		DropOnce:  map[string]bool{},
		DropTimes: map[string]int{},
		FailReads: map[string]int{},
		stageID:   0,
		Usage: &UsageFixture{
			RequestCount: 120, SuccessCount: 114, FailureCount: 6, TotalTokens: 987654321,
			OutputTokens: 12345678, CostNano: "123456789012345678901", UsageMissing: 3,
			Partial: 2, Unpriced: 4, PricingPartial: 1, DroppedTelemetry: 0,
		},
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

func (s *Server) Close() { s.Server.Close() }

// Handler exposes the fixture as a plain http.Handler, for the manual demo
// command that binds it to a fixed address.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.handle)
}

func (s *Server) Seed() *Server {
	g := &Group{ID: 1, Name: "alpha", ChannelID: "openai", ConnectionType: "api_key", Priority: 10, PriceMultiplier: "1.0", Enabled: true,
		Params: json.RawMessage(`{"base_url":"https://api.example.test"}`), Credentials: map[uint64]*Credential{}}
	g.Credentials[1] = &Credential{ID: 1, Name: "key-1", Mask: "sk-a****1", Secret: "sk-alpha-secret-1", Status: "active", Weight: 10}
	g.Credentials[2] = &Credential{ID: 2, Name: "key-2", Mask: "sk-b****2", Secret: "sk-alpha-secret-2", Status: "active", Weight: 5}
	s.Groups[1] = g
	s.Groups[2] = &Group{ID: 2, Name: "beta", ChannelID: "anthropic", ConnectionType: "api_key", Priority: 5, PriceMultiplier: "1.0",
		Enabled: true, Params: json.RawMessage(`{}`), Credentials: map[uint64]*Credential{}}
	s.Keys[10] = &AccessKey{ID: 10, Name: "client-a", Key: "ak-fixture-000000003456", MaskedKey: "ak-f***3456", Status: "active"}
	s.Prices[20] = &Price{ID: 20, Channel: "openai", Model: "gpt-x", Input: "0.000001", Output: "0.000002"}
	s.Proxies[30] = &Proxy{ID: 30, Name: "egress", URL: "http://user:pass@proxy.example.test:3128", DisplayURL: "http://proxy.example.test:3128", Enabled: true}
	s.nextID = 100
	return s
}

type Record struct {
	At     time.Time
	Method string
	Path   string
	Query  string
}

// Recorded returns a synchronized snapshot of the requests the fake received.
func (s *Server) Recorded() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, len(s.Requests))
	for i, r := range s.Requests {
		out[i] = Record{At: r.At, Method: r.Method, Path: r.Path, Query: r.Query}
	}
	return out
}

// GroupCount returns the number of stored groups under the fake's lock, for
// assertions made after a dropped request whose handler may still be running.
func (s *Server) GroupCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.Groups)
}

// GroupPriority returns one group's priority under the fake's lock.
func (s *Server) GroupPriority(id uint64) (int32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.Groups[id]
	if !ok {
		return 0, false
	}
	return g.Priority, true
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	s.mu.Lock()
	s.Requests = append(s.Requests, recorded{At: time.Now().UTC(), Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: body, Idem: r.Header.Get("Idempotency-Key"), Auth: r.Header.Get("Authorization")})
	s.mu.Unlock()

	if r.URL.Path == "/health" {
		writeJSON(w, 200, map[string]any{"status": "ok", "version": s.Version})
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		writeErr(w, 404, "ROUTE_NOT_FOUND", "no such route")
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+s.AuthKey {
		writeErrData(w, 401, "UNAUTHORIZED", "invalid token", map[string]any{"retry_after_seconds": 60})
		return
	}
	if s.dropRequest(r.Method + " " + r.URL.Path) {
		// Run the handler into a throwaway recorder so the mutation really lands,
		// then close the connection without a response: timeout-after-commit.
		rec := httptest.NewRecorder()
		s.serve(rec, r, body)
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				conn.Close()
				return
			}
		}
		writeErr(w, 504, "GATEWAY_TIMEOUT", "dropped after commit")
		return
	}
	s.serve(w, r, body)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, body []byte) {
	path := strings.TrimPrefix(r.URL.Path, "/api")

	if status, ok := s.takeFailure(r.Method + " " + path); ok {
		writeErr(w, status, "INJECTED_FAILURE", "injected failure")
		return
	}
	if status, ok := s.takeQueuedFailure(r.Method + " " + path); ok {
		writeErr(w, status, "INJECTED_FAILURE", "injected failure")
		return
	}
	if raw, ok := s.takeRaw(r.Method + " " + path); ok {
		writeRaw(w, 200, []byte(raw))
		return
	}

	switch {
	case path == "/credential-stages/authorizations" && r.Method == "POST":
		s.stageID++
		writeData(w, map[string]any{
			"stage_id": "stage-" + strconv.Itoa(s.stageID), "status": "pending", "channel_id": gjson(body, "channel_id"),
			"expires_at_ms":    time.Now().Add(10 * time.Minute).UnixMilli(),
			"poll_interval_ms": 5000, "next_poll_at_ms": time.Now().Add(5 * time.Second).UnixMilli(),
			"verification_uri": "https://provider.example.test/device",
			"user_code":        "ABCD-1234", "redirect_uri": "http://127.0.0.1:9/callback",
		})
	case path == "/credential-stages/import" && r.Method == "POST":
		writeData(w, map[string]any{"stage_id": "stage-import", "status": "pending"})
	case path == "/credential-stages/import-batch" && r.Method == "POST":
		writeData(w, map[string]any{"stage_ids": []string{"stage-import-1"}, "status": "pending"})
	case strings.HasPrefix(path, "/credential-stages/"):
		rest := strings.TrimPrefix(path, "/credential-stages/")
		parts := strings.Split(rest, "/")
		stageID := parts[0]
		switch {
		case len(parts) == 1 && r.Method == "GET":
			writeData(w, map[string]any{"stage_id": stageID, "status": "pending", "channel_id": "openai",
				"expires_at_ms":    time.Now().Add(10 * time.Minute).UnixMilli(),
				"poll_interval_ms": 5000, "next_poll_at_ms": time.Now().Add(5 * time.Second).UnixMilli(),
				"verification_uri": "https://provider.example.test/device", "user_code": "ABCD-1234"})
		case len(parts) == 1 && r.Method == "DELETE":
			writeData(w, map[string]any{"stage_id": stageID, "status": "cancelled"})
		case parts[1] == "device-poll" && r.Method == "POST":
			writeData(w, map[string]any{"stage_id": stageID, "status": "pending", "next_poll_at_ms": time.Now().Add(time.Minute).UnixMilli()})
		case parts[1] == "oauth-callback" && r.Method == "POST":
			if gjson(body, "callback_url") == "" {
				writeErr(w, 422, "VALIDATION_FAILED", "callback_url is required")
				return
			}
			writeData(w, map[string]any{"stage_id": stageID, "status": "completed", "credential_id": 77})
		default:
			writeErr(w, 404, "ROUTE_NOT_FOUND", "no such stage route")
		}
	case path == "/system/info" && r.Method == "GET":
		writeData(w, map[string]any{"version": s.Version, "deployment": map[string]any{"instance_mode": "single", "database": "sqlite", "distribution": "single_binary"}, "data_dir": "/var/lib/gpt-load", "auth_key": map[string]any{"source": "env"}, "encryption": map[string]any{"enabled": true, "source": "env"}})
	case path == "/auth/session" && r.Method == "GET":
		writeData(w, map[string]any{"authenticated": true, "principal_type": "admin"})
	case path == "/health" && r.Method == "GET":
		writeData(w, s.runtimeHealth())
	case path == "/home" && r.Method == "GET":
		writeData(w, map[string]any{"groups": 2, "credentials": 2})
	case path == "/home/statistics" && r.Method == "GET":
		writeData(w, map[string]any{"requests": s.Usage.RequestCount})
	case path == "/home/subscription-accounts" && r.Method == "GET":
		s.mu.Lock()
		items := []any{}
		for _, id := range s.HomeSubscriptionItems {
			if len(items) >= 4 {
				break
			}
			for _, g := range s.Groups {
				c, ok := g.Credentials[id]
				if !ok || g.ConnectionType != "subscription" {
					continue
				}
				items = append(items, map[string]any{
					"channel_id": g.ChannelID, "channel_name": g.Name, "group_id": g.ID, "group_count": 1,
					"available_group_count": 1, "credential_key": "home-" + strconv.FormatUint(c.ID, 10),
					"credential": credentialDocument(c, g, false),
				})
				break
			}
		}
		s.mu.Unlock()
		writeData(w, map[string]any{"observed_at_ms": time.Now().UnixMilli(), "items": items})
	case path == "/groups/options" && r.Method == "GET":
		writeData(w, map[string]any{"statuses": []string{"active", "disabled"}, "connection_types": []string{"api_key", "subscription"}, "sorts": []string{"recent", "status", "name", "credentials", "created"}})
	case path == "/groups" && r.Method == "GET":
		s.listGroups(w, r)
	case path == "/groups" && r.Method == "POST":
		s.withIdempotency(w, r, body, func() (int, any) {
			create, errCode, errMessage := decodeGroupCreate(body)
			if errCode != "" {
				return 422, errPayload(errCode, errMessage)
			}
			s.mu.Lock()
			id := s.nextID
			s.nextID++
			priority := int32(0)
			if create.priority != nil {
				priority = *create.priority
			}
			s.Groups[id] = &Group{ID: id, Name: create.name, ChannelID: create.channelID, ConnectionType: create.connectionType,
				Priority: priority, PriceMultiplier: "1.0", Enabled: true, Credentials: map[uint64]*Credential{},
				Params: json.RawMessage("{}"), Models: create.models}
			s.mu.Unlock()
			return 200, map[string]any{"group_id": id, "group_name": create.name, "credentials_added": 0, "credentials_duplicated": 0}
		})
	case strings.HasPrefix(path, "/groups/"):
		s.handleGroup(w, r, path, body)
	case path == "/channels" && r.Method == "GET":
		writeData(w, map[string]any{"items": []any{map[string]any{"id": "openai", "name": "OpenAI"}}, "total": 1})
	case path == "/models" && r.Method == "GET":
		writeData(w, map[string]any{"items": []any{map[string]any{"id": "gpt-x"}}, "total": 1})
	case path == "/models/client-catalog" && r.Method == "GET":
		writeData(w, map[string]any{"models": []any{}, "selected": []any{}, "defaults": []any{}, "client_version": "1"})
	case path == "/models/client-catalog/preview" && r.Method == "POST":
		writeData(w, map[string]any{"models": []any{}, "changed": true})
	case path == "/models/client-catalog" && r.Method == "PUT":
		writeData(w, map[string]any{"ok": true})
	case path == "/models/profile" && r.Method == "GET":
		q := r.URL.Query()
		models, hasModel := q["model"]
		if len(q) != 1 || !hasModel || len(models) != 1 || models[0] == "" {
			writeErr(w, 400, "BAD_REQUEST", "exactly one model query parameter is required")
			return
		}
		profile := map[string]any{
			"display_name": models[0], "description": "fixture profile",
			"context_window": 200000, "auto_compact_token_limit": 180000,
			"supported_reasoning_levels": []any{"low", "medium", "high"},
			"default_reasoning_level":    "medium",
			"input_modalities":           []any{"text"},
			"service_tiers":              []any{"default"},
		}
		writeData(w, map[string]any{
			"client_model": models[0], "automatic": profile,
			"overrides": map[string]any{}, "effective": profile, "has_overrides": false,
		})
	case path == "/models/profile" && r.Method == "PUT":
		writeData(w, map[string]any{"ok": true})
	case path == "/access-keys/options" && r.Method == "GET":
		writeData(w, map[string]any{"statuses": []string{"active", "disabled"}})
	case path == "/access-keys" && r.Method == "GET":
		s.listAccessKeys(w, r)
	case path == "/access-keys" && r.Method == "POST":
		s.withIdempotency(w, r, body, func() (int, any) {
			s.mu.Lock()
			defer s.mu.Unlock()
			id := s.nextID
			s.nextID++
			key := "ak-generated-" + strconv.FormatUint(id, 10)
			s.Keys[id] = &AccessKey{ID: id, Name: gjson(body, "name"), Key: key, MaskedKey: "ak-g***" + strconv.FormatUint(id, 10), Status: "active"}
			return 200, map[string]any{"id": id, "name": gjson(body, "name"), "key": key, "masked_key": s.Keys[id].MaskedKey, "status": "active", "created_at_ms": 1, "updated_at_ms": 1}
		})
	case strings.HasPrefix(path, "/access-keys/"):
		s.handleAccessKey(w, r, path, body)
	case path == "/model-prices" && r.Method == "GET":
		s.mu.Lock()
		items := []any{}
		for _, p := range s.Prices {
			items = append(items, map[string]any{"id": p.ID, "channel_id": p.Channel, "model_id": p.Model, "input": p.Input, "output": p.Output})
		}
		s.mu.Unlock()
		writeData(w, map[string]any{"items": items, "total": len(items), "page": 1, "page_size": 100})
	case path == "/model-prices/sources" && r.Method == "GET":
		writeData(w, map[string]any{"items": []any{map[string]any{"id": "models.dev"}}})
	case path == "/model-prices/sync" && r.Method == "POST":
		writeData(w, map[string]any{"ok": true, "synced": true})
	case strings.HasPrefix(path, "/model-prices/"):
		s.handlePrice(w, r, path, body)
	case path == "/proxies" && r.Method == "GET":
		s.mu.Lock()
		items := []any{}
		for _, p := range s.Proxies {
			items = append(items, map[string]any{"id": p.ID, "name": p.Name, "display_url": p.DisplayURL, "enabled": p.Enabled})
		}
		s.mu.Unlock()
		writeData(w, map[string]any{"items": items, "total": len(items), "page": 1, "page_size": 100})
	case path == "/proxies/impact" && r.Method == "POST":
		writeData(w, map[string]any{"groups": []any{}, "credentials": []any{}, "global": false})
	case path == "/proxies/batch" && r.Method == "POST":
		writeDataEmpty(w)
	case strings.HasPrefix(path, "/proxies/"):
		rest := strings.TrimPrefix(path, "/proxies/")
		parts := strings.Split(rest, "/")
		id, _ := strconv.ParseUint(parts[0], 10, 64)
		s.mu.Lock()
		proxy, ok := s.Proxies[id]
		s.mu.Unlock()
		if !ok {
			writeErr(w, 404, "NOT_FOUND", "proxy not found")
			return
		}
		switch {
		case len(parts) == 2 && parts[1] == "reveal" && r.Method == "POST":
			writeData(w, map[string]any{"id": proxy.ID, "name": proxy.Name, "url": proxy.URL})
		case len(parts) == 2 && parts[1] == "test" && r.Method == "POST":
			writeData(w, map[string]any{"ok": true, "status_code": 200, "duration_ms": 12})
		case len(parts) == 1 && r.Method == "PUT":
			var payload struct {
				Name string `json:"name"`
				URL  string `json:"url"`
			}
			_ = json.Unmarshal(body, &payload)
			s.mu.Lock()
			proxy.Name = payload.Name
			proxy.URL = payload.URL
			s.mu.Unlock()
			writeData(w, map[string]any{"id": proxy.ID})
		default:
			writeErr(w, 404, "ROUTE_NOT_FOUND", "no such proxy route")
		}
	case path == "/settings" && r.Method == "GET":
		s.mu.Lock()
		values := map[string]any{}
		for k, v := range s.Settings {
			var decoded any
			_ = json.Unmarshal(v, &decoded)
			values[k] = decoded
		}
		revision := len(s.Settings)
		s.mu.Unlock()
		writeData(w, map[string]any{"values": values, "revision": revision, "overrides": []string{}})
	case path == "/settings" && r.Method == "PUT":
		var payload struct {
			Settings map[string]json.RawMessage `json:"settings"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			writeErr(w, 400, "BAD_REQUEST", "invalid json")
			return
		}
		s.mu.Lock()
		for k, v := range payload.Settings {
			s.Settings[k] = v
		}
		s.mu.Unlock()
		writeDataEmpty(w)
	case path == "/usage" && r.Method == "GET":
		s.handleUsage(w, r)
	case path == "/logs" && r.Method == "GET":
		q := r.URL.Query()
		page := atoiDefault(q.Get("page"), 1)
		size := atoiDefault(q.Get("page_size"), 20)
		item := map[string]any{"request_id": "req-1", "status": "failure", "client_model": "gpt-x",
			"protocol": "openai-completions", "failure_category": "upstream_error", "error_code": "upstream_500",
			"request_body": map[string]any{"messages": "do not leak me"}}
		writeData(w, map[string]any{"items": []any{item}, "pagination": map[string]any{"page": page, "page_size": size, "total_items": 1, "total_pages": 1}})
	case strings.HasPrefix(path, "/logs/") && r.Method == "GET":
		id := strings.TrimPrefix(path, "/logs/")
		record := map[string]any{"request_id": id, "status": "failure",
			"client_model": "gpt-x", "protocol": "openai-completions", "failure_category": "upstream_error",
			"attempts":     []any{map[string]any{"status_code": 500, "error_code": "upstream_500"}},
			"request_body": map[string]any{"messages": "do not leak me"}}
		if id == "req-keyed" {
			// Synthetic record that carries an access key, so route inspection
			// (which rc.67 refuses without one) can be exercised.
			record["access_key_id"] = 10
		}
		if id == "req-zero-key" {
			// Synthetic record with an explicit zero key: rc.67 rejects route
			// inspection for it exactly like a missing key.
			record["access_key_id"] = 0
		}
		writeData(w, record)
	case path == "/route/inspect" && r.Method == "POST":
		s.handleRouteInspect(w, body)
	case path == "/system/update" && r.Method == "GET":
		writeData(w, map[string]any{"update_available": false, "current": s.Version})
	default:
		writeErr(w, 404, "ROUTE_NOT_FOUND", "no such route")
	}
}

func (s *Server) runtimeHealth() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{"observed_at_ms": time.Now().UnixMilli(), "version": s.Version, "uptime_seconds": 42,
		"snapshot_revision": 7, "stats_window_seconds": 3600,
		"counts": map[string]any{"credentials": 2, "available": 2, "cooldown": 0, "blacklisted": 0},
		"groups": []any{}, "request_log": map[string]any{"dropped_total": s.Usage.DroppedTelemetry, "write_failure_total": 0}}
}

func (s *Server) listGroups(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	allowed := map[string]bool{"q": true, "status": true, "connection_type": true, "sort": true, "page": true, "page_size": true}
	for key := range q {
		if !allowed[key] {
			writeErr(w, 400, "BAD_REQUEST", "unknown query parameter "+key)
			return
		}
	}
	page := atoiDefault(q.Get("page"), 1)
	size := atoiDefault(q.Get("page_size"), 20)
	if size > 100 {
		writeErr(w, 400, "BAD_REQUEST", "page_size too large")
		return
	}
	s.mu.Lock()
	var items []any
	for _, g := range s.Groups {
		if search := q.Get("q"); search != "" && !strings.Contains(g.Name, search) {
			continue
		}
		if ct := q.Get("connection_type"); ct != "" && ct != g.ConnectionType {
			continue
		}
		if status := q.Get("status"); status != "" {
			want := "available"
			if !g.Enabled {
				want = "disabled"
			}
			if status != want {
				continue
			}
		}
		items = append(items, map[string]any{"id": g.ID, "name": g.Name, "channel_id": g.ChannelID,
			"connection_type": g.ConnectionType, "priority": g.Priority, "enabled": g.Enabled,
			"credentials": len(g.Credentials)})
	}
	total := len(items)
	sort.Slice(items, func(i, j int) bool {
		return items[i].(map[string]any)["id"].(uint64) < items[j].(map[string]any)["id"].(uint64)
	})
	s.mu.Unlock()
	writeData(w, map[string]any{"observed_at_ms": time.Now().UnixMilli(),
		"summary":    map[string]any{"total": total, "available": total, "unavailable": 0, "disabled": 0},
		"items":      pageItems(items, page, size),
		"pagination": pageMeta(page, size, total)})
}

func (s *Server) handleGroup(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	parts := strings.Split(strings.TrimPrefix(path, "/groups/"), "/")
	if len(parts) == 1 {
		id, _ := strconv.ParseUint(parts[0], 10, 64)
		s.mu.Lock()
		g, ok := s.Groups[id]
		s.mu.Unlock()
		if !ok {
			writeErr(w, 404, "NOT_FOUND", "group not found")
			return
		}
		switch r.Method {
		case "GET":
			writeData(w, map[string]any{"id": g.ID, "name": g.Name, "channel_id": g.ChannelID, "connection_type": g.ConnectionType, "enabled": g.Enabled, "priority": g.Priority})
		case "DELETE":
			s.mu.Lock()
			delete(s.Groups, id)
			s.mu.Unlock()
			writeDataEmpty(w)
		default:
			writeErr(w, 405, "METHOD_NOT_ALLOWED", "method not allowed")
		}
		return
	}
	id, _ := strconv.ParseUint(parts[0], 10, 64)
	s.mu.Lock()
	g, ok := s.Groups[id]
	s.mu.Unlock()
	if !ok {
		writeErr(w, 404, "NOT_FOUND", "group not found")
		return
	}
	rest := strings.Join(parts[1:], "/")
	switch {
	case rest == "settings" && r.Method == "GET":
		writeData(w, map[string]any{"name": g.Name, "priority": g.Priority, "price_multiplier": g.PriceMultiplier,
			"channel_id": g.ChannelID, "connection_type": g.ConnectionType, "params": g.Params, "enabled": g.Enabled,
			"effective": map[string]any{}, "overrides": map[string]any{}, "default_error_rules": []any{},
			"validation_protocols": []string{"openai-completions"}})
	case rest == "settings" && r.Method == "PUT":
		var payload map[string]json.RawMessage
		_ = json.Unmarshal(body, &payload)
		s.mu.Lock()
		if v, ok := payload["name"]; ok {
			_ = json.Unmarshal(v, &g.Name)
		}
		if v, ok := payload["priority"]; ok {
			_ = json.Unmarshal(v, &g.Priority)
		}
		if v, ok := payload["enabled"]; ok {
			_ = json.Unmarshal(v, &g.Enabled)
		}
		s.mu.Unlock()
		writeData(w, map[string]any{"ok": true})
	case rest == "channel" && r.Method == "PUT":
		var payload struct {
			ChannelID string `json:"channel_id"`
		}
		_ = json.Unmarshal(body, &payload)
		s.mu.Lock()
		g.ChannelID = payload.ChannelID
		s.mu.Unlock()
		writeData(w, map[string]any{"ok": true})
	case rest == "models" && r.Method == "GET":
		s.mu.Lock()
		models := append([]json.RawMessage(nil), g.Models...)
		s.mu.Unlock()
		writeData(w, groupModelsDocument(models))
	case rest == "models" && r.Method == "PUT":
		var payload struct {
			Models json.RawMessage `json:"models"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			writeErr(w, 422, "VALIDATION_FAILED", "request body does not match the rc.67 group models update document")
			return
		}
		models, problem := decodeGroupModelEntries(payload.Models)
		if problem != "" {
			writeErr(w, 422, "VALIDATION_FAILED", problem)
			return
		}
		s.mu.Lock()
		g.Models = models
		s.mu.Unlock()
		writeData(w, groupModelsDocument(models))
	case rest == "credentials" && r.Method == "GET":
		page := atoiDefault(r.URL.Query().Get("page"), 1)
		size := atoiDefault(r.URL.Query().Get("page_size"), 50)
		if size != 20 && size != 50 && size != 100 {
			writeErr(w, 400, "VALIDATION_FAILED", "page_size must be 20, 50 or 100")
			return
		}
		s.mu.Lock()
		items := []any{}
		for _, c := range g.Credentials {
			items = append(items, credentialDocument(c, g, false))
		}
		total := len(items)
		s.mu.Unlock()
		writeData(w, map[string]any{"observed_at_ms": time.Now().UnixMilli(),
			"summary":    map[string]any{"total": total, "available": total, "cooldown": 0, "blacklisted": 0, "disabled": 0},
			"items":      pageItems(items, page, size),
			"pagination": pageMeta(page, size, total)})
	case rest == "credentials/options" && r.Method == "GET":
		writeData(w, map[string]any{"sort": []string{"priority", "newest"}, "proxy": []string{"inherit", "direct", "custom"}, "reset": []string{"available", "none", "unknown"}})
	case rest == "credentials/download-all" && r.Method == "POST":
		s.mu.Lock()
		var lines []byte
		for _, c := range g.Credentials {
			lines = append(lines, []byte(c.Secret+"\n")...)
		}
		s.mu.Unlock()
		writeRaw(w, 200, lines)
	case rest == "credentials/import" && r.Method == "POST":
		s.withIdempotency(w, r, body, func() (int, any) {
			return 200, map[string]any{"group_id": id, "credentials_added": 1, "credentials_duplicated": 0}
		})
	case rest == "credentials/batch" && r.Method == "POST":
		writeData(w, map[string]any{"affected_credential_ids": []any{}, "summary": map[string]any{"total": 0}})
	case rest == "credentials/connect/inspect" && r.Method == "POST":
		writeData(w, map[string]any{"duplicated_stage_ids": []any{}})
	case rest == "credentials/connect" && r.Method == "POST":
		s.withIdempotency(w, r, body, func() (int, any) { return 200, map[string]any{"ok": true} })
	case strings.HasPrefix(rest, "credentials/"):
		s.handleCredential(w, r, g, strings.TrimPrefix(rest, "credentials/"), body)
	default:
		writeErr(w, 404, "ROUTE_NOT_FOUND", "no such route")
	}
}

func (s *Server) handleCredential(w http.ResponseWriter, r *http.Request, g *Group, rest string, body []byte) {
	parts := strings.Split(rest, "/")
	cid, _ := strconv.ParseUint(parts[0], 10, 64)
	s.mu.Lock()
	c, ok := g.Credentials[cid]
	s.mu.Unlock()
	if !ok {
		writeErr(w, 404, "NOT_FOUND", "credential not found")
		return
	}
	action := strings.Join(parts[1:], "/")
	switch {
	case action == "" && r.Method == "GET":
		writeData(w, map[string]any{"credential": credentialDocument(c, g, true),
			"observation": observationDocument(c)})
	case action == "" && r.Method == "PUT":
		var payload struct {
			Name   *string `json:"name"`
			Status *string `json:"status"`
		}
		_ = json.Unmarshal(body, &payload)
		s.mu.Lock()
		if payload.Name != nil {
			c.Name = *payload.Name
		}
		if payload.Status != nil {
			c.Status = *payload.Status
		}
		s.mu.Unlock()
		writeData(w, map[string]any{"ok": true})
	case action == "" && r.Method == "DELETE":
		s.mu.Lock()
		delete(g.Credentials, cid)
		s.mu.Unlock()
		writeDataEmpty(w)
	case action == "test" && r.Method == "POST":
		writeData(w, map[string]any{"outcome": "success", "model": "gpt-x", "protocol": "openai-completions",
			"latency_ms": 12, "can_restore": false, "tested_at_ms": time.Now().UnixMilli()})
	case action == "test/restore" && r.Method == "POST":
		writeData(w, map[string]any{"ok": true})
	case action == "reveal" && r.Method == "POST":
		writeData(w, map[string]any{"credential_id": c.ID, "credential": c.Secret, "revealed_at_ms": time.Now().UnixMilli()})
	case action == "download" && r.Method == "POST":
		writeRaw(w, 200, []byte(c.Secret+"\n"))
	case action == "download-all" && r.Method == "POST":
		writeRaw(w, 200, []byte(c.Secret+"\n"))
	case action == "restore" && r.Method == "POST":
		writeData(w, map[string]any{"ok": true})
	case action == "refresh" && r.Method == "POST":
		writeData(w, map[string]any{"ok": true, "auth_state": "ready"})
	case action == "observation-refresh" && r.Method == "POST":
		writeData(w, map[string]any{"ok": true})
	case action == "rpm" && r.Method == "GET":
		writeData(w, map[string]any{"peak": 3, "window_seconds": 60})
	case action == "quota-history" && r.Method == "GET":
		writeData(w, map[string]any{"from_ms": 1, "to_ms": 2, "observed_at_ms": 3, "windows": []any{}})
	case action == "reset-credits/consume" && r.Method == "POST":
		s.withIdempotency(w, r, body, func() (int, any) { return 200, map[string]any{"ok": true, "consumed": 1} })
	default:
		writeErr(w, 404, "ROUTE_NOT_FOUND", "no such credential route")
	}
}

// credentialDocument renders one credential. withUsage mirrors upstream: the
// observed usage (and therefore the estimated reference cost) exists only on
// the detail route, never in the collection.
func credentialDocument(c *Credential, g *Group, withUsage bool) map[string]any {
	doc := map[string]any{"credential_id": c.ID, "name": c.Name, "mask": c.Mask,
		"configured_status": c.Status, "effective_status": c.Status, "weight": c.Weight,
		"connection_type": g.ConnectionType, "secret_version": 1, "auth_state": "ready",
		"recent_success_count": 0, "recent_failure_count": 0, "consecutive_failure_count": 0,
		"model_cooldowns": []any{}, "account": map[string]any{"email_mask": "s***@example.test"},
		"recovery": map[string]any{"mode": "automatic", "automatic": true}}
	if c.Observation != nil && g.ConnectionType == "subscription" {
		doc["observation"] = observationDocumentWithUsage(c, withUsage)
	}
	return doc
}

func observationDocument(c *Credential) map[string]any {
	return observationDocumentWithUsage(c, true)
}

func observationDocumentWithUsage(c *Credential, withUsage bool) map[string]any {
	obs := c.Observation
	if obs == nil {
		return map[string]any{"state": "unavailable"}
	}
	state := obs.State
	if state == "" {
		state = "fresh"
	}
	windows := []any{}
	for _, window := range obs.Windows {
		entry := map[string]any{"id": window.ID, "label": window.Label, "label_key": window.LabelKey,
			"scope": window.Scope, "unit": window.Unit, "state": window.State}
		if window.Seconds != nil {
			entry["window_seconds"] = *window.Seconds
		}
		if window.Used != nil {
			entry["used"] = *window.Used
		}
		if window.Limit != nil {
			entry["limit"] = *window.Limit
		}
		if window.Remaining != nil {
			entry["remaining"] = *window.Remaining
		}
		if window.Utilization != nil {
			entry["utilization"] = *window.Utilization
		}
		if window.ResetAtMS != nil {
			entry["reset_at_ms"] = *window.ResetAtMS
		}
		if window.IsPrimary {
			entry["is_primary"] = true
		}
		if window.SourceID != "" {
			entry["source_id"] = window.SourceID
		}
		if window.Usage != nil && withUsage {
			entry["observed_usage"] = map[string]any{
				"window_start_ms": window.Usage.WindowStartMS, "window_end_ms": window.Usage.WindowEndMS,
				"source": window.Usage.Source, "data_complete": window.Usage.DataComplete,
				"usage_complete": window.Usage.UsageComplete, "pricing_complete": window.Usage.PricingComplete,
				"request_count": window.Usage.RequestCount, "input_tokens": window.Usage.InputTokens,
				"output_tokens": window.Usage.OutputTokens, "total_tokens": window.Usage.TotalTokens,
				"estimated_reference_cost_nano_usd": window.Usage.CostNano,
			}
		}
		windows = append(windows, entry)
	}
	snapshot := map[string]any{"quota_windows": windows,
		"plan_summary": map[string]any{"name": obs.PlanName, "level": obs.PlanLevel}}
	if obs.ResetCredits != nil {
		snapshot["reset_credits_available"] = *obs.ResetCredits
	}
	return map[string]any{"state": state, "snapshot": snapshot, "observation_version": 3,
		"observed_at_ms": obs.ObservedAtMS}
}

func pageItems(items []any, page, size int) []any {
	if page < 1 || size < 1 {
		return []any{}
	}
	start := (page - 1) * size
	if start >= len(items) {
		return []any{}
	}
	end := start + size
	if end > len(items) {
		end = len(items)
	}
	return items[start:end]
}

func pageMeta(page, size, total int) map[string]any {
	pages := 0
	if total > 0 && size > 0 {
		pages = (total + size - 1) / size
	}
	return map[string]any{"page": page, "page_size": size, "total_items": total, "total_pages": pages}
}

func (s *Server) listAccessKeys(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	items := []any{}
	for _, k := range s.Keys {
		items = append(items, map[string]any{"id": k.ID, "name": k.Name, "masked_key": k.MaskedKey, "status": k.Status,
			"filters": map[string]any{}, "rpm_limit": 0, "created_at_ms": 1, "updated_at_ms": 1})
	}
	total := len(items)
	s.mu.Unlock()
	writeData(w, map[string]any{"summary": map[string]any{"total": total, "active": total, "disabled": 0},
		"items": items, "pagination": map[string]any{"page": 1, "page_size": 100, "total_items": total, "total_pages": 1}})
}

func (s *Server) handleAccessKey(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	parts := strings.Split(strings.TrimPrefix(path, "/access-keys/"), "/")
	id, _ := strconv.ParseUint(parts[0], 10, 64)
	s.mu.Lock()
	k, ok := s.Keys[id]
	s.mu.Unlock()
	if !ok {
		writeErr(w, 404, "NOT_FOUND", "access key not found")
		return
	}
	action := strings.Join(parts[1:], "/")
	switch {
	case action == "" && r.Method == "PUT":
		s.withIdempotency(w, r, body, func() (int, any) {
			return 200, map[string]any{"id": id, "name": k.Name, "masked_key": k.MaskedKey, "status": k.Status}
		})
	case action == "" && r.Method == "DELETE":
		s.mu.Lock()
		delete(s.Keys, id)
		s.mu.Unlock()
		writeDataEmpty(w)
	case action == "rotate" && r.Method == "POST":
		s.withIdempotency(w, r, body, func() (int, any) {
			s.mu.Lock()
			defer s.mu.Unlock()
			k.Key = fmt.Sprintf("ak-rotated-%d-%d", id, time.Now().UnixNano())
			return 200, map[string]any{"id": id, "name": k.Name, "key": k.Key, "masked_key": k.MaskedKey, "status": k.Status}
		})
	case action == "reveal" && r.Method == "POST":
		writeData(w, map[string]any{"id": id, "key": k.Key, "revealed_at_ms": time.Now().UnixMilli()})
	case action == "rpm" && r.Method == "GET":
		writeData(w, map[string]any{"peak": 0, "window_seconds": 60})
	case action == "cost-limits/reset" && r.Method == "POST":
		writeData(w, map[string]any{"ok": true})
	default:
		writeErr(w, 404, "ROUTE_NOT_FOUND", "no such access key route")
	}
}

func (s *Server) handlePrice(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	rest := strings.TrimPrefix(path, "/model-prices/")
	parts := strings.Split(rest, "/")
	id, _ := strconv.ParseUint(parts[0], 10, 64)
	s.mu.Lock()
	p, ok := s.Prices[id]
	s.mu.Unlock()
	if !ok {
		writeErr(w, 404, "NOT_FOUND", "price not found")
		return
	}
	switch {
	case len(parts) == 1 && r.Method == "GET":
		writeData(w, map[string]any{"id": p.ID, "channel_id": p.Channel, "model_id": p.Model, "input": p.Input, "output": p.Output})
	case len(parts) == 1 && r.Method == "PUT":
		var payload map[string]json.RawMessage
		_ = json.Unmarshal(body, &payload)
		s.mu.Lock()
		if v, ok := payload["input"]; ok {
			_ = json.Unmarshal(v, &p.Input)
		}
		if v, ok := payload["output"]; ok {
			_ = json.Unmarshal(v, &p.Output)
		}
		s.mu.Unlock()
		writeData(w, map[string]any{"id": p.ID, "input": p.Input, "output": p.Output})
	case len(parts) == 2 && parts[1] == "reset" && r.Method == "POST":
		writeData(w, map[string]any{"id": p.ID, "reset": true})
	case len(parts) == 1 && r.Method == "DELETE":
		s.mu.Lock()
		delete(s.Prices, id)
		s.mu.Unlock()
		writeDataEmpty(w)
	default:
		writeErr(w, 404, "ROUTE_NOT_FOUND", "no such price route")
	}
}

func (s *Server) nextUsageFixture() *UsageFixture {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.UsageSequence) > 0 {
		next := s.UsageSequence[0]
		s.UsageSequence = s.UsageSequence[1:]
		if next != nil {
			return next
		}
	}
	if s.Usage == nil {
		return &UsageFixture{}
	}
	return s.Usage
}

func (s *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	allowed := map[string]bool{"from_ms": true, "to_ms": true, "group_id": true, "access_key_id": true, "channel_id": true, "credential_id": true, "upstream_model": true}
	for key := range q {
		if !allowed[key] {
			writeErr(w, 400, "BAD_REQUEST", "unknown query parameter "+key)
			return
		}
	}
	from := int64(atoiDefault(q.Get("from_ms"), 0))
	to := int64(atoiDefault(q.Get("to_ms"), 0))
	u := s.nextUsageFixture()
	summary := map[string]any{
		"request_count": u.RequestCount, "success_count": u.SuccessCount, "failure_count": u.FailureCount,
		"uncached_input_tokens": 5000, "cache_read_tokens": 100, "cache_write_5m_tokens": 10,
		"cache_write_1h_tokens": 2, "cache_write_unknown_tokens": 0, "output_tokens": u.OutputTokens,
		"total_tokens": u.TotalTokens, "estimated_cost_nano_usd": u.CostNano,
		"usage_missing_count": u.UsageMissing, "partial_count": u.Partial,
		"unpriced_request_count": u.Unpriced, "pricing_partial_count": u.PricingPartial,
	}
	bucket := map[string]any{
		"bucket_start_ms": from, "bucket_end_ms": to,
		"request_count": u.RequestCount / 2, "total_tokens": u.TotalTokens / 2, "estimated_cost_nano_usd": "1",
	}
	distItem := func(groupID uint64) map[string]any {
		return map[string]any{"group_id": groupID, "request_count": 60, "total_tokens": 100, "estimated_cost_nano_usd": "9"}
	}
	var items []any
	for i := uint64(1); i <= 7; i++ {
		items = append(items, distItem(i))
	}
	writeData(w, map[string]any{
		"granularity": "hour", "bucket_width_ms": 3600000, "from_ms": from, "to_ms": to,
		"observed_at_ms": time.Now().UnixMilli(), "summary": summary,
		"series": []any{bucket},
		"distributions": map[string]any{
			"group": map[string]any{"tokens": map[string]any{"dimension": "group", "metric": "tokens", "items": items, "other": map[string]any{"request_count": 10, "total_tokens": 20, "estimated_cost_nano_usd": "3"}}},
			"model": map[string]any{"tokens": map[string]any{"dimension": "model", "metric": "tokens", "items": items[:2], "other": nil}},
		},
		"collection_health": map[string]any{"scope": "global", "dropped_total": u.DroppedTelemetry, "write_failure_total": 0},
	})
}

// channelConnectionType mirrors the single connection type rc.67 assigns to a
// channel. Unknown ids default to api_key, the common case in the registry.
func channelConnectionType(channelID string) string {
	switch channelID {
	case "antigravity", "claude", "codex", "devin", "grok", "muse":
		return "subscription"
	}
	return "api_key"
}

type groupCreateRequest struct {
	name           string
	channelID      string
	connectionType string
	priority       *int32
	models         []json.RawMessage
}

// decodeGroupCreate enforces the rc.67 group create requirements that this
// fixture used to accept silently: a present models array whose entries each
// carry a non-empty id and an explicit alias_enabled (internal/control/group_write.go),
// a connection_type that matches the channel, and a priority that is either
// absent or a valid int32 (null and non-integers are rejected).
func decodeGroupCreate(body []byte) (groupCreateRequest, string, string) {
	var wire struct {
		Name                *string         `json:"name"`
		ChannelID           string          `json:"channel_id"`
		ConnectionType      string          `json:"connection_type"`
		Priority            json.RawMessage `json:"priority"`
		PriceMultiplier     json.RawMessage `json:"price_multiplier"`
		Params              json.RawMessage `json:"params"`
		Models              json.RawMessage `json:"models"`
		Credentials         string          `json:"credentials"`
		StagedCredentialIDs []string        `json:"staged_credential_ids"`
		ConfirmSameTarget   bool            `json:"confirm_same_target"`
		Proxy               json.RawMessage `json:"proxy"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return groupCreateRequest{}, "VALIDATION_FAILED", "request body does not match the rc.67 group create document: " + err.Error()
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); err != io.EOF {
		return groupCreateRequest{}, "VALIDATION_FAILED", "request body carries a trailing JSON value"
	}
	if strings.TrimSpace(wire.ChannelID) == "" || strings.TrimSpace(wire.ConnectionType) == "" {
		return groupCreateRequest{}, "VALIDATION_FAILED", "channel_id and connection_type are required"
	}
	expected := channelConnectionType(wire.ChannelID)
	if wire.ConnectionType != expected {
		return groupCreateRequest{}, "VALIDATION_FAILED",
			"connection_type must be " + expected + " for channel " + wire.ChannelID
	}
	create := groupCreateRequest{name: wire.ChannelID, channelID: wire.ChannelID, connectionType: wire.ConnectionType}
	if wire.Name != nil && strings.TrimSpace(*wire.Name) != "" {
		create.name = strings.TrimSpace(*wire.Name)
	}
	if raw := bytes.TrimSpace(wire.Priority); len(raw) > 0 {
		if bytes.Equal(raw, []byte("null")) {
			return groupCreateRequest{}, "VALIDATION_FAILED", "priority must not be null"
		}
		var priority int32
		if err := json.Unmarshal(raw, &priority); err != nil {
			return groupCreateRequest{}, "VALIDATION_FAILED", "priority must be an int32 integer"
		}
		create.priority = &priority
	}
	models, problem := decodeGroupModelEntries(wire.Models)
	if problem != "" {
		return groupCreateRequest{}, "VALIDATION_FAILED", problem
	}
	create.models = models
	return create, "", ""
}

// decodeGroupModelEntries applies the rc.67 group model entry contract that
// both POST /api/groups and PUT /api/groups/:id/models enforce: the value must
// be a non-null array, every entry rejects unknown fields and requires a
// non-empty id plus an explicit alias_enabled, alias must be non-empty when
// alias_enabled is true, and duplicate (client_model,id) pairs are dropped
// (internal/control/group_write.go).
func decodeGroupModelEntries(rawModels json.RawMessage) ([]json.RawMessage, string) {
	rawModels = bytes.TrimSpace(rawModels)
	if len(rawModels) == 0 || bytes.Equal(rawModels, []byte("null")) {
		return nil, "models is required"
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(rawModels, &entries); err != nil {
		return nil, "models must be an array"
	}
	models := make([]json.RawMessage, 0, len(entries))
	seen := make(map[[2]string]struct{}, len(entries))
	for i, raw := range entries {
		var entry struct {
			ID           string `json:"id"`
			Alias        string `json:"alias"`
			AliasEnabled *bool  `json:"alias_enabled"`
		}
		entryDecoder := json.NewDecoder(bytes.NewReader(raw))
		entryDecoder.DisallowUnknownFields()
		if err := entryDecoder.Decode(&entry); err != nil {
			return nil, fmt.Sprintf("models[%d] is not a valid group model entry: %s", i, err.Error())
		}
		id := strings.TrimSpace(entry.ID)
		if id == "" {
			return nil, fmt.Sprintf("models[%d].id must not be empty", i)
		}
		if entry.AliasEnabled == nil {
			return nil, fmt.Sprintf("models[%d].alias_enabled is required", i)
		}
		alias := ""
		if *entry.AliasEnabled {
			alias = strings.TrimSpace(entry.Alias)
			if alias == "" {
				return nil, fmt.Sprintf("models[%d].alias must not be empty when alias_enabled is true", i)
			}
		}
		external := alias
		if external == "" {
			external = id
		}
		mapping := [2]string{external, id}
		if _, duplicate := seen[mapping]; duplicate {
			continue
		}
		seen[mapping] = struct{}{}
		normalized, _ := json.Marshal(map[string]any{"id": id, "alias": alias})
		models = append(models, normalized)
	}
	return models, ""
}

// groupModelsDocument renders the stored document the way rc.67's
// GroupModelsResponse does: alias_enabled is derived from a non-empty alias and
// client_model falls back to the upstream id (internal/control/group_models.go).
func groupModelsDocument(models []json.RawMessage) map[string]any {
	items := make([]any, 0, len(models))
	pending := 0
	for _, raw := range models {
		var entry struct {
			ID    string `json:"id"`
			Alias string `json:"alias"`
		}
		if err := json.Unmarshal(raw, &entry); err != nil {
			continue
		}
		item := map[string]any{
			"id": entry.ID, "alias": entry.Alias, "alias_enabled": entry.Alias != "",
			"client_model": entry.ID, "pricing_status": "pending",
		}
		if entry.Alias != "" {
			item["client_model"] = entry.Alias
		}
		pending++
		items = append(items, item)
	}
	return map[string]any{"items": items, "total": len(items), "pending": pending}
}

func (s *Server) handleRouteInspect(w http.ResponseWriter, body []byte) {
	var payload struct {
		Protocol      string `json:"protocol"`
		ExternalModel string `json:"external_model"`
		AccessKeyID   uint64 `json:"access_key_id"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Protocol == "" || payload.ExternalModel == "" {
		writeErr(w, 422, "VALIDATION_FAILED", "protocol and external_model are required")
		return
	}
	if payload.AccessKeyID == 0 {
		writeErr(w, 422, "VALIDATION_FAILED", "access_key_id must not be zero (rc.67 route_inspect.go)")
		return
	}
	s.mu.Lock()
	key, ok := s.Keys[payload.AccessKeyID]
	groupID := uint64(1)
	if !ok {
		s.mu.Unlock()
		writeErr(w, 404, "NOT_FOUND", "access key not found")
		return
	}
	accessKey := map[string]any{"id": key.ID, "name": key.Name, "status": key.Status}
	if payload.ExternalModel == "missing-model" {
		s.mu.Unlock()
		writeData(w, map[string]any{"observed_at_ms": time.Now().UnixMilli(), "snapshot_revision": 7,
			"route_strategy": "priority", "protocol": payload.Protocol, "operation": "chat",
			"route_requirement": "model_supported", "external_model": payload.ExternalModel,
			"access_key": accessKey, "routable": false, "reason_code": "no_group_supports_model", "groups": []any{}})
		return
	}
	s.mu.Unlock()
	writeData(w, map[string]any{"observed_at_ms": time.Now().UnixMilli(), "snapshot_revision": 7,
		"route_strategy": "priority", "protocol": payload.Protocol, "operation": "chat",
		"route_requirement": "model_supported", "external_model": payload.ExternalModel,
		"access_key": accessKey,
		"routable":   true, "reason_code": "ok",
		"groups": []any{map[string]any{"priority": 10, "group_id": groupID, "group_name": "alpha", "channel_id": "openai",
			"route_mode": "priority", "route_requirement_satisfied": true, "upstream_model": "gpt-x",
			"included": true, "routable": true,
			"credentials": []any{map[string]any{"credential_id": 1, "available": true, "weight": 10, "effective_weight": 10, "name": "key-1"}}}}})
}

func (s *Server) withIdempotency(w http.ResponseWriter, r *http.Request, body []byte, fn func() (int, any)) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		writeErr(w, 428, "IDEMPOTENCY_KEY_REQUIRED", "Idempotency-Key header is required")
		return
	}
	digest := r.Method + " " + r.URL.Path + " " + string(body)
	s.mu.Lock()
	prior, seen := s.idem[key]
	s.mu.Unlock()
	if seen {
		if prior.digest != digest {
			writeErr(w, 409, "IDEMPOTENCY_KEY_REUSED", "idempotency key reused with a different payload")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(prior.status)
		w.Write(prior.body)
		return
	}
	status, payload := fn()
	if status >= 400 {
		// Validation failures are not replayed by rc.67: only a canonical result is stored.
		if p, ok := payload.(map[string]any); ok {
			if code, _ := p["code"].(string); code != "" {
				message, _ := p["message"].(string)
				writeErr(w, status, code, message)
				return
			}
		}
		writeErr(w, status, "BAD_REQUEST", "request rejected")
		return
	}
	encoded, _ := json.Marshal(map[string]any{"code": 0, "message": "ok", "data": payload})
	s.mu.Lock()
	s.idem[key] = stored{digest: digest, status: status, body: encoded}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(encoded)
}

func (s *Server) takeFailure(key string) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	status, ok := s.FailOnce[key]
	if ok {
		delete(s.FailOnce, key)
	}
	return status, ok
}

func (s *Server) takeQueuedFailure(key string) (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	queue := s.FailQueue[key]
	if len(queue) == 0 {
		return 0, false
	}
	status := queue[0]
	if len(queue) == 1 {
		delete(s.FailQueue, key)
	} else {
		s.FailQueue[key] = queue[1:]
	}
	return status, true
}

func (s *Server) takeRaw(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.RawOnce[key]
	if ok {
		delete(s.RawOnce, key)
	}
	return raw, ok
}

func (s *Server) dropRequest(key string) bool {
	s.dropMu.Lock()
	defer s.dropMu.Unlock()
	if s.DropOnce[key] {
		delete(s.DropOnce, key)
		return true
	}
	if n := s.DropTimes[key]; n > 0 {
		if n == 1 {
			delete(s.DropTimes, key)
		} else {
			s.DropTimes[key] = n - 1
		}
		return true
	}
	return false
}

// RequestCount returns how many times a method+path was called.
func (s *Server) RequestCount(method, path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.Requests {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

// LastRequest returns the most recent recorded request for a method+path prefix.
func (s *Server) LastRequest(method, prefix string) (recorded, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.Requests) - 1; i >= 0; i-- {
		if s.Requests[i].Method == method && strings.HasPrefix(s.Requests[i].Path, prefix) {
			return s.Requests[i], true
		}
	}
	return recorded{}, false
}

func readBody(r *http.Request) []byte {
	defer r.Body.Close()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := r.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
		if len(buf) > 4<<20 {
			break
		}
	}
	return buf
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeData emits the rc.67 success envelope: an integer code of 0 on HTTP 200
// (not the HTTP status). Error envelopes carry a string code instead.
func writeData(w http.ResponseWriter, data any) {
	writeJSON(w, 200, map[string]any{"code": 0, "message": "ok", "data": data})
}

func writeDataEmpty(w http.ResponseWriter) {
	writeJSON(w, 200, map[string]any{"code": 0, "message": "ok"})
}

func writeRaw(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeErr(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"code": code, "message": message})
}

func writeErrData(w http.ResponseWriter, status int, code, message string, data any) {
	writeJSON(w, status, map[string]any{"code": code, "message": message, "data": data})
}

func errPayload(code, message string) map[string]any {
	return map[string]any{"code": code, "message": message}
}

func gjson(body []byte, key string) string {
	var m map[string]any
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return v
}

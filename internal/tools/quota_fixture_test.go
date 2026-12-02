package tools

// Synthetic upstream fixture for the subscription quota workflow. It models
// only the four documented read routes the workflow uses, with the pagination
// and clamp behaviour the real rc.67 control plane has: group listing accepts
// any page_size up to 100, credential collections accept exactly 20/50/100, and
// the home subscription widget is capped at four accounts.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/instances"
)

const (
	quotaFixtureKey = "quota-fixture-key"
	quotaEmail      = "alice@example.test"
)

type quotaWindow struct {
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
	SourceID    string
	Usage       *quotaUsage
}

type quotaUsage struct {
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

type quotaCredential struct {
	ID               uint64
	Mask             string
	Status           string
	AuthState        string
	PlanType         string
	Email            string
	ObservedAtMS     int64
	ObservationState string
	ResetCredits     *int64
	Windows          []quotaWindow
	History          []quotaHistoryWindow
	NoObservation    bool
}

type quotaHistoryWindow struct {
	Key      string
	ID       string
	SourceID string
	Label    string
	LabelKey string
	Scope    string
	Seconds  *int64
	Points   []quotaHistoryPoint
}

type quotaHistoryPoint struct {
	ObservedAtMS    int64
	UsedBasisPoints int64
	ResetAtMS       *int64
}

type quotaGroup struct {
	ID             uint64
	Name           string
	ChannelID      string
	ConnectionType string
	Enabled        bool
	Credentials    []quotaCredential
}

type quotaFixture struct {
	mu             sync.Mutex
	srv            *httptest.Server
	groups         []quotaGroup
	homeLimit      int
	totalOverride  map[uint64]int // group id -> falsified pagination.total_items
	failCredPage   map[string]int // "group:page" -> HTTP status
	failDetail     map[uint64]int // credential id -> HTTP status
	credPageCap    int            // effective page_size cap (0 = none)
	groupPageCap   int
	requestedPages []string // "group:page:page_size"
}

func newQuotaFixture(t *testing.T, groups ...quotaGroup) *quotaFixture {
	t.Helper()
	f := &quotaFixture{groups: groups, homeLimit: 4, totalOverride: map[uint64]int{},
		failCredPage: map[string]int{}, failDetail: map[uint64]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *quotaFixture) use(t *testing.T, h *harness) {
	t.Helper()
	t.Setenv("GPTLOAD_QUOTA_FIXTURE_KEY", quotaFixtureKey)
	h.api.Config.Instances[0] = config.InstanceConfig{
		ID: "test", BaseURL: f.srv.URL, AuthKeyEnv: "GPTLOAD_QUOTA_FIXTURE_KEY", AllowInsecureHTTP: true,
	}
	mgr, err := instances.New(h.api.Config)
	if err != nil {
		t.Fatalf("rebuild instances: %v", err)
	}
	h.api.Instances = mgr
}

func (f *quotaFixture) pages() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requestedPages...)
}

func (f *quotaFixture) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+quotaFixtureKey {
		writeFixtureError(w, http.StatusUnauthorized, "UNAUTHORIZED", "fixture auth")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch {
	case path == "/system/info":
		writeFixtureData(w, map[string]any{"version": "2.0.0-rc.67"})
	case path == "/home/subscription-accounts":
		f.writeHome(w)
	case path == "/groups":
		f.writeGroups(w, r)
	case len(parts) == 2 && parts[0] == "groups":
		f.writeGroup(w, parts[1])
	case len(parts) == 3 && parts[0] == "groups" && parts[2] == "credentials":
		f.writeCredentials(w, r, parts[1])
	case len(parts) == 4 && parts[0] == "groups" && parts[2] == "credentials":
		f.writeDetail(w, parts[1], parts[3])
	case len(parts) == 5 && parts[0] == "groups" && parts[2] == "credentials" && parts[4] == "quota-history":
		f.writeQuotaHistory(w, parts[1], parts[3])
	default:
		writeFixtureError(w, http.StatusNotFound, "ROUTE_NOT_FOUND", "no such fixture route")
	}
}

func (f *quotaFixture) group(id string) *quotaGroup {
	for i := range f.groups {
		if strconv.FormatUint(f.groups[i].ID, 10) == id {
			return &f.groups[i]
		}
	}
	return nil
}

func (f *quotaFixture) writeGroup(w http.ResponseWriter, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, g := range f.groups {
		if strconv.FormatUint(g.ID, 10) == id {
			writeFixtureData(w, map[string]any{"id": g.ID, "name": g.Name, "channel_id": g.ChannelID,
				"connection_type": g.ConnectionType, "enabled": g.Enabled, "priority": 0})
			return
		}
	}
	writeFixtureError(w, http.StatusNotFound, "NOT_FOUND", "group not found")
}

func (f *quotaFixture) writeGroups(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := atoiOr(q.Get("page"), 1)
	size := atoiOr(q.Get("page_size"), 20)
	if size > 100 || size < 1 {
		writeFixtureError(w, http.StatusBadRequest, "BAD_REQUEST", "page_size")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.groupPageCap > 0 && size > f.groupPageCap {
		size = f.groupPageCap
	}
	items := []any{}
	for _, g := range f.groups {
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
		available := 0
		for _, c := range g.Credentials {
			if c.Status == "active" {
				available++
			}
		}
		items = append(items, map[string]any{
			"id": g.ID, "name": g.Name, "channel_id": g.ChannelID, "connection_type": g.ConnectionType,
			"enabled": g.Enabled, "status": map[bool]string{true: "available", false: "disabled"}[g.Enabled],
			"credential_counts": map[string]any{"total": len(g.Credentials), "available": available,
				"cooldown": 0, "blacklisted": 0, "disabled": len(g.Credentials) - available},
		})
	}
	writeFixtureData(w, map[string]any{
		"observed_at_ms": 1700000000000,
		"summary":        map[string]any{"total": len(items), "available": len(items), "unavailable": 0, "disabled": 0},
		"items":          pageSlice(items, page, size),
		"pagination":     pageMeta(page, size, len(items)),
	})
}

func (f *quotaFixture) writeCredentials(w http.ResponseWriter, r *http.Request, gid string) {
	q := r.URL.Query()
	page := atoiOr(q.Get("page"), 1)
	size := atoiOr(q.Get("page_size"), 50)
	switch size {
	case 20, 50, 100:
	default:
		writeFixtureError(w, http.StatusBadRequest, "VALIDATION_FAILED", "page_size must be 20, 50 or 100")
		return
	}
	f.mu.Lock()
	f.requestedPages = append(f.requestedPages, fmt.Sprintf("%s:%d:%d", gid, page, size))
	failStatus := f.failCredPage[fmt.Sprintf("%s:%d", gid, page)]
	f.mu.Unlock()
	if failStatus != 0 {
		writeFixtureError(w, failStatus, "INJECTED_FAILURE", "injected credential page failure")
		return
	}
	g := f.group(gid)
	if g == nil {
		writeFixtureError(w, http.StatusNotFound, "NOT_FOUND", "group not found")
		return
	}
	f.mu.Lock()
	if f.credPageCap > 0 && size > f.credPageCap {
		size = f.credPageCap
	}
	total := len(g.Credentials)
	if override, ok := f.totalOverride[g.ID]; ok {
		total = override
	}
	f.mu.Unlock()
	items := []any{}
	for _, c := range g.Credentials {
		items = append(items, credentialItem(c, g))
	}
	writeFixtureData(w, map[string]any{
		"observed_at_ms":       1700000000000,
		"stats_window_seconds": 300,
		"summary": map[string]any{"total": len(g.Credentials), "available": len(g.Credentials),
			"cooldown": 0, "blacklisted": 0, "disabled": 0},
		"items":      pageSlice(items, page, size),
		"pagination": pageMeta(page, size, total),
	})
}

func (f *quotaFixture) writeDetail(w http.ResponseWriter, gid, cid string) {
	g := f.group(gid)
	if g == nil {
		writeFixtureError(w, http.StatusNotFound, "NOT_FOUND", "group not found")
		return
	}
	f.mu.Lock()
	failStatus := f.failDetail[parseUintOrZero(cid)]
	f.mu.Unlock()
	if failStatus != 0 {
		writeFixtureError(w, failStatus, "INJECTED_FAILURE", "injected detail failure")
		return
	}
	for _, c := range g.Credentials {
		if strconv.FormatUint(c.ID, 10) == cid {
			writeFixtureData(w, map[string]any{"credential": credentialItem(c, g), "observation": observation(c, true)})
			return
		}
	}
	writeFixtureError(w, http.StatusNotFound, "NOT_FOUND", "credential not found")
}

func (f *quotaFixture) writeQuotaHistory(w http.ResponseWriter, gid, cid string) {
	g := f.group(gid)
	if g == nil {
		writeFixtureError(w, http.StatusNotFound, "NOT_FOUND", "group not found")
		return
	}
	for _, c := range g.Credentials {
		if strconv.FormatUint(c.ID, 10) != cid {
			continue
		}
		windows := []any{}
		for _, h := range c.History {
			points := []any{}
			for _, p := range h.Points {
				entry := map[string]any{"observed_at_ms": p.ObservedAtMS, "used_basis_points": p.UsedBasisPoints}
				if p.ResetAtMS != nil {
					entry["reset_at_ms"] = *p.ResetAtMS
				}
				points = append(points, entry)
			}
			entry := map[string]any{"key": h.Key, "id": h.ID, "source_id": h.SourceID, "label": h.Label,
				"label_key": h.LabelKey, "scope": h.Scope, "points": points}
			if h.Seconds != nil {
				entry["window_seconds"] = *h.Seconds
			}
			windows = append(windows, entry)
		}
		writeFixtureData(w, map[string]any{"from_ms": 1, "to_ms": 2, "observed_at_ms": 3, "windows": windows})
		return
	}
	writeFixtureError(w, http.StatusNotFound, "NOT_FOUND", "credential not found")
}

func (f *quotaFixture) writeHome(w http.ResponseWriter) {
	f.mu.Lock()
	defer f.mu.Unlock()
	items := []any{}
	limit := f.homeLimit
	for _, g := range f.groups {
		if g.ConnectionType != "subscription" {
			continue
		}
		for _, c := range g.Credentials {
			if len(items) >= limit {
				break
			}
			items = append(items, map[string]any{
				"channel_id": g.ChannelID, "channel_name": "Codex", "channel_mark": "CX",
				"channel_icon": "codex", "capabilities": map[string]any{},
				"group_count": 1, "group_id": g.ID, "credential_key": "home-key-" + c.Mask,
				"available_group_count": 1, "credential": credentialItem(c, &g),
			})
		}
	}
	writeFixtureData(w, map[string]any{"observed_at_ms": 1700000000000, "items": items})
}

func credentialItem(c quotaCredential, g *quotaGroup) map[string]any {
	item := map[string]any{
		"credential_id": c.ID, "name": "cred-" + strconv.FormatUint(c.ID, 10),
		"mask": c.Mask, "configured_status": c.Status, "effective_status": effectiveStatus(c.Status),
		"weight": 1, "connection_type": g.ConnectionType, "secret_version": 1,
		"auth_state": c.AuthState, "recent_success_count": 0, "recent_failure_count": 0,
		"consecutive_failure_count": 0, "model_cooldowns": []any{},
		"account": map[string]any{"email": c.Email, "email_mask": maskEmail(c.Email),
			"plan_type": c.PlanType, "expires_at_ms": 1800000000000},
		"proxy":       map[string]any{"mode": "inherit"},
		"recovery":    map[string]any{"mode": "automatic", "automatic": true},
		"daily_usage": map[string]any{"window_seconds": 86400, "success_count": 3, "failure_count": 1, "data_complete": true},
	}
	if !c.NoObservation && g.ConnectionType == "subscription" {
		item["observation"] = observation(c, false)
	}
	return item
}

func observation(c quotaCredential, withUsage bool) map[string]any {
	state := c.ObservationState
	if state == "" {
		state = "fresh"
	}
	snapshot := map[string]any{"quota_windows": []any{}}
	windows := []any{}
	for _, w := range c.Windows {
		entry := map[string]any{
			"id": w.ID, "label": w.Label, "label_key": w.LabelKey, "scope": w.Scope,
			"unit": w.Unit, "state": w.State,
		}
		if w.Seconds != nil {
			entry["window_seconds"] = *w.Seconds
		}
		if w.Used != nil {
			entry["used"] = *w.Used
		}
		if w.Limit != nil {
			entry["limit"] = *w.Limit
		}
		if w.Remaining != nil {
			entry["remaining"] = *w.Remaining
		}
		if w.Utilization != nil {
			entry["utilization"] = *w.Utilization
		}
		if w.ResetAtMS != nil {
			entry["reset_at_ms"] = *w.ResetAtMS
		}
		if w.IsPrimary {
			entry["is_primary"] = true
		}
		if w.SourceID != "" {
			entry["source_id"] = w.SourceID
		}
		if w.Usage != nil && withUsage {
			entry["observed_usage"] = map[string]any{
				"window_start_ms": w.Usage.WindowStartMS, "window_end_ms": w.Usage.WindowEndMS,
				"source": w.Usage.Source, "data_complete": w.Usage.DataComplete,
				"usage_complete": w.Usage.UsageComplete, "pricing_complete": w.Usage.PricingComplete,
				"request_count": w.Usage.RequestCount, "input_tokens": w.Usage.InputTokens,
				"output_tokens": w.Usage.OutputTokens, "total_tokens": w.Usage.TotalTokens,
				"estimated_reference_cost_nano_usd": w.Usage.CostNano,
			}
		}
		windows = append(windows, entry)
	}
	snapshot["quota_windows"] = windows
	if c.ResetCredits != nil {
		snapshot["reset_credits_available"] = *c.ResetCredits
	}
	return map[string]any{"state": state, "snapshot": snapshot, "observation_version": 3,
		"observed_at_ms": c.ObservedAtMS}
}

// effectiveStatus mirrors the upstream split: configured active becomes
// effective available unless the account is cooling down or blacklisted.
func effectiveStatus(configured string) string {
	if configured == "active" {
		return "available"
	}
	if configured == "" {
		return "available"
	}
	return configured
}

func maskEmail(email string) string {
	if email == "" {
		return ""
	}
	at := strings.Index(email, "@")
	if at <= 1 {
		return "***" + email[at:]
	}
	return email[:1] + "***" + email[at:]
}

func pageSlice(items []any, page, size int) []any {
	if size < 1 || page < 1 {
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

func atoiOr(v string, fallback int) int {
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func parseUintOrZero(v string) uint64 {
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func writeFixtureData(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "message": "ok", "data": data})
}

func writeFixtureError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "message": message})
}

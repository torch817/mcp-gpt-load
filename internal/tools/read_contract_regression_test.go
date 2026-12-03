package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/artifacts"
	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/fakeapi"
	"github.com/torch817/mcp-gpt-load/internal/journal"
)

// rawEnvelope renders a documented upstream success envelope around data, for
// fakeapi.RawOnce.
func rawEnvelope(t *testing.T, data any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"code": 0, "message": "ok", "data": data})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func joined(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func toolSession(t *testing.T, h *harness, withResources bool) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	server := mcp.NewServer(&mcp.Implementation{Name: "read-contract", Version: "test"}, nil)
	Register(server, h.api)
	var err error
	if withResources {
		err = RegisterResources(server, h.api)
		if err != nil {
			t.Fatal(err)
		}
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (*mcp.CallToolResult, map[string]any, string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var text strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}
	var structured map[string]any
	if res.StructuredContent != nil {
		structured = asMap(t, res.StructuredContent)
	}
	return res, structured, text.String()
}

// --- Collections: logs ------------------------------------------------------

func TestReadContractLogsPageCompleteness(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	items := make([]any, 20)
	for i := range items {
		items[i] = map[string]any{"request_id": "r", "status": "success"}
	}
	h.fake.RawOnce["GET /logs"] = rawEnvelope(t, map[string]any{
		"items":      items,
		"pagination": map[string]any{"page": 1, "page_size": 20, "total_items": 500, "total_pages": 25},
	})
	env := mustOK(t)(h.api.logsList(h.ctx(), LogsListIn{Page: 1, PageSize: 20}))
	if env.Completeness == nil {
		t.Fatal("no completeness")
	}
	if !env.Completeness.Partial || !env.Completeness.Truncated {
		t.Fatalf("page 1/25 is reported complete: %+v", env.Completeness)
	}
	if env.Pagination == nil || env.Pagination.TotalPages != 25 {
		t.Fatalf("pagination was not carried: %+v", env.Pagination)
	}
	if !strings.Contains(joined(env.Completeness.DataQuality), "page 1 of 25") {
		t.Fatalf("no page note: %v", env.Completeness.DataQuality)
	}
}

func TestReadContractLogsCursorCompleteness(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /logs"] = rawEnvelope(t, map[string]any{
		"items":       []any{map[string]any{"request_id": "r1"}, map[string]any{"request_id": "r2"}},
		"next_cursor": "cursor-1",
	})
	env := mustOK(t)(h.api.logsList(h.ctx(), LogsListIn{}))
	if env.Pagination != nil {
		t.Fatalf("cursor page emitted a zeroed pagination object: %+v", env.Pagination)
	}
	if env.Completeness == nil || !env.Completeness.Partial || !env.Completeness.Truncated {
		t.Fatalf("cursor page with next_cursor is reported complete: %+v", env.Completeness)
	}
	if !strings.Contains(joined(env.Completeness.DataQuality), "next_cursor") {
		t.Fatalf("cursor truncation is not explained: %v", env.Completeness.DataQuality)
	}
}

// --- Collections: access keys, proxies, prices, models ---------------------

func TestReadContractAccessKeysCompleteness(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /access-keys"] = rawEnvelope(t, map[string]any{
		"summary":    map[string]any{},
		"items":      []any{map[string]any{"id": 1}},
		"pagination": map[string]any{"page": 1, "page_size": 20, "total_items": 250, "total_pages": 13},
	})
	env := mustOK(t)(h.api.accessKeysList(h.ctx(), AccessKeysListIn{Page: 1, PageSize: 20}))
	if env.Pagination == nil || env.Pagination.TotalPages != 13 {
		t.Fatalf("pagination lost: %+v", env.Pagination)
	}
	if env.Completeness == nil || !env.Completeness.Partial || !env.Completeness.Truncated {
		t.Fatalf("page 1/13 is reported complete: %+v", env.Completeness)
	}
}

func TestReadContractProxiesDerivesTotalPages(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	items := make([]any, 10)
	for i := range items {
		items[i] = map[string]any{"id": i}
	}
	h.fake.RawOnce["GET /proxies"] = rawEnvelope(t, map[string]any{
		"items": items, "total": 250, "page": 1, "page_size": 100,
	})
	env := mustOK(t)(h.api.proxiesList(h.ctx(), ProxiesListIn{Page: 1, PageSize: 100}))
	if env.Pagination == nil || env.Pagination.TotalPages != 3 {
		t.Fatalf("total_pages = %+v, want 3 derived from 250/100", env.Pagination)
	}
	if env.Completeness == nil || !env.Completeness.Partial || !env.Completeness.Truncated {
		t.Fatalf("non-final proxy page is reported complete: %+v", env.Completeness)
	}
}

func TestReadContractModelPricesScopeAndPagination(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	body := rawEnvelope(t, map[string]any{
		"items":      []any{map[string]any{"id": 20}},
		"pagination": map[string]any{"page": 1, "page_size": 20, "total_items": 40, "total_pages": 2},
	})
	h.fake.RawOnce["GET /model-prices"] = body
	env := mustOK(t)(h.api.modelPricesList(h.ctx(), ModelPricesListIn{Page: 1, PageSize: 20}))
	if env.Pagination == nil || env.Pagination.TotalPages != 2 {
		t.Fatalf("model prices pagination lost: %+v", env.Pagination)
	}
	if env.Completeness == nil {
		t.Fatal("model prices has no completeness")
	}
	quality := joined(env.Completeness.DataQuality)
	if !strings.Contains(quality, "in_use") || !strings.Contains(quality, "default") {
		t.Fatalf("default usage=in_use is not stated: %v", env.Completeness.DataQuality)
	}

	h.fake.RawOnce["GET /model-prices"] = body
	env = mustOK(t)(h.api.modelPricesList(h.ctx(), ModelPricesListIn{Usage: "all", Page: 1, PageSize: 20}))
	quality = joined(env.Completeness.DataQuality)
	if !strings.Contains(quality, "usage=all") || strings.Contains(quality, "default") {
		t.Fatalf("applied usage filter is not echoed: %v", env.Completeness.DataQuality)
	}
}

func TestReadContractModelsScopeAndPagination(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	body := rawEnvelope(t, map[string]any{
		"items":      []any{map[string]any{"id": "gpt-x"}},
		"pagination": map[string]any{"page": 1, "page_size": 20, "total_items": 60, "total_pages": 3},
	})
	h.fake.RawOnce["GET /models"] = body
	env := mustOK(t)(h.api.modelsList(h.ctx(), ModelsListIn{Page: 1, PageSize: 20}))
	if env.Pagination == nil || env.Pagination.TotalPages != 3 {
		t.Fatalf("models pagination lost: %+v", env.Pagination)
	}
	if env.Completeness == nil {
		t.Fatal("models has no completeness")
	}
	quality := joined(env.Completeness.DataQuality)
	if !strings.Contains(quality, "group_status") || !strings.Contains(quality, "enabled") || !strings.Contains(quality, "default") {
		t.Fatalf("default group_status=enabled is not stated: %v", env.Completeness.DataQuality)
	}

	h.fake.RawOnce["GET /models"] = body
	env = mustOK(t)(h.api.modelsList(h.ctx(), ModelsListIn{GroupStatus: "all", Page: 1, PageSize: 20}))
	quality = joined(env.Completeness.DataQuality)
	if !strings.Contains(quality, "group_status=all") {
		t.Fatalf("applied group_status filter is not echoed: %v", env.Completeness.DataQuality)
	}
}

func TestReadContractAccessKeysSortDoesNotAdvertiseRejectedValue(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	tools := listToolsInProcess(t, h)
	tool := findTool(t, tools, "gptload_access_keys_list")
	if tool.InputSchema == nil {
		t.Fatal("access keys list has no input schema")
	}
	schema, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schema, &doc); err != nil {
		t.Fatal(err)
	}
	sortDesc := doc.Properties["sort"].Description
	if !strings.HasPrefix(sortDesc, "updated_desc|cost_desc|expires_asc") {
		t.Fatalf("sort description no longer lists the accepted values first: %q", sortDesc)
	}
	if !strings.Contains(sortDesc, "rejects rpm_peak_desc") {
		t.Fatalf("the rejected sort is not explained: %q", sortDesc)
	}
}

// --- Resources: truncation must stay valid JSON ---------------------------

func TestReadContractResourceTruncationStaysValidJSON(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	channels := make([]any, 300)
	for i := range channels {
		channels[i] = map[string]any{"id": "chan", "name": strings.Repeat("x", 1200)}
	}
	h.fake.RawOnce["GET /channels"] = rawEnvelope(t, map[string]any{"items": channels, "total": len(channels)})
	h.fake.RawOnce["GET /models"] = rawEnvelope(t, map[string]any{
		"items": []any{}, "pagination": map[string]any{"page": 1, "page_size": 20, "total_items": 0, "total_pages": 0},
	})
	cs := toolSession(t, h, true)
	res, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "gptload://test/catalog"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Contents) != 1 {
		t.Fatalf("contents = %d", len(res.Contents))
	}
	content := res.Contents[0]
	if content.MIMEType != "application/json" {
		t.Fatalf("mime = %q", content.MIMEType)
	}
	if !json.Valid([]byte(content.Text)) {
		tail := content.Text
		if len(tail) > 80 {
			tail = tail[len(tail)-80:]
		}
		t.Fatalf("truncated application/json document is not valid JSON (tail %q)", tail)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(content.Text), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["truncated"] != true {
		t.Fatalf("truncation is not machine-readable: %v", doc)
	}
}

// --- Home views -------------------------------------------------------------

func TestReadContractHomeViewsCarryScopeNotes(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	dash := mustOK(t)(h.api.homeDashboard(h.ctx(), InstanceIn{}))
	if dash.Completeness == nil || !dash.Completeness.Partial {
		t.Fatalf("home dashboard has no partial marker: %+v", dash.Completeness)
	}
	if !strings.Contains(joined(dash.Completeness.DataQuality), "active") {
		t.Fatalf("active-only access keys are not stated: %v", dash.Completeness.DataQuality)
	}
	stats := mustOK(t)(h.api.homeStatistics(h.ctx(), InstanceIn{}))
	if stats.Completeness == nil || !stats.Completeness.Partial {
		t.Fatalf("home statistics has no partial marker: %+v", stats.Completeness)
	}
	quality := joined(stats.Completeness.DataQuality)
	if !strings.Contains(quality, "top-5") || !strings.Contains(quality, "24h") {
		t.Fatalf("top-5 / 24h scope is not stated: %v", stats.Completeness.DataQuality)
	}
}

// --- Shared collection helper ----------------------------------------------

func TestReadContractMissingPaginationIsNotComplete(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /groups"] = rawEnvelope(t, map[string]any{
		"items": []any{map[string]any{"id": 1}, map[string]any{"id": 2}},
	})
	env := mustOK(t)(h.api.groupsList(h.ctx(), GroupsListIn{}))
	if env.Completeness == nil || !env.Completeness.Partial {
		t.Fatalf("a response without pagination is treated as complete: %+v", env.Completeness)
	}
	if !strings.Contains(joined(env.Completeness.DataQuality), "no pagination") {
		t.Fatalf("missing pagination is not explained: %v", env.Completeness.DataQuality)
	}
}

// --- Local capped lists -----------------------------------------------------

func TestReadContractAuditLogReportsTruncation(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	for i := 0; i < 3; i++ {
		if err := h.api.Journal.Append(journal.Entry{Operation: "control.settings.update", Tool: "t", Status: journal.StatusApplied}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := h.api.auditLog(h.ctx(), AuditLogIn{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	doc := asMap(t, out)
	if len(out.Entries) != 2 {
		t.Fatalf("entries = %d, want limit 2", len(out.Entries))
	}
	if doc["truncated"] != true || doc["available"] != float64(3) || doc["omitted"] != float64(1) {
		t.Fatalf("newest-N truncation is not reported: %v", doc)
	}
}

func TestReadContractArtifactsListReportsTruncation(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	for i := 0; i < 3; i++ {
		if _, err := h.api.Artifacts.PutText(artifacts.KindReport, "text/markdown", []byte("x"), artifacts.Meta{
			Operation: "test", Instance: "test", Source: "test", Redacted: true, Note: "test",
		}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := h.api.artifactsList(h.ctx(), ArtifactsListIn{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	doc := asMap(t, out)
	if len(out.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(out.Items))
	}
	if doc["truncated"] != true || doc["omitted"] != float64(1) || doc["matched"] != float64(3) {
		t.Fatalf("artifact cap is not reported: %v", doc)
	}
}

// --- Model profile route (H12) ---------------------------------------------

func TestReadContractModelProfileGetSendsRequiredModel(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	cs := toolSession(t, h, false)

	res, _, text := callTool(t, cs, "gptload_model_profile_get", map[string]any{})
	if !res.IsError || !strings.Contains(strings.ToLower(text), "client_model") {
		t.Fatalf("a profile read without model must be refused, got isError=%v %q", res.IsError, text)
	}

	res, doc, text := callTool(t, cs, "gptload_model_profile_get", map[string]any{"client_model": "gpt-x"})
	if res.IsError {
		t.Fatalf("profile read failed: %s", text)
	}
	if data, ok := doc["data"].(map[string]any); ok {
		doc = data
	}
	if doc["client_model"] != "gpt-x" {
		t.Fatalf("profile response is not the upstream single-profile document: %v", doc)
	}
	if _, ok := doc["effective"]; !ok {
		t.Fatalf("profile response has no effective profile: %v", doc)
	}
	found := false
	if req, ok := h.fake.LastRequest("GET", "/api/models/profile"); ok {
		found = true
		if !strings.Contains(req.Query, "model=gpt-x") {
			t.Fatalf("profile request did not send model=gpt-x: %q", req.Query)
		}
	}
	if !found {
		t.Fatal("no /models/profile request reached the upstream")
	}
}

// --- change_impact ----------------------------------------------------------

func TestReadContractChangeImpactStatesSkippedRouteChecks(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	out, err := h.api.changeImpact(h.ctx(), ImpactIn{GroupIDs: []uint64{1}})
	if err != nil {
		t.Fatal(err)
	}
	doc := asMap(t, out)
	text := joined(doc["facts"])
	if !strings.Contains(text, "route checks were skipped") {
		t.Fatalf("skipped route checks are not stated: %v", doc["facts"])
	}

	out, err = h.api.changeImpact(h.ctx(), ImpactIn{AccessKeyIDs: []uint64{10}})
	if err != nil {
		t.Fatal(err)
	}
	doc = asMap(t, out)
	if !strings.Contains(joined(doc["warnings"]), "without models") {
		t.Fatalf("access_key_ids without models is silent: %v", doc["warnings"])
	}
}

// --- Diagnosis --------------------------------------------------------------

func TestReadContractDiagnoseUsesObservedBooleanVocabulary(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	out, err := h.api.requestDiagnose(h.ctx(), DiagnoseIn{RequestID: "req-keyed", CheckRoute: true})
	if err != nil {
		t.Fatal(err)
	}
	facts := joined(out.Facts)
	if !strings.Contains(facts, "routable=true") {
		t.Fatalf("routable boolean is not rendered as an observed value: %v", out.Facts)
	}
	if strings.Contains(facts, "routable=configured") || strings.Contains(facts, "routable=disabled") {
		t.Fatalf("config-state vocabulary is used for an observed boolean: %v", out.Facts)
	}
}

func TestReadContractDiagnoseLabelsAssumedProtocol(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /logs/req-np"] = rawEnvelope(t, map[string]any{
		"request_id": "req-np", "status": "success", "client_model": "gpt-x", "access_key_id": 10,
	})
	out, err := h.api.requestDiagnose(h.ctx(), DiagnoseIn{RequestID: "req-np", CheckRoute: true})
	if err != nil {
		t.Fatal(err)
	}
	doc := asMap(t, out)
	if doc["route_protocol_assumed"] != true {
		t.Fatalf("the assumed protocol is not marked: %v", doc)
	}
	if !strings.Contains(joined(out.Warnings), "protocol") || !strings.Contains(joined(out.Warnings), "assumed") {
		t.Fatalf("no warning says the protocol was assumed: %v", out.Warnings)
	}
}

func TestReadContractDiagnoseReportsMissingClientModel(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /logs/req-nm"] = rawEnvelope(t, map[string]any{
		"request_id": "req-nm", "status": "success", "access_key_id": 10,
	})
	before := h.fake.RequestCount("POST", "/api/route/inspect")
	out, err := h.api.requestDiagnose(h.ctx(), DiagnoseIn{RequestID: "req-nm", CheckRoute: true})
	if err != nil {
		t.Fatal(err)
	}
	after := h.fake.RequestCount("POST", "/api/route/inspect")
	if after != before {
		t.Fatalf("route/inspect was called without a client_model")
	}
	if !strings.Contains(joined(out.Facts), "client_model") {
		t.Fatalf("the skipped route check is not stated as a fact: %v", out.Facts)
	}
	if !strings.Contains(joined(out.Warnings), "route/inspect was not called") {
		t.Fatalf("the skipped route check is not in warnings: %v", out.Warnings)
	}
}

// --- Usage comparison -------------------------------------------------------

func TestReadContractCompareNotesCarryWindowIdentity(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.UsageSequence = []*fakeapi.UsageFixture{
		{RequestCount: 200, SuccessCount: 200, TotalTokens: 1000, CostNano: "1000", UsageMissing: 3},
		{RequestCount: 0, CostNano: "0"},
	}
	out, err := h.api.usageCompare(h.ctx(), UsageCompareIn{FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000})
	if err != nil {
		t.Fatal(err)
	}
	quality := joined(out.Health)
	if !strings.Contains(quality, "previous window") || !strings.Contains(quality, "current window") {
		t.Fatalf("data-quality notes do not name their window: %v", out.Health)
	}
}

func TestReadContractCompareLabelsOverlapWithoutRejecting(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	out, err := h.api.usageCompare(h.ctx(), UsageCompareIn{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000,
		PrevFromMS: 1_699_998_000_000, PrevToMS: 1_700_001_600_000,
	})
	if err != nil {
		t.Fatalf("a valid overlapping comparison must not be rejected: %v", err)
	}
	doc := asMap(t, out)
	if doc["windows_overlap"] != true {
		t.Fatalf("overlap is not labelled: %v", doc)
	}
	notes := joined(out.Notes)
	if !strings.Contains(notes, "overlap") || !strings.Contains(notes, "independent") {
		t.Fatalf("overlap is not explained: %v", out.Notes)
	}
}

// --- Usage summary: filters and requested interval -------------------------

func TestReadContractUsageSummaryEchoesFiltersAndRequestedInterval(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /usage"] = rawEnvelope(t, map[string]any{
		"granularity": "hour", "bucket_width_ms": 3600000, "observed_at_ms": 1,
		"summary": map[string]any{"request_count": 5, "estimated_cost_nano_usd": "10"},
		"series":  []any{}, "distributions": map[string]any{"model": map[string]any{}}, "collection_health": map[string]any{},
	})
	out, err := h.api.usageSummary(h.ctx(), UsageFilters{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000, GroupID: ptr(uint64(1)),
	})
	if err != nil {
		t.Fatal(err)
	}
	doc := asMap(t, out)
	filters, _ := doc["filters"].(map[string]any)
	if filters["from_ms"] != "1700000000000" || filters["to_ms"] != "1700003600000" || filters["group_id"] != "1" {
		t.Fatalf("applied filters are not echoed: %v", doc["filters"])
	}
	requested, _ := doc["requested_interval_utc"].(map[string]any)
	if requested["from_ms"] != float64(1_700_000_000_000) || requested["to_ms"] != float64(1_700_003_600_000) {
		t.Fatalf("requested interval is not recorded: %v", doc["requested_interval_utc"])
	}
	quality := joined(doc["data_quality"])
	if !strings.Contains(quality, "omitted") && !strings.Contains(quality, "absent") {
		t.Fatalf("an omitted upstream interval is not flagged: %v", doc["data_quality"])
	}
}

// --- Usage report -----------------------------------------------------------

func TestReadContractUsageReportPreservesReportWhenArtifactWriteFails(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	if err := os.Chmod(h.artRoot, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(h.artRoot, 0o700) })

	out, err := h.api.usageReport(h.ctx(), UsageReportIn{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000, Format: "markdown",
	})
	if err != nil {
		t.Fatalf("artifact failure destroyed the successful report: %v", err)
	}
	if out.ReportText == "" || out.Report == nil {
		t.Fatalf("report_text/Report were discarded: %+v", out)
	}
	doc := asMap(t, out)
	if doc["artifact_error"] == "" || doc["artifact_error"] == nil {
		t.Fatalf("artifact failure is not reported: %v", doc)
	}
	if !strings.Contains(joined(out.Warnings), "not persisted") {
		t.Fatalf("warnings do not say the artifact was not persisted: %v", out.Warnings)
	}
}

func TestReadContractUsageReportValidatesTimezoneAndLabelsIt(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	_, err := h.api.usageReport(h.ctx(), UsageReportIn{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000, Format: "markdown", DisplayTZ: "Not/AZone",
	})
	mustCode(t, err, "INVALID_PARAMETER")

	persist := false
	out, err := h.api.usageReport(h.ctx(), UsageReportIn{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000, Format: "markdown",
		DisplayTZ: "Europe/Moscow", Persist: &persist,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.ReportText, "label") || !strings.Contains(out.ReportText, "UTC") {
		t.Fatalf("display timezone is presented as a display rather than a label:\n%s", out.ReportText)
	}
}

// --- Route matrix completeness ---------------------------------------------

func TestReadContractRouteMatrixReportsRowCompleteness(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	out, err := h.api.routeMatrix(h.ctx(), RouteMatrixIn{
		Protocol: "openai-completions", Models: []string{"gpt-x", "missing-model"}, AccessKeyIDs: []uint64{10, 999},
	})
	if err != nil {
		t.Fatal(err)
	}
	doc := asMap(t, out)
	if doc["requested_rows"] != float64(4) || doc["completed_rows"] != float64(2) || doc["complete"] != false {
		t.Fatalf("dropped rows are not counted: %v", doc)
	}
}

func TestReadContractRouteInspectFlagsEchoMismatch(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["POST /route/inspect"] = rawEnvelope(t, map[string]any{
		"observed_at_ms": 1, "snapshot_revision": 7, "route_strategy": "priority",
		"protocol": "anthropic", "operation": "chat", "route_requirement": "model_supported",
		"external_model": "other-model", "access_key": map[string]any{"id": 10},
		"routable": true, "reason_code": "ok", "groups": []any{},
	})
	out, err := h.api.routeInspect(h.ctx(), RouteInspectIn{
		Protocol: "openai-completions", ExternalModel: "gpt-x", AccessKeyID: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	notes := joined(out.Notes)
	if !strings.Contains(notes, "echoed protocol") || !strings.Contains(notes, "echoed external_model") {
		t.Fatalf("request/response echo mismatch is not flagged: %v", out.Notes)
	}

	h.fake.RawOnce["POST /route/inspect"] = rawEnvelope(t, map[string]any{
		"observed_at_ms": 1, "snapshot_revision": 7, "route_strategy": "priority",
		"protocol": "anthropic", "operation": "chat", "route_requirement": "model_supported",
		"external_model": nil, "access_key": map[string]any{"id": 10},
		"routable": true, "reason_code": "ok", "groups": []any{},
	})
	out, err = h.api.routeInspect(h.ctx(), RouteInspectIn{
		Protocol: "openai-completions", ExternalModel: "gpt-x", AccessKeyID: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(joined(out.Notes), "echoed external_model") {
		t.Fatalf("a null external_model echo is reported as a mismatch: %v", out.Notes)
	}
}

// --- Credentials ------------------------------------------------------------

func TestReadContractQuotaHistoryDerivesFromStringNumbers(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /groups/1/credentials/1/quota-history"] = rawEnvelope(t, map[string]any{
		"from_ms": 1, "to_ms": 2, "observed_at_ms": 3,
		"windows": []any{map[string]any{
			"id": "primary", "window_seconds": "604800",
			"points": []any{map[string]any{"used_basis_points": "250"}},
		}},
	})
	env := mustOK(t)(h.api.credentialQuotaHistory(h.ctx(), QuotaHistoryIn{
		GroupID: 1, CredentialID: 1, FromMS: 1_796_000_000_000, ToMS: 1_796_300_000_000,
	}))
	var doc struct {
		Windows []struct {
			WindowKind string `json:"window_kind"`
			Points     []struct {
				UsedPercent *float64 `json:"used_percent"`
			} `json:"points"`
		} `json:"windows"`
	}
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Windows[0].WindowKind != "7d" {
		t.Fatalf("string window_seconds was not derived: %+v", doc.Windows[0])
	}
	if doc.Windows[0].Points[0].UsedPercent == nil || *doc.Windows[0].Points[0].UsedPercent != 2.5 {
		t.Fatalf("string used_basis_points was not derived: %+v", doc.Windows[0].Points[0])
	}
	if !strings.Contains(joined(env.Warnings), "string") {
		t.Fatalf("degraded derivation is not explained: %v", env.Warnings)
	}
}

func TestReadContractCredentialGetKeepsRawPayloadAndAddsSemantics(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /groups/1/credentials/1"] = rawEnvelope(t, map[string]any{
		"credential_id": 1, "name": "c", "mask": "m",
		"observation": map[string]any{
			"state": "fresh", "observed_at_ms": 1,
			"snapshot": map[string]any{
				"quota_windows": []any{map[string]any{
					"id": "primary", "window_seconds": 18000, "used": 3, "limit": 100,
					"observed_usage": map[string]any{"estimated_reference_cost_nano_usd": "1234500000000", "request_count": 42},
				}},
			},
		},
	})
	env := mustOK(t)(h.api.credentialGet(h.ctx(), CredentialIn{GroupID: 1, CredentialID: 1}))
	var doc map[string]any
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatal(err)
	}
	obs, _ := doc["observation"].(map[string]any)
	snapshot, _ := obs["snapshot"].(map[string]any)
	windows, _ := snapshot["quota_windows"].([]any)
	if len(windows) != 1 {
		t.Fatalf("raw quota windows were replaced: %v", snapshot)
	}
	window, _ := windows[0].(map[string]any)
	if window["window_seconds"] != float64(18000) || window["window_kind"] != "5h" {
		t.Fatalf("raw window_seconds was not preserved with derived kind: %v", window)
	}
	usage, _ := window["observed_usage"].(map[string]any)
	if usage["estimated_reference_cost_nano_usd"] != "1234500000000" {
		t.Fatalf("raw reference cost was replaced: %v", usage)
	}
	warnings := joined(env.Warnings)
	if !strings.Contains(warnings, "reference") || !strings.Contains(warnings, "not money charged") {
		t.Fatalf("reference-cost semantics are absent: %v", env.Warnings)
	}
}

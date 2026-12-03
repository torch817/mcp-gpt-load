// This test exercises an already-installed gpt-load-mcp binary over stdio. It
// is skipped unless GPTLOAD_MCP_BIN points at that binary, so the normal suite
// still builds its own. Run it after an install:
//
//	GPTLOAD_MCP_BIN=$HOME/.local/bin/gpt-load-mcp go test ./tests/stdio -run TestInstalledBinary -v
package stdio_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/fakeapi"
)

func installedBinary(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("GPTLOAD_MCP_BIN")
	if bin == "" {
		t.Skip("GPTLOAD_MCP_BIN is not set")
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("installed binary %q: %v", bin, err)
	}
	return bin
}

type toolResult struct {
	IsError           bool            `json:"isError"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	Content           []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

func (s *session) callTool(name string, args map[string]any) toolResult {
	s.t.Helper()
	call := s.call("tools/call", map[string]any{"name": name, "arguments": args})
	if call.Error != nil {
		s.t.Fatalf("%s protocol error: %+v", name, call.Error)
	}
	var res toolResult
	if err := json.Unmarshal(call.Result, &res); err != nil {
		s.t.Fatalf("%s result: %v (%s)", name, err, call.Result)
	}
	return res
}

func rawEnvelope(t *testing.T, data any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"code": 0, "message": "ok", "data": data})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestInstalledBinaryReadContract(t *testing.T) {
	bin := installedBinary(t)
	fake := fakeapi.New().Seed()
	defer fake.Close()
	dir := t.TempDir()
	cfg := writeConfig(t, dir, fake.URL, "observer")
	s := startSession(t, bin, cfg, fake.AuthKey)
	s.call("initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "installed-binary", "version": "1"},
	})
	s.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	t.Run("tools/list keeps 116 and the new input", func(t *testing.T) {
		res := s.call("tools/list", map[string]any{})
		var listed struct {
			Tools []struct {
				Name        string          `json:"name"`
				InputSchema json.RawMessage `json:"inputSchema"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(res.Result, &listed); err != nil {
			t.Fatal(err)
		}
		if len(listed.Tools) != 116 {
			t.Fatalf("tools/list = %d, want 116", len(listed.Tools))
		}
		for _, tool := range listed.Tools {
			switch tool.Name {
			case "gptload_model_profile_get":
				if !strings.Contains(string(tool.InputSchema), "client_model") {
					t.Fatalf("model_profile_get input schema has no client_model: %s", tool.InputSchema)
				}
			case "gptload_access_keys_list":
				var schema struct {
					Properties map[string]struct {
						Description string `json:"description"`
					} `json:"properties"`
				}
				if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
					t.Fatal(err)
				}
				desc := schema.Properties["sort"].Description
				if !strings.HasPrefix(desc, "updated_desc|cost_desc|expires_asc") {
					t.Fatalf("access key sort still advertises the rejected value: %q", desc)
				}
			}
		}
	})

	t.Run("logs page and cursor coverage", func(t *testing.T) {
		items := make([]any, 20)
		for i := range items {
			items[i] = map[string]any{"request_id": "r", "status": "success"}
		}
		fake.RawOnce["GET /logs"] = rawEnvelope(t, map[string]any{
			"items": items, "pagination": map[string]any{"page": 1, "page_size": 20, "total_items": 500, "total_pages": 25},
		})
		res := s.callTool("gptload_logs_list", map[string]any{"page": 1, "page_size": 20})
		if res.IsError {
			t.Fatalf("logs page failed: %s", res.Content[0].Text)
		}
		var env struct {
			Pagination struct {
				TotalPages int64 `json:"total_pages"`
			} `json:"pagination"`
			Completeness struct {
				Partial   bool `json:"partial"`
				Truncated bool `json:"truncated"`
			} `json:"completeness"`
		}
		if err := json.Unmarshal(res.StructuredContent, &env); err != nil {
			t.Fatal(err)
		}
		if env.Pagination.TotalPages != 25 || !env.Completeness.Partial || !env.Completeness.Truncated {
			t.Fatalf("page 1/25 is not marked partial: %+v", env)
		}

		fake.RawOnce["GET /logs"] = rawEnvelope(t, map[string]any{
			"items": []any{map[string]any{"request_id": "r1"}}, "next_cursor": "c1",
		})
		res = s.callTool("gptload_logs_list", map[string]any{})
		var cursorEnv struct {
			Pagination   json.RawMessage `json:"pagination"`
			Completeness struct {
				Partial   bool `json:"partial"`
				Truncated bool `json:"truncated"`
			} `json:"completeness"`
		}
		if err := json.Unmarshal(res.StructuredContent, &cursorEnv); err != nil {
			t.Fatal(err)
		}
		if len(cursorEnv.Pagination) != 0 {
			t.Fatalf("cursor mode emitted pagination: %s", cursorEnv.Pagination)
		}
		if !cursorEnv.Completeness.Partial || !cursorEnv.Completeness.Truncated {
			t.Fatalf("cursor mode is not marked truncated: %+v", cursorEnv.Completeness)
		}
	})

	t.Run("log_get labels a withheld body", func(t *testing.T) {
		res := s.callTool("gptload_log_get", map[string]any{"request_id": "req-1"})
		if res.IsError {
			t.Fatalf("log_get failed: %s", res.Content[0].Text)
		}
		var env struct {
			Completeness struct {
				DataQuality []string `json:"data_quality"`
			} `json:"completeness"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(res.StructuredContent, &env); err != nil {
			t.Fatal(err)
		}
		if _, leaked := env.Data["request_body"]; leaked {
			t.Fatal("request_body leaked without include_request_body")
		}
		if !strings.Contains(strings.Join(env.Completeness.DataQuality, " "), "withheld") {
			t.Fatalf("withheld body is not labelled: %v", env.Completeness.DataQuality)
		}
	})

	t.Run("collection health marks a missing usage member", func(t *testing.T) {
		fake.RawOnce["GET /usage"] = rawEnvelope(t, map[string]any{
			"granularity": "hour", "bucket_width_ms": 3600000, "observed_at_ms": 1,
			"summary": map[string]any{"request_count": 1},
		})
		res := s.callTool("gptload_collection_health", map[string]any{"from_ms": 1000, "to_ms": 2000})
		if res.IsError {
			t.Fatalf("collection_health failed: %s", res.Content[0].Text)
		}
		if !strings.Contains(string(res.StructuredContent), `"usage_collection_health_missing":true`) {
			t.Fatalf("missing collection_health member is not marked: %s", res.StructuredContent)
		}
	})

	t.Run("usage summary echoes filters and requested interval", func(t *testing.T) {
		fake.RawOnce["GET /usage"] = rawEnvelope(t, map[string]any{
			"granularity": "hour", "bucket_width_ms": 3600000, "observed_at_ms": 1,
			"summary": map[string]any{"request_count": 5}, "series": []any{},
			"distributions": map[string]any{"model": map[string]any{}}, "collection_health": map[string]any{},
		})
		res := s.callTool("gptload_usage_summary", map[string]any{
			"from_ms": 1700000000000, "to_ms": 1700003600000, "group_id": 1,
		})
		if res.IsError {
			t.Fatalf("usage summary failed: %s", res.Content[0].Text)
		}
		var out struct {
			Requested struct {
				FromMS int64 `json:"from_ms"`
				ToMS   int64 `json:"to_ms"`
			} `json:"requested_interval_utc"`
			Filters     map[string]string `json:"filters"`
			DataQuality []string          `json:"data_quality"`
		}
		if err := json.Unmarshal(res.StructuredContent, &out); err != nil {
			t.Fatal(err)
		}
		if out.Requested.FromMS != 1700000000000 || out.Filters["group_id"] != "1" {
			t.Fatalf("filters/requested interval are missing: %+v", out)
		}
		if !strings.Contains(strings.Join(out.DataQuality, " "), "omitted") {
			t.Fatalf("omitted interval is not flagged: %v", out.DataQuality)
		}
	})

	t.Run("usage compare labels overlap", func(t *testing.T) {
		fake.UsageSequence = []*fakeapi.UsageFixture{
			{RequestCount: 2, CostNano: "10"},
			{RequestCount: 1, CostNano: "5"},
		}
		res := s.callTool("gptload_usage_compare", map[string]any{
			"from_ms": 1700000000000, "to_ms": 1700003600000,
			"prev_from_ms": 1699998000000, "prev_to_ms": 1700001600000,
		})
		if res.IsError {
			t.Fatalf("overlapping compare failed: %s", res.Content[0].Text)
		}
		var out struct {
			Overlap bool     `json:"windows_overlap"`
			Notes   []string `json:"notes"`
		}
		if err := json.Unmarshal(res.StructuredContent, &out); err != nil {
			t.Fatal(err)
		}
		if !out.Overlap || !strings.Contains(strings.Join(out.Notes, " "), "independent") {
			t.Fatalf("overlap is not labelled: %+v", out)
		}
	})

	t.Run("model profile requires and sends the model", func(t *testing.T) {
		res := s.callTool("gptload_model_profile_get", map[string]any{})
		if !res.IsError {
			t.Fatalf("a profile read without client_model succeeded")
		}
		res = s.callTool("gptload_model_profile_get", map[string]any{"client_model": "gpt-x"})
		if res.IsError {
			t.Fatalf("profile read failed: %s", res.Content[0].Text)
		}
		if req, ok := fake.LastRequest("GET", "/api/models/profile"); !ok || !strings.Contains(req.Query, "model=gpt-x") {
			t.Fatalf("installed binary did not send model=gpt-x: %+v", req)
		}
	})

	t.Run("resource truncation is valid JSON", func(t *testing.T) {
		channels := make([]any, 300)
		for i := range channels {
			channels[i] = map[string]any{"id": "chan", "name": strings.Repeat("x", 1200)}
		}
		fake.RawOnce["GET /channels"] = rawEnvelope(t, map[string]any{"items": channels, "total": len(channels)})
		fake.RawOnce["GET /models"] = rawEnvelope(t, map[string]any{
			"items": []any{}, "pagination": map[string]any{"page": 1, "page_size": 20, "total_items": 0, "total_pages": 0},
		})
		res := s.call("resources/read", map[string]any{"uri": "gptload://local/catalog"})
		var read struct {
			Contents []struct {
				MIMEType string `json:"mimeType"`
				Text     string `json:"text"`
			} `json:"contents"`
		}
		if err := json.Unmarshal(res.Result, &read); err != nil {
			t.Fatal(err)
		}
		if len(read.Contents) != 1 || read.Contents[0].MIMEType != "application/json" {
			t.Fatalf("unexpected resource result: %+v", read)
		}
		if !json.Valid([]byte(read.Contents[0].Text)) {
			t.Fatalf("truncated resource is not valid JSON")
		}
		if !strings.Contains(read.Contents[0].Text, `"truncated": true`) {
			t.Fatalf("truncation is not machine-readable: %s", read.Contents[0].Text[:200])
		}
	})
}

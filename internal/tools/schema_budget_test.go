package tools

// Schema-budget regression for the 115-tool discovery frame. The baseline
// honestly measured 993,159 bytes, 91.3% of it output schemas, and 73.6% of the
// whole payload was the never-assigned Envelope.Report field. The budget is a
// contract guard, not a one-off snapshot of one build.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/contracts"
)

const (
	maxToolsListBytes   = 300_000
	maxEnvelopeToolJSON = 3_000
	maxUsageToolJSON    = 10_000
)

func listToolsInProcess(t *testing.T, h *harness) []*mcp.Tool {
	t.Helper()
	ctx := context.Background()
	server := mcp.NewServer(&mcp.Implementation{Name: "schema-budget", Version: "test"}, nil)
	Register(server, h.api)
	st, ct := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	clientSession, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = clientSession.Close() })
	res, err := clientSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	return res.Tools
}

// TestToolsListSchemaBudget pins the measured post-fix payload: every tool
// still declares an output schema, names are exactly the registry's 115, the
// total is under 300 KB, the 84 Envelope tools stay under 3 KB each (a global
// 3 KB cap is impossible: the typed usage tools are larger by design), and the
// usage tools stay under 10 KB with usage_report.report preserved.
func TestToolsListSchemaBudget(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	tools := listToolsInProcess(t, h)

	want := contracts.Tools()
	if len(tools) != len(want) {
		t.Fatalf("tools/list returned %d tools, registry promises %d", len(tools), len(want))
	}
	gotNames := make(map[string]bool, len(tools))
	total := 0
	outBytes := map[string]int{}
	schemaProps := map[string]map[string]any{}
	required := map[string]map[string]bool{}
	for _, tool := range tools {
		gotNames[tool.Name] = true
		if tool.OutputSchema == nil {
			t.Errorf("%s has no output schema", tool.Name)
			continue
		}
		raw, err := json.Marshal(tool)
		if err != nil {
			t.Fatalf("marshal %s: %v", tool.Name, err)
		}
		total += len(raw)
		wire, err := json.Marshal(tool.OutputSchema)
		if err != nil {
			t.Fatalf("marshal output schema %s: %v", tool.Name, err)
		}
		outBytes[tool.Name] = len(wire)
		var schema map[string]any
		if err := json.Unmarshal(wire, &schema); err != nil {
			t.Fatalf("decode output schema %s: %v", tool.Name, err)
		}
		props, _ := schema["properties"].(map[string]any)
		schemaProps[tool.Name] = props
		req := map[string]bool{}
		if list, ok := schema["required"].([]any); ok {
			for _, item := range list {
				if name, ok := item.(string); ok {
					req[name] = true
				}
			}
		}
		required[tool.Name] = req
	}
	for _, name := range want {
		if !gotNames[name] {
			t.Errorf("registry tool %s is missing from tools/list", name)
		}
	}
	if len(gotNames) != len(want) {
		t.Errorf("tools/list has %d unique names, registry promises %d", len(gotNames), len(want))
	}
	if total > maxToolsListBytes {
		t.Fatalf("tools/list payload is %d bytes, budget is %d", total, maxToolsListBytes)
	}
	t.Logf("tools/list per-tool JSON total = %d bytes, %d tools", total, len(tools))

	envelopeTools := 0
	for _, tool := range tools {
		props := schemaProps[tool.Name]
		req := required[tool.Name]
		_, isEnvelope := props["operation"]
		if _, ok := props["effect"]; !ok {
			isEnvelope = false
		}
		if !isEnvelope {
			continue
		}
		envelopeTools++
		for _, field := range []string{"instance_id", "operation", "observed_at", "provenance", "effect"} {
			if !req[field] {
				t.Errorf("%s: envelope output schema no longer requires %s", tool.Name, field)
			}
		}
		if _, dead := props["report"]; dead {
			t.Errorf("%s still advertises the dead Envelope.report field", tool.Name)
		}
		raw, _ := json.Marshal(tool)
		_ = raw
		if outBytes[tool.Name] > maxEnvelopeToolJSON {
			t.Errorf("%s output schema is %d bytes, envelope budget is %d", tool.Name, outBytes[tool.Name], maxEnvelopeToolJSON)
		}
	}
	if envelopeTools != 84 {
		t.Fatalf("found %d Envelope tools, expected 84", envelopeTools)
	}

	for _, name := range []string{"gptload_usage_report", "gptload_usage_summary", "gptload_usage_compare"} {
		if outBytes[name] > maxUsageToolJSON {
			t.Errorf("%s output schema is %d bytes, usage budget is %d", name, outBytes[name], maxUsageToolJSON)
		}
	}
	report := schemaProps["gptload_usage_report"]
	if _, ok := report["report"]; !ok {
		t.Fatal("usage_report lost its structured report output field")
	}
	if !required["gptload_usage_report"]["report"] {
		t.Fatal("usage_report.report must stay required")
	}
}

func findTool(t *testing.T, tools []*mcp.Tool, name string) *mcp.Tool {
	t.Helper()
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %s is missing", name)
	return nil
}

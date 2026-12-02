// Package stdio_test exercises the packaged binary the way a real MCP client
// does: newline-delimited JSON-RPC over stdin/stdout against a local fake API.
package stdio_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/contracts"
	"github.com/torch817/mcp-gpt-load/internal/fakeapi"
)

func buildBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "gpt-load-mcp")
	cmd := exec.Command("go", "build", "-trimpath", "-o", bin, "./cmd/gpt-load-mcp")
	cmd.Dir = "../.."
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build failed: %v\n%s", err, out)
	}
	return bin
}

func writeConfig(t *testing.T, dir, baseURL, role string) string {
	t.Helper()
	cfg := map[string]any{
		"instances": []map[string]any{{
			"id": "local", "base_url": baseURL, "auth_key_env": "GPTLOAD_STDIO_KEY", "allow_insecure_http": true,
		}},
		"policy":    map[string]any{"role": role, "allow_unapproved_apply": false},
		"state_dir": filepath.Join(dir, "state"),
		"artifacts": map[string]any{"root": filepath.Join(dir, "artifacts")},
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type session struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  *os.File
	stdout *bufio.Reader
	stderr *lockedBuffer
	nextID int
}

func startSession(t *testing.T, bin, configPath, authKey string) *session {
	t.Helper()
	cmd := exec.Command(bin, "serve", "--config", configPath)
	cmd.Env = append(os.Environ(), "GPTLOAD_STDIO_KEY="+authKey)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr lockedBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &session{t: t, cmd: cmd, stdin: stdin.(*os.File), stdout: bufio.NewReaderSize(stdout, 1<<20), stderr: &stderr}
	t.Cleanup(func() {
		_ = s.stdin.Close()
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
		}
		if t.Failed() {
			t.Logf("stderr:\n%s", s.stderr.String())
		}
	})
	return s
}

func (s *session) send(v any) {
	s.t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.stdin.Write(append(raw, '\n')); err != nil {
		s.t.Fatalf("write to server: %v", err)
	}
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (s *session) read(timeout time.Duration) response {
	s.t.Helper()
	type line struct {
		text string
		err  error
	}
	ch := make(chan line, 1)
	go func() {
		text, err := s.stdout.ReadString('\n')
		ch <- line{text, err}
	}()
	select {
	case got := <-ch:
		if got.err != nil && got.text == "" {
			s.t.Fatalf("reading stdout: %v", got.err)
		}
		text := strings.TrimSpace(got.text)
		if !json.Valid([]byte(text)) {
			s.t.Fatalf("stdout carried a non-JSON line (stdout must be protocol-only): %q", text)
		}
		var resp response
		if err := json.Unmarshal([]byte(text), &resp); err != nil {
			s.t.Fatalf("bad response %q: %v", text, err)
		}
		return resp
	case <-time.After(timeout):
		s.t.Fatal("timed out waiting for a response")
	}
	return response{}
}

func (s *session) call(method string, params any) response {
	s.t.Helper()
	s.nextID++
	s.send(map[string]any{"jsonrpc": "2.0", "id": s.nextID, "method": method, "params": params})
	return s.read(15 * time.Second)
}

func TestHandshakeToolsListAndCall(t *testing.T) {
	fake := fakeapi.New().Seed()
	defer fake.Close()
	bin := buildBinary(t)
	dir := t.TempDir()
	cfgPath := writeConfig(t, dir, fake.URL, "operator")
	s := startSession(t, bin, cfgPath, fake.AuthKey)

	init := s.call("initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "stdio-test", "version": "1"},
	})
	if init.Error != nil {
		t.Fatalf("initialize error: %+v", init.Error)
	}
	var initResult struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools *struct{} `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(init.Result, &initResult); err != nil {
		t.Fatalf("initialize result: %v (%s)", err, init.Result)
	}
	if initResult.ProtocolVersion != "2025-06-18" {
		t.Fatalf("protocol version %q", initResult.ProtocolVersion)
	}
	if initResult.Capabilities.Tools == nil {
		t.Fatal("server did not announce the tools capability")
	}
	if initResult.ServerInfo.Name != "gpt-load-mcp" {
		t.Fatalf("server name %q", initResult.ServerInfo.Name)
	}
	s.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	list := s.call("tools/list", map[string]any{})
	if list.Error != nil {
		t.Fatalf("tools/list error: %+v", list.Error)
	}
	var toolsResult struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(list.Result, &toolsResult); err != nil {
		t.Fatal(err)
	}
	if len(toolsResult.Tools) != len(contracts.Tools()) {
		t.Fatalf("tools/list returned %d tools, registry promises %d", len(toolsResult.Tools), len(contracts.Tools()))
	}
	for _, tool := range toolsResult.Tools {
		if tool.Name == "" || tool.Description == "" || len(tool.InputSchema) == 0 {
			t.Fatalf("tool %q lacks name/description/schema", tool.Name)
		}
	}

	call := s.call("tools/call", map[string]any{
		"name":      "gptload_groups_list",
		"arguments": map[string]any{"page": 1, "page_size": 20},
	})
	if call.Error != nil {
		t.Fatalf("tools/call protocol error: %+v", call.Error)
	}
	var callResult struct {
		IsError           bool            `json:"isError"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		Content           []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(call.Result, &callResult); err != nil {
		t.Fatal(err)
	}
	if callResult.IsError {
		t.Fatalf("tools/call returned an error result: %s", call.Result)
	}
	var envelope struct {
		InstanceID string `json:"instance_id"`
		Operation  string `json:"operation"`
		Effect     string `json:"effect"`
		Data       struct {
			Items []json.RawMessage `json:"items"`
		} `json:"data"`
		Pagination struct {
			Page       int64 `json:"page"`
			TotalItems int64 `json:"total_items"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(callResult.StructuredContent, &envelope); err != nil {
		t.Fatalf("structuredContent: %v (%s)", err, callResult.StructuredContent)
	}
	if envelope.InstanceID != "local" || envelope.Operation != "control.groups.list" || envelope.Effect != "read" {
		t.Fatalf("unexpected envelope %+v", envelope)
	}
	if len(envelope.Data.Items) != 2 || envelope.Pagination.TotalItems != 2 {
		t.Fatalf("unexpected groups payload %+v", envelope.Pagination)
	}
	if len(callResult.Content) == 0 || !strings.Contains(callResult.Content[0].Text, "control.groups.list") {
		t.Fatal("text fallback is missing the operation id")
	}

	// Object-typed free-form documents must be accepted by the generated input
	// schema (json.RawMessage-typed fields would have been inferred as arrays).
	update := s.call("tools/call", map[string]any{
		"name": "gptload_group_settings_update",
		"arguments": map[string]any{
			"group_id": 1,
			"params":   map[string]any{"base_url": "https://upstream.example.test"},
			"priority": 11,
		},
	})
	var updateResult struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
	}
	if err := json.Unmarshal(update.Result, &updateResult); err != nil {
		t.Fatal(err)
	}
	if updateResult.IsError {
		t.Fatalf("object params were rejected by the input schema: %s", update.Result)
	}

	// Big integer cost must survive structuredContent exactly (no float64).
	usage := s.call("tools/call", map[string]any{
		"name":      "gptload_usage_summary",
		"arguments": map[string]any{"from_ms": 1700000000000, "to_ms": 1700003600000},
	})
	var usageResult struct {
		IsError           bool            `json:"isError"`
		StructuredContent json.RawMessage `json:"structuredContent"`
	}
	if err := json.Unmarshal(usage.Result, &usageResult); err != nil {
		t.Fatal(err)
	}
	if usageResult.IsError {
		t.Fatalf("usage summary failed: %s", usage.Result)
	}
	if !strings.Contains(string(usageResult.StructuredContent), `"estimated_cost_nano_usd":"123456789012345678901"`) {
		t.Fatalf("cost was not preserved exactly: %s", usageResult.StructuredContent)
	}

	// A denied write comes back as an MCP tool error with a stable code, not as
	// a protocol error and not as success.
	denied := s.call("tools/call", map[string]any{
		"name":      "gptload_group_delete",
		"arguments": map[string]any{"group_id": 1, "confirm_name": "alpha"},
	})
	if denied.Error != nil {
		t.Fatalf("denial must be a tool error, not a protocol error: %+v", denied.Error)
	}
	var deniedResult struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(denied.Result, &deniedResult); err != nil {
		t.Fatal(err)
	}
	if !deniedResult.IsError {
		t.Fatalf("observer delete must fail: %s", denied.Result)
	}
	if len(deniedResult.Content) == 0 || !strings.Contains(deniedResult.Content[0].Text, "ROLE_DENIED") {
		t.Fatalf("expected ROLE_DENIED, got %s", denied.Result)
	}
}

func TestResourcesAndPromptsOverStdio(t *testing.T) {
	fake := fakeapi.New().Seed()
	defer fake.Close()
	bin := buildBinary(t)
	dir := t.TempDir()
	cfgPath := writeConfig(t, dir, fake.URL, "observer")
	s := startSession(t, bin, cfgPath, fake.AuthKey)

	s.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})
	s.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	res := s.call("resources/list", map[string]any{})
	var resources struct {
		Resources []struct {
			URI  string `json:"uri"`
			Name string `json:"name"`
			MIME string `json:"mimeType"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(res.Result, &resources); err != nil {
		t.Fatal(err)
	}
	if len(resources.Resources) != 3 {
		t.Fatalf("expected capabilities/health/catalog resources, got %d", len(resources.Resources))
	}
	for _, r := range resources.Resources {
		if !strings.HasPrefix(r.URI, "gptload://local/") {
			t.Fatalf("unexpected resource uri %q", r.URI)
		}
	}

	read := s.call("resources/read", map[string]any{"uri": "gptload://local/capabilities"})
	var readResult struct {
		Contents []struct {
			URI  string `json:"uri"`
			Text string `json:"text"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(read.Result, &readResult); err != nil {
		t.Fatal(err)
	}
	if len(readResult.Contents) != 1 || !strings.Contains(readResult.Contents[0].Text, "2.0.0-rc.67") {
		t.Fatalf("capabilities resource is not usable: %s", read.Result)
	}

	prompts := s.call("prompts/list", map[string]any{})
	var promptList struct {
		Prompts []struct {
			Name string `json:"name"`
		} `json:"prompts"`
	}
	if err := json.Unmarshal(prompts.Result, &promptList); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range promptList.Prompts {
		got[p.Name] = true
	}
	for _, want := range []string{"investigate_failure", "cost_review", "route_audit", "safe_change"} {
		if !got[want] {
			t.Fatalf("prompt %s is missing (got %v)", want, got)
		}
	}
	prompt := s.call("prompts/get", map[string]any{
		"name": "route_audit", "arguments": map[string]any{"model": "gpt-x", "protocol": "openai-completions"},
	})
	var promptResult struct {
		Messages []struct {
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(prompt.Result, &promptResult); err != nil {
		t.Fatal(err)
	}
	if len(promptResult.Messages) == 0 || !strings.Contains(promptResult.Messages[0].Content.Text, "gpt-x") {
		t.Fatalf("prompt rendering failed: %s", prompt.Result)
	}
}

func TestUnknownVersionIsReportedOverStdio(t *testing.T) {
	fake := fakeapi.New().Seed()
	fake.Version = "9.9.9"
	defer fake.Close()
	bin := buildBinary(t)
	dir := t.TempDir()
	cfgPath := writeConfig(t, dir, fake.URL, "admin")
	s := startSession(t, bin, cfgPath, fake.AuthKey)

	s.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})
	s.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	call := s.call("tools/call", map[string]any{"name": "gptload_capabilities", "arguments": map[string]any{}})
	var result struct {
		IsError           bool            `json:"isError"`
		StructuredContent json.RawMessage `json:"structuredContent"`
	}
	if err := json.Unmarshal(call.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("capabilities must still answer on an unknown version: %s", call.Result)
	}
	var capabilities struct {
		Instances []struct {
			VersionStatus string `json:"version_status"`
			Capabilities  struct {
				Read  bool `json:"read"`
				Write bool `json:"write"`
			} `json:"capabilities"`
		} `json:"instances"`
	}
	if err := json.Unmarshal(result.StructuredContent, &capabilities); err != nil {
		t.Fatal(err)
	}
	if len(capabilities.Instances) != 1 {
		t.Fatalf("unexpected capabilities %s", result.StructuredContent)
	}
	inst := capabilities.Instances[0]
	if inst.VersionStatus != "unknown" || inst.Capabilities.Write || !inst.Capabilities.Read {
		t.Fatalf("unknown version must allow reads and block writes: %+v", inst)
	}
}

func TestCLIVersionAndCatalog(t *testing.T) {
	bin := buildBinary(t)
	out, err := exec.Command(bin, "version").CombinedOutput()
	if err != nil {
		t.Fatalf("version failed: %v %s", err, out)
	}
	if !strings.Contains(string(out), "2.0.0-rc.67") {
		t.Fatalf("version output %q", out)
	}
	catalog, err := exec.Command(bin, "catalog").CombinedOutput()
	if err != nil {
		t.Fatalf("catalog failed: %v\n%s", err, catalog)
	}
	text := string(catalog)
	if !strings.Contains(text, "control.group-credentials.reset-credit-consume") {
		t.Fatal("catalog is missing routes")
	}
	if !strings.Contains(text, "every registered route is bound") {
		t.Fatalf("catalog did not confirm coverage:\n%s", text)
	}
}

// schemaObject is a JSON Schema node decoded as a plain map, because generated
// schemas use booleans, arrays and objects in places a fixed struct cannot hold.
type schemaObject map[string]any

func (s schemaObject) properties() map[string]schemaObject {
	props, _ := s["properties"].(map[string]any)
	out := map[string]schemaObject{}
	for name, raw := range props {
		if value, ok := raw.(map[string]any); ok {
			out[name] = schemaObject(value)
		}
	}
	return out
}

func (s schemaObject) required() map[string]bool {
	out := map[string]bool{}
	fields, _ := s["required"].([]any)
	for _, field := range fields {
		if name, ok := field.(string); ok {
			out[name] = true
		}
	}
	return out
}

func (s schemaObject) description() string {
	text, _ := s["description"].(string)
	return text
}

// toolCall invokes a tool and reports whether it failed plus the first text
// content block. Schema validation failures surface as JSON-RPC protocol
// errors, so both error shapes count as a failure here.
func (s *session) toolCall(name string, arguments map[string]any) (bool, string) {
	s.t.Helper()
	resp := s.call("tools/call", map[string]any{"name": name, "arguments": arguments})
	if resp.Error != nil {
		return true, resp.Error.Message
	}
	var result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		s.t.Fatalf("%s result: %v", name, err)
	}
	text := ""
	if len(result.Content) > 0 {
		text = result.Content[0].Text
	}
	return result.IsError, text
}

// toolSchemas lists the tools once and returns their decoded input schemas.
func toolSchemas(t *testing.T, s *session) map[string]schemaObject {
	t.Helper()
	list := s.call("tools/list", map[string]any{})
	if list.Error != nil {
		t.Fatalf("tools/list error: %+v", list.Error)
	}
	var toolsResult struct {
		Tools []struct {
			Name        string          `json:"name"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(list.Result, &toolsResult); err != nil {
		t.Fatal(err)
	}
	schemas := map[string]schemaObject{}
	for _, tool := range toolsResult.Tools {
		var schema schemaObject
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("tool %s schema: %v", tool.Name, err)
		}
		schemas[tool.Name] = schema
	}
	return schemas
}

// TestContractSchemasAndLocalRejection covers the rc.67 input-contract repairs:
// the public schemas must require the fields rc.67 requires, and malformed
// arguments must be rejected before any upstream request (D1/D2).
func TestContractSchemasAndLocalRejection(t *testing.T) {
	fake := fakeapi.New().Seed()
	defer fake.Close()
	bin := buildBinary(t)
	dir := t.TempDir()
	s := startSession(t, bin, writeConfig(t, dir, fake.URL, "operator"), fake.AuthKey)

	init := s.call("initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "contract-test", "version": "1"},
	})
	if init.Error != nil {
		t.Fatalf("initialize error: %+v", init.Error)
	}
	s.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	schemas := toolSchemas(t, s)
	create, ok := schemas["gptload_group_create"]
	if !ok {
		t.Fatal("group_create schema missing")
	}
	createProps := create.properties()
	for _, field := range []string{"name", "channel_id", "connection_type", "models"} {
		if !create.required()[field] {
			t.Fatalf("group_create must require %s: %v", field, create["required"])
		}
	}
	models, ok := createProps["models"]
	if !ok {
		t.Fatal("group_create has no models property")
	}
	items, ok := models["items"].(map[string]any)
	if !ok {
		t.Fatalf("group_create models has no item schema: %v", models)
	}
	modelItems := schemaObject(items)
	for _, field := range []string{"id", "alias_enabled"} {
		if !modelItems.required()[field] {
			t.Fatalf("group model entries must require %s: %v", field, modelItems["required"])
		}
	}
	if description := createProps["connection_type"].description(); !strings.Contains(description, "api_key") {
		t.Fatalf("connection_type description must name api_key: %q", description)
	}
	if description := models.description(); !strings.Contains(description, "required") || strings.Contains(description, "when omitted") {
		t.Fatalf("models description must state rc.67 requires it: %q", description)
	}

	inspect, ok := schemas["gptload_route_inspect"]
	if !ok || !inspect.required()["access_key_id"] {
		t.Fatalf("route_inspect must require access_key_id: %v", inspect["required"])
	}
	matrix, ok := schemas["gptload_route_matrix"]
	if !ok || !matrix.required()["access_key_ids"] {
		t.Fatalf("route_matrix must require access_key_ids: %v", matrix["required"])
	}

	// Missing models must be rejected locally.
	if failed, text := s.toolCall("gptload_group_create", map[string]any{
		"name": "contract", "channel_id": "openai", "connection_type": "api_key",
	}); !failed {
		t.Fatalf("group_create without models was accepted: %s", text)
	}
	// alias_enabled is required on every entry.
	if failed, text := s.toolCall("gptload_group_create", map[string]any{
		"name": "contract", "channel_id": "openai", "connection_type": "api_key",
		"models": []map[string]any{{"id": "gpt-x"}},
	}); !failed {
		t.Fatalf("group_create without alias_enabled was accepted: %s", text)
	}
	// alias_enabled=true without alias is a handler-level INVALID_PARAMETER.
	failed, text := s.toolCall("gptload_group_create", map[string]any{
		"name": "contract", "channel_id": "openai", "connection_type": "api_key",
		"models": []map[string]any{{"id": "gpt-x", "alias_enabled": true}},
	})
	if !failed || !strings.Contains(text, "INVALID_PARAMETER") {
		t.Fatalf("alias without alias_enabled must be INVALID_PARAMETER: %s", text)
	}
	if n := fake.RequestCount("POST", "/api/groups"); n != 0 {
		t.Fatalf("malformed group_create reached upstream %d times", n)
	}
	// A valid create still works through the real binary.
	failed, text = s.toolCall("gptload_group_create", map[string]any{
		"name": "contract", "channel_id": "openai", "connection_type": "api_key",
		"models": []map[string]any{{"id": "gpt-x", "alias_enabled": false}},
	})
	if failed {
		t.Fatalf("valid group_create failed: %s", text)
	}
	if n := fake.RequestCount("POST", "/api/groups"); n != 1 {
		t.Fatalf("valid create expected one upstream call, got %d", n)
	}
	// An explicit null priority is normalized to "omitted" by the typed input;
	// rc.67 would reject null, so the field must not be sent at all.
	if failed, text := s.toolCall("gptload_group_create", map[string]any{
		"name": "contract-null", "channel_id": "openai", "connection_type": "api_key",
		"models":   []map[string]any{{"id": "gpt-x", "alias_enabled": false}},
		"priority": nil,
	}); failed {
		t.Fatalf("group_create with a null priority was rejected: %s", text)
	}
	rec, ok := fake.LastRequest("POST", "/api/groups")
	if !ok {
		t.Fatal("no group create request recorded")
	}
	var createWire map[string]any
	if err := json.Unmarshal(rec.Body, &createWire); err != nil {
		t.Fatalf("create body: %v", err)
	}
	if _, present := createWire["priority"]; present {
		t.Fatalf("null priority was forwarded instead of omitted: %s", rec.Body)
	}
	if n := fake.RequestCount("POST", "/api/groups"); n != 2 {
		t.Fatalf("expected two creates after the null-priority call, got %d", n)
	}

	// route_inspect without a key must never reach upstream.
	if failed, text := s.toolCall("gptload_route_inspect", map[string]any{
		"protocol": "openai-completions", "external_model": "gpt-x",
	}); !failed {
		t.Fatalf("route_inspect without access_key_id was accepted: %s", text)
	}
	if n := fake.RequestCount("POST", "/api/route/inspect"); n != 0 {
		t.Fatalf("route_inspect without a key reached upstream %d times", n)
	}
	if failed, text := s.toolCall("gptload_route_inspect", map[string]any{
		"protocol": "openai-completions", "external_model": "gpt-x", "access_key_id": 10,
	}); failed {
		t.Fatalf("valid route_inspect failed: %s", text)
	}
}

var _ = fmt.Sprintf
var _ = sync.Mutex{}
var _ = config.Default

// TestGroupModelsUpdateContract covers PUT /api/groups/:id/models as rc.67
// enforces it (internal/control/group_write.go, group_models.go): models is a
// required array, every entry needs a non-empty id and an explicit
// alias_enabled, unknown entry fields are rejected, alias must be non-empty
// when alias_enabled is true, and the document is normalized before it is sent.
// Malformed documents must be refused locally with zero upstream calls.
func TestGroupModelsUpdateContract(t *testing.T) {
	fake := fakeapi.New().Seed()
	defer fake.Close()
	bin := buildBinary(t)
	s := startSession(t, bin, writeConfig(t, t.TempDir(), fake.URL, "operator"), fake.AuthKey)

	init := s.call("initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "models-update-test", "version": "1"},
	})
	if init.Error != nil {
		t.Fatalf("initialize error: %+v", init.Error)
	}
	s.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	update, ok := toolSchemas(t, s)["gptload_group_models_update"]
	if !ok {
		t.Fatal("gptload_group_models_update schema missing")
	}
	if !update.required()["models"] {
		t.Fatalf("group_models_update must require models: %v", update["required"])
	}
	models := update.properties()["models"]
	items, ok := models["items"].(map[string]any)
	if !ok {
		t.Fatalf("group_models_update models has no item schema: %v", models)
	}
	modelItems := schemaObject(items)
	for _, field := range []string{"id", "alias_enabled"} {
		if !modelItems.required()[field] {
			t.Fatalf("group_models_update entries must require %s: %v", field, modelItems["required"])
		}
	}
	if description := models.description(); !strings.Contains(description, "alias_enabled") {
		t.Fatalf("models description must state the alias_enabled requirement: %q", description)
	}

	malformed := []struct {
		name string
		args map[string]any
	}{
		{"missing models", map[string]any{"group_id": 1}},
		{"null models", map[string]any{"group_id": 1, "models": nil}},
		{"models not an array", map[string]any{"group_id": 1, "models": "gpt-x"}},
		{"entry not an object", map[string]any{"group_id": 1, "models": []any{"gpt-x"}}},
		{"entry without alias_enabled", map[string]any{"group_id": 1, "models": []map[string]any{{"id": "gpt-x"}}}},
		{"entry with unknown field", map[string]any{"group_id": 1, "models": []map[string]any{{"id": "gpt-x", "alias_enabled": false, "alias_enable": true}}}},
		{"entry with empty id", map[string]any{"group_id": 1, "models": []map[string]any{{"id": "  ", "alias_enabled": false}}}},
		{"alias_enabled without alias", map[string]any{"group_id": 1, "models": []map[string]any{{"id": "gpt-x", "alias_enabled": true}}}},
	}
	for _, test := range malformed {
		failed, text := s.toolCall("gptload_group_models_update", test.args)
		if !failed {
			t.Errorf("%s was accepted: %s", test.name, text)
		}
	}
	if n := fake.RequestCount("PUT", "/api/groups/1/models"); n != 0 {
		t.Fatalf("malformed models documents reached upstream %d times", n)
	}

	// A valid document is trimmed and the disabled alias is dropped before it is
	// sent; exact duplicate (client_model,id) pairs are forwarded and collapsed
	// by rc.67 itself, so the readback has two entries.
	failed, text := s.toolCall("gptload_group_models_update", map[string]any{
		"group_id": 1,
		"models": []map[string]any{
			{"id": " gpt-4.1 ", "alias_enabled": true, "alias": " fast "},
			{"id": "gpt-4o", "alias_enabled": false, "alias": "ignored"},
			{"id": "gpt-4.1", "alias_enabled": true, "alias": "fast"},
		},
	})
	if failed {
		t.Fatalf("valid group_models_update failed: %s", text)
	}
	if n := fake.RequestCount("PUT", "/api/groups/1/models"); n != 1 {
		t.Fatalf("valid models update expected one upstream call, got %d", n)
	}
	rec, ok := fake.LastRequest("PUT", "/api/groups/1/models")
	if !ok {
		t.Fatal("no models update request recorded")
	}
	var sent struct {
		Models []map[string]any `json:"models"`
	}
	if err := json.Unmarshal(rec.Body, &sent); err != nil {
		t.Fatalf("models update body: %v", err)
	}
	sentJSON, err := json.Marshal(sent.Models)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON := `[{"alias":"fast","alias_enabled":true,"id":"gpt-4.1"},{"alias_enabled":false,"id":"gpt-4o"},{"alias":"fast","alias_enabled":true,"id":"gpt-4.1"}]`
	if string(sentJSON) != wantJSON {
		t.Fatalf("forwarded models = %s, want %s", sentJSON, wantJSON)
	}
	// The readback is the rc.67 response shape with alias_enabled derived.
	for _, want := range []string{`"total":2`, `"client_model":"fast"`, `"alias_enabled":false`} {
		if !strings.Contains(text, want) {
			t.Fatalf("readback is missing %s: %s", want, text)
		}
	}
}

// TestGroupModelsUpdateErrorEnvelope pins the observed MCP error surfaces for
// PUT /api/groups/:id/models. The go-sdk answers an input-schema violation
// with a normal tools/call result (isError=true, no JSON-RPC error object or
// code); a null models value passes the emitted ["null","array"] schema and is
// refused by the handler with INVALID_PARAMETER. Neither form reaches upstream.
func TestGroupModelsUpdateErrorEnvelope(t *testing.T) {
	fake := fakeapi.New().Seed()
	defer fake.Close()
	bin := buildBinary(t)
	s := startSession(t, bin, writeConfig(t, t.TempDir(), fake.URL, "operator"), fake.AuthKey)

	init := s.call("initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "models-error-test", "version": "1"},
	})
	if init.Error != nil {
		t.Fatalf("initialize error: %+v", init.Error)
	}
	s.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	var result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	text := func(resp response) string {
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			t.Fatalf("tools/call result: %v", err)
		}
		if len(result.Content) == 0 {
			t.Fatalf("tools/call result has no content: %s", resp.Result)
		}
		return result.Content[0].Text
	}

	// A schema violation is an isError result, not a JSON-RPC error object.
	resp := s.call("tools/call", map[string]any{
		"name":      "gptload_group_models_update",
		"arguments": map[string]any{"group_id": 1},
	})
	if resp.Error != nil {
		t.Fatalf("input-schema violation must not be a JSON-RPC error: %+v", resp.Error)
	}
	msg := text(resp)
	if !result.IsError {
		t.Fatalf("input-schema violation must set isError=true: %s", resp.Result)
	}
	if !strings.Contains(msg, "validating") || !strings.Contains(msg, "models") {
		t.Fatalf("input-schema violation must name the SDK validation failure: %s", msg)
	}
	if strings.Contains(msg, "INVALID_PARAMETER") {
		t.Fatalf("input-schema violation must not carry a handler code: %s", msg)
	}

	// null passes the emitted ["null","array"] schema and is refused by the handler.
	resp = s.call("tools/call", map[string]any{
		"name":      "gptload_group_models_update",
		"arguments": map[string]any{"group_id": 1, "models": nil},
	})
	if resp.Error != nil {
		t.Fatalf("null models must pass schema validation: %+v", resp.Error)
	}
	msg = text(resp)
	if !result.IsError {
		t.Fatalf("null models must set isError=true: %s", resp.Result)
	}
	if !strings.Contains(msg, "INVALID_PARAMETER") || !strings.Contains(msg, "models is required by rc.67") {
		t.Fatalf("null models must be refused by the handler: %s", msg)
	}

	if n := fake.RequestCount("PUT", "/api/groups/1/models"); n != 0 {
		t.Fatalf("refused models documents reached upstream %d times", n)
	}
}

// TestProtocolVersionNegotiation pins the MCP protocol versions this server
// negotiates: the go-sdk echoes any supported legacy value and falls back to
// 2025-11-25 for an unknown or newer request instead of failing the handshake.
func TestProtocolVersionNegotiation(t *testing.T) {
	bin := buildBinary(t)
	cases := []struct {
		request  string
		expected string
	}{
		{"2024-11-05", "2024-11-05"},
		{"2025-03-26", "2025-03-26"},
		{"2025-06-18", "2025-06-18"},
		{"2025-11-25", "2025-11-25"},
		{"2099-01-01", "2025-11-25"},
		{"not-a-version", "2025-11-25"},
	}
	for _, test := range cases {
		t.Run(test.request, func(t *testing.T) {
			fake := fakeapi.New().Seed()
			defer fake.Close()
			s := startSession(t, bin, writeConfig(t, t.TempDir(), fake.URL, "operator"), fake.AuthKey)
			init := s.call("initialize", map[string]any{
				"protocolVersion": test.request,
				"capabilities":    map[string]any{},
				"clientInfo":      map[string]any{"name": "protocol-test", "version": "1"},
			})
			if init.Error != nil {
				t.Fatalf("initialize(%s) error: %+v", test.request, init.Error)
			}
			var result struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			if err := json.Unmarshal(init.Result, &result); err != nil {
				t.Fatal(err)
			}
			if result.ProtocolVersion != test.expected {
				t.Fatalf("initialize(%s) negotiated %q, want %q", test.request, result.ProtocolVersion, test.expected)
			}
		})
	}
}

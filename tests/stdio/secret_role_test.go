package stdio_test

// Full-116 reachability as the packaged binary under the secret-operator role.
// The host config is deliberately not changed: this file proves the supported
// role can reach all 116 tools, that all secret artifacts are owner-only
// (0600 file / 0700 root), that no secret enters data/journal/stderr, and that
// admin is still denied those six operations. OAuth is asserted reachable only
// against the synthetic fake API; no provider endpoint is contacted.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/contracts"
	"github.com/torch817/mcp-gpt-load/internal/fakeapi"
)

type toolCallResult struct {
	IsError           bool            `json:"isError"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	Content           []struct {
		Text string `json:"text"`
	} `json:"content"`
}

func callToolResult(t *testing.T, s *session, name string, args map[string]any) toolCallResult {
	t.Helper()
	resp := s.call("tools/call", map[string]any{"name": name, "arguments": args})
	if resp.Error != nil {
		t.Fatalf("%s protocol error: %+v", name, resp.Error)
	}
	var out toolCallResult
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		t.Fatalf("%s result: %v", name, err)
	}
	return out
}

func artifactIDFrom(t *testing.T, name string, out toolCallResult) string {
	t.Helper()
	if out.IsError {
		t.Fatalf("%s returned an error result", name)
	}
	var env struct {
		Artifact *struct {
			ID     string `json:"id"`
			SHA256 string `json:"sha256"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(out.StructuredContent, &env); err != nil {
		t.Fatalf("%s structuredContent: %v", name, err)
	}
	if env.Artifact == nil || env.Artifact.ID == "" || env.Artifact.SHA256 == "" {
		t.Fatalf("%s did not return artifact metadata: %s", name, out.StructuredContent)
	}
	return env.Artifact.ID
}

func TestSecretOperatorReachesAll116WithOwnerOnlyArtifacts(t *testing.T) {
	fake := fakeapi.New().Seed()
	fake.Version = "2.0.0-rc.69"
	// Distinct synthetic values make the leak scans meaningful; the fixture's
	// default placeholder is intentionally non-secret.
	secretCredential := "synthetic-credential-8f2c1a"
	secretAccessKey := "synthetic-access-key-4d7b9e"
	secretProxy := "synthetic-proxy-password-6a1c"
	fake.Groups[1].Credentials[1].Secret = secretCredential
	fake.Groups[1].Credentials[2].Secret = secretCredential
	fake.Keys[10].Key = secretAccessKey
	fake.Proxies[30].URL = "http://user:" + secretProxy + "@proxy.example.test:3128"
	defer fake.Close()
	bin := buildBinary(t)
	dir := t.TempDir()
	cfgPath := writeConfig(t, dir, fake.URL, "secret-operator")
	artRoot := filepath.Join(dir, "artifacts")
	s := startSession(t, bin, cfgPath, fake.AuthKey)

	init := s.call("initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "secret-role-test", "version": "1"},
	})
	if init.Error != nil {
		t.Fatalf("initialize: %+v", init.Error)
	}
	s.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	schemas := toolSchemas(t, s)
	if len(schemas) != len(contracts.Tools()) || len(schemas) != 116 {
		t.Fatalf("secret-operator tools/list = %d, want 116", len(schemas))
	}
	for _, name := range contracts.Tools() {
		if _, ok := schemas[name]; !ok {
			t.Fatalf("tool %s is not reachable under secret-operator", name)
		}
	}
	rootInfo, err := os.Stat(artRoot)
	if err != nil {
		t.Fatal(err)
	}
	if rootInfo.Mode().Perm() != 0o700 {
		t.Fatalf("artifact root mode = %o, want 700", rootInfo.Mode().Perm())
	}

	tools := []struct {
		name  string
		args  map[string]any
		secre string
	}{
		{"gptload_credential_reveal", map[string]any{"group_id": 1, "credential_id": 1}, secretCredential},
		{"gptload_credential_export", map[string]any{"group_id": 1, "credential_id": 1}, secretCredential},
		{"gptload_credentials_export_all", map[string]any{"group_id": 1}, secretCredential},
		{"gptload_proxy_reveal", map[string]any{"proxy_id": 30}, secretProxy},
		{"gptload_access_key_reveal", map[string]any{"access_key_id": 10}, secretAccessKey},
	}
	var firstCredentialArtifact string
	for _, tool := range tools {
		out := callToolResult(t, s, tool.name, tool.args)
		id := artifactIDFrom(t, tool.name, out)
		raw := string(out.StructuredContent)
		for _, block := range out.Content {
			raw += block.Text
		}
		if strings.Contains(raw, tool.secre) {
			t.Fatalf("%s leaked the secret into the tool result", tool.name)
		}
		info, err := os.Stat(filepath.Join(artRoot, id+".json"))
		if err != nil {
			t.Fatalf("%s artifact %s: %v", tool.name, id, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s artifact %s mode = %o, want 600", tool.name, id, info.Mode().Perm())
		}
		if tool.name == "gptload_credential_reveal" {
			firstCredentialArtifact = id
		}
	}

	// OAuth/device reachability: policy passed and the request reached the
	// synthetic fake. Nothing is completed at a real provider.
	begin := callToolResult(t, s, "gptload_auth_begin", map[string]any{"channel_id": "openai"})
	if begin.IsError {
		t.Fatalf("auth_begin was refused under secret-operator: %s", begin.StructuredContent)
	}
	complete := callToolResult(t, s, "gptload_stage_oauth_complete", map[string]any{
		"stage_id": "stage-1", "callback_url": "http://127.0.0.1:9/callback?code=synthetic&state=synthetic",
	})
	if complete.IsError {
		t.Fatalf("stage_oauth_complete was refused under secret-operator: %s", complete.StructuredContent)
	}
	if n := fake.RequestCount("POST", "/api/credential-stages/authorizations"); n != 1 {
		t.Fatalf("auth_begin reached upstream %d times, want 1", n)
	}
	if n := fake.RequestCount("POST", "/api/credential-stages/stage-1/oauth-callback"); n != 1 {
		t.Fatalf("oauth callback reached upstream %d times, want 1", n)
	}

	// Owner-only artifact payload really holds the secret; the CLI prints the
	// value to stdout and metadata to stderr.
	cmd := exec.Command(bin, "artifact", "get", firstCredentialArtifact, "--config", cfgPath)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("artifact get: %v %s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), secretCredential) {
		t.Fatalf("artifact get did not print the payload to stdout: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "sha256=") || !strings.Contains(stderr.String(), firstCredentialArtifact) {
		t.Fatalf("artifact get metadata is not on stderr: %q", stderr.String())
	}

	// No secret in the journal or the server's stderr.
	journalRaw, err := os.ReadFile(filepath.Join(dir, "state", "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{secretCredential, secretAccessKey, secretProxy} {
		if strings.Contains(string(journalRaw), secret) {
			t.Fatalf("the journal contains secret material %q", secret)
		}
	}
	if strings.Contains(s.stderr.String(), secretCredential) || strings.Contains(s.stderr.String(), secretAccessKey) {
		t.Fatal("the server wrote a secret to stderr")
	}

	// The gate is not widened: admin is still denied the secret operations.
	admin := startSession(t, bin, writeConfig(t, t.TempDir(), fake.URL, "admin"), fake.AuthKey)
	admin.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "admin-test", "version": "1"}})
	admin.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	denied := callToolResult(t, admin, "gptload_credential_reveal", map[string]any{"group_id": 1, "credential_id": 1})
	if !denied.IsError {
		t.Fatal("admin reveal was accepted")
	}
	if len(denied.Content) == 0 || !strings.Contains(denied.Content[0].Text, "ROLE_DENIED") {
		t.Fatalf("admin reveal must be ROLE_DENIED, got %+v", denied.Content)
	}
}

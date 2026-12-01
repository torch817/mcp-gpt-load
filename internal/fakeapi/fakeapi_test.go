package fakeapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// postJSON issues an authenticated, idempotent control-plane POST and returns
// the HTTP status and decoded envelope.
func postJSON(t *testing.T, s *Server, path string, body any, idem string) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, s.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.AuthKey)
	req.Header.Set("Content-Type", "application/json")
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(payload, &envelope); err != nil {
		t.Fatalf("response is not an envelope: %s", payload)
	}
	return resp.StatusCode, envelope
}

func groupCreateBody(models any) map[string]any {
	body := map[string]any{"name": "fixture", "channel_id": "openai", "connection_type": "api_key"}
	if models != nil {
		body["models"] = models
	}
	return body
}

// TestGroupCreateEnforcesRc67RequiredFields verifies that the fixture does not
// silently accept documents rc.67 rejects (D1).
func TestGroupCreateEnforcesRc67RequiredFields(t *testing.T) {
	cases := []struct {
		name string
		body map[string]any
	}{
		{"models absent", groupCreateBody(nil)},
		{"models null", func() map[string]any {
			b := groupCreateBody(nil)
			b["models"] = nil
			return b
		}()},
		{"alias_enabled absent", groupCreateBody([]any{map[string]any{"id": "gpt-x"}})},
		{"alias_enabled null", groupCreateBody([]any{map[string]any{"id": "gpt-x", "alias_enabled": nil}})},
		{"empty id", groupCreateBody([]any{map[string]any{"id": "", "alias_enabled": false}})},
		{"alias without alias", groupCreateBody([]any{map[string]any{"id": "gpt-x", "alias_enabled": true}})},
		{"unknown model field", groupCreateBody([]any{map[string]any{"id": "gpt-x", "alias_enabled": false, "weight": 1}})},
		{"legacy connection type", map[string]any{
			"name": "fixture", "channel_id": "openai", "connection_type": "api",
			"models": []any{map[string]any{"id": "gpt-x", "alias_enabled": false}},
		}},
		{"subscription channel mismatch", map[string]any{
			"name": "fixture", "channel_id": "codex", "connection_type": "api_key",
			"models": []any{map[string]any{"id": "gpt-x", "alias_enabled": false}},
		}},
		{"priority null", func() map[string]any {
			b := groupCreateBody([]any{map[string]any{"id": "gpt-x", "alias_enabled": false}})
			b["priority"] = nil
			return b
		}()},
		{"priority float", func() map[string]any {
			b := groupCreateBody([]any{map[string]any{"id": "gpt-x", "alias_enabled": false}})
			b["priority"] = 1.5
			return b
		}()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := New()
			defer s.Close()
			status, envelope := postJSON(t, s, "/api/groups", tc.body, "48f0f18a-3e0a-4e0e-9a1f-2b0a0d6c8d61")
			if status != 422 || envelope["code"] != "VALIDATION_FAILED" {
				t.Fatalf("expected 422 VALIDATION_FAILED, got %d %v", status, envelope)
			}
			if len(s.Groups) != 0 {
				t.Fatalf("rejected create mutated state: %+v", s.Groups)
			}
		})
	}
}

func TestGroupCreateAcceptsRc67DocumentAndUsesCodeZero(t *testing.T) {
	s := New()
	defer s.Close()
	// priority is optional in rc.67 and defaults to 0; models must still be present.
	status, envelope := postJSON(t, s, "/api/groups", groupCreateBody([]any{
		map[string]any{"id": "gpt-x", "alias_enabled": false},
	}), "217ad3d5-2b48-4c1c-9d16-6a3f6d1b2c77")
	if status != http.StatusOK {
		t.Fatalf("valid create failed: %d %v", status, envelope)
	}
	if code, ok := envelope["code"].(float64); !ok || code != 0 {
		t.Fatalf("success envelope must carry integer code 0, got %v", envelope["code"])
	}
	if len(s.Groups) != 1 {
		t.Fatalf("group was not stored: %+v", s.Groups)
	}
	for _, group := range s.Groups {
		if group.Priority != 0 {
			t.Fatalf("rc.67 defaults an omitted priority to 0, got %d", group.Priority)
		}
		if len(group.Models) != 1 {
			t.Fatalf("models were not stored: %+v", group.Models)
		}
	}
}

// TestRouteInspectRequiresAccessKey covers D2 in the fixture.
func TestRouteInspectRequiresAccessKey(t *testing.T) {
	s := New().Seed()
	defer s.Close()

	status, envelope := postJSON(t, s, "/api/route/inspect", map[string]any{
		"protocol": "openai-completions", "external_model": "gpt-x",
	}, "")
	if status != 422 || envelope["code"] != "VALIDATION_FAILED" {
		t.Fatalf("missing access_key_id must be VALIDATION_FAILED, got %d %v", status, envelope)
	}

	status, envelope = postJSON(t, s, "/api/route/inspect", map[string]any{
		"protocol": "openai-completions", "external_model": "gpt-x", "access_key_id": 9999,
	}, "")
	if status != http.StatusNotFound || envelope["code"] != "NOT_FOUND" {
		t.Fatalf("unknown access_key_id must be NOT_FOUND, got %d %v", status, envelope)
	}

	status, envelope = postJSON(t, s, "/api/route/inspect", map[string]any{
		"protocol": "openai-completions", "external_model": "gpt-x", "access_key_id": 10,
	}, "")
	if status != http.StatusOK {
		t.Fatalf("valid inspect failed: %d %v", status, envelope)
	}
	if code, ok := envelope["code"].(float64); !ok || code != 0 {
		t.Fatalf("success envelope must carry integer code 0, got %v", envelope["code"])
	}
	data, _ := envelope["data"].(map[string]any)
	key, _ := data["access_key"].(map[string]any)
	if key["id"] != float64(10) {
		t.Fatalf("access key was not resolved: %v", data["access_key"])
	}
}

func TestGroupOptionsReportsRc67ConnectionTypes(t *testing.T) {
	s := New()
	defer s.Close()
	req, _ := http.NewRequest(http.MethodGet, s.URL+"/api/groups/options", nil)
	req.Header.Set("Authorization", "Bearer "+s.AuthKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(raw), `"connection_types":["api_key","subscription"]`) {
		t.Fatalf("options must advertise api_key|subscription: %s", raw)
	}
}

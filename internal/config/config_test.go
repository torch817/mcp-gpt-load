package config

import (
	"os"
	"path/filepath"
	"testing"
)

func valid() Config {
	c := Default()
	c.Instances = []InstanceConfig{{ID: "a", BaseURL: "https://gpt.example.test", AuthKeyEnv: "KEY"}}
	return c
}

func TestDefaults(t *testing.T) {
	c := valid()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Policy.Role != RoleObserver {
		t.Fatalf("default role must be observer, got %s", c.Policy.Role)
	}
	if c.Limits.MaxPageSize != 100 || c.Limits.MaxBatch == 0 {
		t.Fatalf("limits not defaulted: %+v", c.Limits)
	}
	if c.Journal.MaxPlans <= 0 || c.Journal.MaxPlanBytes <= 0 ||
		c.Journal.MaxJournalBytes <= 0 || c.Journal.EvidenceRetentionHours <= 0 {
		t.Fatalf("journal bounds not defaulted: %+v", c.Journal)
	}
	// A config file that omits the journal section must keep the defaults.
	partial := Config{}
	if err := partial.Validate(); err != nil {
		t.Fatal(err)
	}
	if partial.Journal.MaxPlans != c.Journal.MaxPlans {
		t.Fatalf("omitted journal section changed the default: %+v", partial.Journal)
	}
}

func TestRejectsPlainHTTPWithoutOptIn(t *testing.T) {
	c := valid()
	c.Instances[0].BaseURL = "http://127.0.0.1:8080"
	if err := c.Validate(); err == nil {
		t.Fatal("plain http must require allow_insecure_http")
	}
	c.Instances[0].AllowInsecureHTTP = true
	if err := c.Validate(); err != nil {
		t.Fatalf("explicit opt-in must be accepted: %v", err)
	}
}

func TestRequiresExactlyOneSecretSource(t *testing.T) {
	c := valid()
	c.Instances[0].AuthKeyEnv = ""
	if err := c.Validate(); err == nil {
		t.Fatal("no secret source must be rejected")
	}
	c.Instances[0].AuthKeyFile = "/tmp/key"
	c.Instances[0].AuthKeyEnv = "KEY"
	if err := c.Validate(); err == nil {
		t.Fatal("two secret sources must be rejected")
	}
}

func TestRejectsDuplicateIDsAndMultipleDefaults(t *testing.T) {
	c := valid()
	c.Instances = append(c.Instances, c.Instances[0])
	c.Instances[1].Default = true
	c.Instances[0].Default = true
	if err := c.Validate(); err == nil {
		t.Fatal("duplicate ids / multiple defaults must be rejected")
	}
}

func TestLoadDisallowsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := `{"instances":[],"policy":{"role":"observer","typo_field":true}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("unknown config keys must be rejected")
	}
}

func TestLoadEnvOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := `{"instances":[{"id":"a","base_url":"https://gpt.example.test","auth_key_env":"KEY"}],"policy":{"role":"observer"}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GPTLOAD_MCP_ROLE", "admin")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Policy.Role != RoleAdmin {
		t.Fatalf("env role override ignored: %s", cfg.Policy.Role)
	}
	if cfg.StateDir == "" {
		t.Fatal("state dir should default next to the config")
	}
}

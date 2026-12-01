// Package config loads the operator-side configuration of the MCP server.
//
// Secrets are never part of the config file: an instance names the environment
// variable (auth_key_env) or a file (auth_key_file) that holds the GPT Load
// AUTH_KEY. The loaded value lives only in memory and is never logged.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Role is the MCP-side role. It is not a GPT Load RBAC role: GPT Load sees a
// single AUTH_KEY. The roles below are enforced by this server only.
type Role string

const (
	RoleObserver       Role = "observer"
	RoleOperator       Role = "operator"
	RoleAdmin          Role = "admin"
	RoleSecretOperator Role = "secret-operator"
)

func (r Role) Valid() bool {
	switch r {
	case RoleObserver, RoleOperator, RoleAdmin, RoleSecretOperator:
		return true
	}
	return false
}

type InstanceConfig struct {
	ID          string `json:"id"`
	BaseURL     string `json:"base_url"`
	AuthKeyEnv  string `json:"auth_key_env,omitempty"`
	AuthKeyFile string `json:"auth_key_file,omitempty"`
	TimeoutMS   int    `json:"timeout_ms,omitempty"`
	Default     bool   `json:"default,omitempty"`
	// AllowInsecureHTTP permits a plain http:// base URL. It is required for
	// localhost development targets and refused otherwise.
	AllowInsecureHTTP bool `json:"allow_insecure_http,omitempty"`
}

type PolicyConfig struct {
	Role Role `json:"role"`
	// AllowUnapprovedApply switches change-set apply from "requires an operator
	// approval recorded on this host" to "delegated authorization": the config
	// itself is the consent. It is documented as delegation, not human approval.
	AllowUnapprovedApply bool `json:"allow_unapproved_apply,omitempty"`
	// AllowedProbeTargets lists CIDR/IP/host patterns permitted for upstream
	// network destinations (proxy URLs, test URLs, group base URLs).
	// Loopback/private targets must be listed explicitly; metadata and
	// link-local addresses are always denied.
	AllowedProbeTargets []string `json:"allowed_probe_targets,omitempty"`
	// DenyProbeTargets overrides AllowedProbeTargets.
	DenyProbeTargets []string `json:"deny_probe_targets,omitempty"`
}

type LimitsConfig struct {
	MaxPageSize      int `json:"max_page_size,omitempty"`
	MaxBatch         int `json:"max_batch,omitempty"`
	MaxRows          int `json:"max_rows,omitempty"`
	MaxResponseBytes int `json:"max_response_bytes,omitempty"`
	RequestTimeoutMS int `json:"request_timeout_ms,omitempty"`
	MaxProbePerCall  int `json:"max_probe_per_call,omitempty"`
	MaxDurationMS    int `json:"max_duration_ms,omitempty"`
}

type ArtifactConfig struct {
	Root     string `json:"root,omitempty"`
	TTLHours int    `json:"ttl_hours,omitempty"`
	MaxBytes int64  `json:"max_bytes,omitempty"`
}

// JournalConfig bounds the server's own state: plan files and the append-only
// journal. Admission fails closed when the bounds are reached; nothing is
// evicted while a plan is still in flight or unresolved.
type JournalConfig struct {
	MaxPlans               int   `json:"max_plans,omitempty"`
	MaxPlanBytes           int64 `json:"max_plan_bytes,omitempty"`
	MaxJournalBytes        int64 `json:"max_journal_bytes,omitempty"`
	EvidenceRetentionHours int   `json:"evidence_retention_hours,omitempty"`
}

type Config struct {
	Instances []InstanceConfig `json:"instances"`
	Policy    PolicyConfig     `json:"policy"`
	Limits    LimitsConfig     `json:"limits"`
	Artifacts ArtifactConfig   `json:"artifacts"`
	Journal   JournalConfig    `json:"journal,omitempty"`
	StateDir  string           `json:"state_dir,omitempty"`
	// ServerName is used in the MCP implementation info.
	ServerName string `json:"server_name,omitempty"`
}

// Default returns the safe first-run configuration: no instance, read-only
// observer role, conservative limits. It still exposes the full tool catalog;
// write/probe/secret tools answer with a policy error until enabled.
func Default() Config {
	return Config{
		Policy: PolicyConfig{Role: RoleObserver},
		Limits: LimitsConfig{
			MaxPageSize:      100,
			MaxBatch:         50,
			MaxRows:          1000,
			MaxResponseBytes: 8 << 20,
			RequestTimeoutMS: 30000,
			MaxProbePerCall:  10,
			MaxDurationMS:    120000,
		},
		Artifacts: ArtifactConfig{TTLHours: 24, MaxBytes: 16 << 20},
		Journal: JournalConfig{
			MaxPlans:               128,
			MaxPlanBytes:           256 << 10,
			MaxJournalBytes:        8 << 20,
			EvidenceRetentionHours: 7 * 24,
		},
		ServerName: "gpt-load-mcp",
	}
}

// Load reads a JSON config file and applies environment overrides.
//
// Environment:
//
//	GPTLOAD_MCP_CONFIG      path to the JSON config (same as --config)
//	GPTLOAD_MCP_ROLE        overrides policy.role
//	GPTLOAD_MCP_STATE_DIR   overrides state_dir
//	GPTLOAD_MCP_ARTIFACT_ROOT overrides artifacts.root
func Load(path string) (Config, error) {
	cfg := Default()
	if path == "" {
		path = os.Getenv("GPTLOAD_MCP_CONFIG")
	}
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("read config %s: %w", path, err)
		}
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			return Config{}, fmt.Errorf("parse config %s: %w", path, err)
		}
		if cfg.StateDir == "" {
			cfg.StateDir = filepath.Join(filepath.Dir(path), "state")
		}
		if cfg.Artifacts.Root == "" {
			cfg.Artifacts.Root = filepath.Join(cfg.StateDir, "artifacts")
		}
	}
	if v := os.Getenv("GPTLOAD_MCP_ROLE"); v != "" {
		cfg.Policy.Role = Role(v)
	}
	if v := os.Getenv("GPTLOAD_MCP_STATE_DIR"); v != "" {
		cfg.StateDir = v
	}
	if v := os.Getenv("GPTLOAD_MCP_ARTIFACT_ROOT"); v != "" {
		cfg.Artifacts.Root = v
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c *Config) Validate() error {
	if c.Policy.Role == "" {
		c.Policy.Role = RoleObserver
	}
	if !c.Policy.Role.Valid() {
		return fmt.Errorf("policy.role %q is not one of observer|operator|admin|secret-operator", c.Policy.Role)
	}
	ids := map[string]bool{}
	defaults := 0
	for i := range c.Instances {
		inst := &c.Instances[i]
		if strings.TrimSpace(inst.ID) == "" {
			return errors.New("instances[i].id must not be empty")
		}
		if ids[inst.ID] {
			return fmt.Errorf("duplicate instance id %q", inst.ID)
		}
		ids[inst.ID] = true
		base := strings.TrimRight(strings.TrimSpace(inst.BaseURL), "/")
		if base == "" {
			return fmt.Errorf("instance %q: base_url is required", inst.ID)
		}
		inst.BaseURL = base
		if err := checkBaseURL(inst); err != nil {
			return fmt.Errorf("instance %q: %w", inst.ID, err)
		}
		if (inst.AuthKeyEnv == "") == (inst.AuthKeyFile == "") {
			return fmt.Errorf("instance %q: exactly one of auth_key_env or auth_key_file is required", inst.ID)
		}
		if inst.TimeoutMS <= 0 {
			inst.TimeoutMS = c.Limits.RequestTimeoutMS
		}
		if inst.TimeoutMS <= 0 {
			inst.TimeoutMS = 30000
		}
		if inst.Default {
			defaults++
		}
	}
	if defaults > 1 {
		return errors.New("more than one instance is marked default")
	}
	if c.Limits.MaxPageSize <= 0 {
		c.Limits.MaxPageSize = 100
	}
	if c.Limits.MaxBatch <= 0 {
		c.Limits.MaxBatch = 50
	}
	if c.Limits.MaxRows <= 0 {
		c.Limits.MaxRows = 1000
	}
	if c.Limits.MaxProbePerCall <= 0 {
		c.Limits.MaxProbePerCall = 10
	}
	if c.Limits.MaxDurationMS <= 0 {
		c.Limits.MaxDurationMS = 120000
	}
	if c.Limits.RequestTimeoutMS <= 0 {
		c.Limits.RequestTimeoutMS = 30000
	}
	if c.Limits.MaxResponseBytes <= 0 {
		c.Limits.MaxResponseBytes = 8 << 20
	}
	if c.Artifacts.TTLHours <= 0 {
		c.Artifacts.TTLHours = 24
	}
	if c.Artifacts.MaxBytes <= 0 {
		c.Artifacts.MaxBytes = 16 << 20
	}
	if c.Artifacts.Root == "" && c.StateDir != "" {
		c.Artifacts.Root = filepath.Join(c.StateDir, "artifacts")
	}
	if c.Journal.MaxPlans <= 0 {
		c.Journal.MaxPlans = 128
	}
	if c.Journal.MaxPlanBytes <= 0 {
		c.Journal.MaxPlanBytes = 256 << 10
	}
	if c.Journal.MaxJournalBytes <= 0 {
		c.Journal.MaxJournalBytes = 8 << 20
	}
	if c.Journal.EvidenceRetentionHours <= 0 {
		c.Journal.EvidenceRetentionHours = 7 * 24
	}
	if c.ServerName == "" {
		c.ServerName = "gpt-load-mcp"
	}
	return nil
}

func checkBaseURL(inst *InstanceConfig) error {
	switch {
	case strings.HasPrefix(inst.BaseURL, "https://"):
		return nil
	case strings.HasPrefix(inst.BaseURL, "http://"):
		if !inst.AllowInsecureHTTP {
			return errors.New("plain http base_url requires allow_insecure_http=true")
		}
		return nil
	default:
		return errors.New("base_url must be an absolute http(s) URL")
	}
}

// Timeout returns the instance timeout as a duration.
func (i InstanceConfig) Timeout() time.Duration {
	if i.TimeoutMS <= 0 {
		return 30 * time.Second
	}
	return time.Duration(i.TimeoutMS) * time.Millisecond
}

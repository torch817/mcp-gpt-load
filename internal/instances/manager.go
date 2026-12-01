// Package instances owns the configured GPT Load targets.
//
// Instance ids and credentials come from operator configuration only: no tool
// accepts a base URL or token from the model.
package instances

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/torch817/mcp-gpt-load/internal/client"
	"github.com/torch817/mcp-gpt-load/internal/compat"
	"github.com/torch817/mcp-gpt-load/internal/config"
)

type Instance struct {
	ID         string
	BaseURL    string
	Default    bool
	Client     *client.Client
	AuthSource string
	Timeout    time.Duration
	// LoadErr explains why the instance is not usable (missing secret, bad
	// permissions). Local commands (artifact, plans) still work without it.
	LoadErr string
}

// Ready reports whether the instance has a usable client.
func (i *Instance) Ready() bool { return i != nil && i.Client != nil }

type versionState struct {
	version  string
	status   compat.VersionStatus
	fetched  time.Time
	lastErr  string
	instance string
}

type Manager struct {
	byID      map[string]*Instance
	order     []*Instance
	defaultID string
	mu        sync.Mutex
	versions  map[string]versionState
	ttl       time.Duration
}

func New(cfg config.Config) (*Manager, error) {
	m := &Manager{byID: map[string]*Instance{}, versions: map[string]versionState{}, ttl: 60 * time.Second}
	for _, ic := range cfg.Instances {
		inst := &Instance{ID: ic.ID, BaseURL: ic.BaseURL, Default: ic.Default, Timeout: ic.Timeout()}
		key, source, err := loadSecret(ic)
		if err != nil {
			// Keep the instance visible so local commands and doctor can explain
			// the problem instead of failing to start at all.
			inst.LoadErr = err.Error()
			inst.AuthSource = "unconfigured"
			m.byID[ic.ID] = inst
			m.order = append(m.order, inst)
			if ic.Default {
				m.defaultID = ic.ID
			}
			continue
		}
		c, err := client.New(client.Options{
			BaseURL:          ic.BaseURL,
			AuthKey:          key,
			Timeout:          ic.Timeout(),
			MaxResponseBytes: int64(cfg.Limits.MaxResponseBytes),
		})
		if err != nil {
			inst.LoadErr = err.Error()
			inst.AuthSource = source
			m.byID[ic.ID] = inst
			m.order = append(m.order, inst)
			if ic.Default {
				m.defaultID = ic.ID
			}
			continue
		}
		inst.Client = c
		inst.AuthSource = source
		m.byID[ic.ID] = inst
		m.order = append(m.order, inst)
		if ic.Default {
			m.defaultID = ic.ID
		}
	}
	if m.defaultID == "" && len(m.order) == 1 {
		m.defaultID = m.order[0].ID
	}
	return m, nil
}

func loadSecret(ic config.InstanceConfig) (string, string, error) {
	if ic.AuthKeyEnv != "" {
		v := strings.TrimSpace(os.Getenv(ic.AuthKeyEnv))
		if v == "" {
			return "", "", fmt.Errorf("environment variable %s is empty", ic.AuthKeyEnv)
		}
		return v, "env:" + ic.AuthKeyEnv, nil
	}
	info, err := os.Stat(ic.AuthKeyFile)
	if err != nil {
		return "", "", fmt.Errorf("auth key file: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", "", fmt.Errorf("auth key file %s must not be readable by group/other (mode %o)", ic.AuthKeyFile, info.Mode().Perm())
	}
	raw, err := os.ReadFile(ic.AuthKeyFile)
	if err != nil {
		return "", "", fmt.Errorf("auth key file: %w", err)
	}
	v := strings.TrimSpace(string(raw))
	if v == "" {
		return "", "", fmt.Errorf("auth key file %s is empty", ic.AuthKeyFile)
	}
	return v, "file:" + ic.AuthKeyFile, nil
}

// All returns configured instances in config order.
func (m *Manager) All() []*Instance {
	out := make([]*Instance, len(m.order))
	copy(out, m.order)
	return out
}

// DefaultID returns the declared default instance (may be empty when the
// operator must choose explicitly).
func (m *Manager) DefaultID() string { return m.defaultID }

// Resolve maps an optional instance_id to a configured instance.
func (m *Manager) Resolve(id string) (*Instance, error) {
	if id != "" {
		inst, ok := m.byID[id]
		if !ok {
			return nil, fmt.Errorf("unknown instance_id %q (configured: %s)", id, strings.Join(m.IDs(), ", "))
		}
		return inst, nil
	}
	if m.defaultID != "" {
		return m.byID[m.defaultID], nil
	}
	if len(m.order) == 1 {
		return m.order[0], nil
	}
	return nil, fmt.Errorf("instance_id is required: %d instances are configured and none is default", len(m.order))
}

func (m *Manager) IDs() []string {
	out := make([]string, 0, len(m.order))
	for _, i := range m.order {
		out = append(out, i.ID)
	}
	return out
}

// Version returns the upstream version reported by /api/system/info and its
// compatibility status. Failures are cached briefly too, so a down instance is
// not hammered.
func (m *Manager) Version(ctx context.Context, inst *Instance) (string, compat.VersionStatus, string) {
	if !inst.Ready() {
		return "", compat.VersionMissing, "instance is not usable: " + inst.LoadErr
	}
	m.mu.Lock()
	if st, ok := m.versions[inst.ID]; ok && time.Since(st.fetched) < m.ttl {
		m.mu.Unlock()
		return st.version, st.status, st.lastErr
	}
	m.mu.Unlock()

	version, errText := m.fetchVersion(ctx, inst)
	st := versionState{version: version, status: compat.ClassifyVersion(version), fetched: time.Now(), lastErr: errText, instance: inst.ID}
	m.mu.Lock()
	m.versions[inst.ID] = st
	m.mu.Unlock()
	return st.version, st.status, st.lastErr
}

func (m *Manager) fetchVersion(ctx context.Context, inst *Instance) (string, string) {
	op := compat.MustLookup("control.system.info")
	resp, err := inst.Client.Do(ctx, client.Call{Op: op, NoRetry: true})
	if err != nil {
		return "", err.Error()
	}
	var info struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(resp.Data, &info); err != nil {
		return "", "system/info response has no parsable version"
	}
	return info.Version, ""
}

// InvalidateVersion drops the cached version, e.g. after a failed write.
func (m *Manager) InvalidateVersion(id string) {
	m.mu.Lock()
	delete(m.versions, id)
	m.mu.Unlock()
}

// Session describes the upstream principal for one instance.
type Session struct {
	Authenticated bool   `json:"authenticated"`
	PrincipalType string `json:"principal_type"`
	RecordBody    *struct {
		RetentionDays int `json:"retention_days"`
	} `json:"request_body_recording,omitempty"`
}

func (m *Manager) Session(ctx context.Context, inst *Instance) (Session, error) {
	if !inst.Ready() {
		return Session{}, fmt.Errorf("instance is not usable: %s", inst.LoadErr)
	}
	op := compat.MustLookup("control.auth.session")
	resp, err := inst.Client.Do(ctx, client.Call{Op: op, NoRetry: true})
	if err != nil {
		return Session{}, err
	}
	var s Session
	if err := json.Unmarshal(resp.Data, &s); err != nil {
		return Session{}, fmt.Errorf("auth/session response is not the documented shape")
	}
	return s, nil
}

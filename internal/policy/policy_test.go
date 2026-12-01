package policy

import (
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/compat"
	"github.com/torch817/mcp-gpt-load/internal/config"
)

func mustPolicy(t *testing.T, cfg config.PolicyConfig) *Policy {
	t.Helper()
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRoleMatrix(t *testing.T) {
	p := mustPolicy(t, config.PolicyConfig{Role: config.RoleObserver})
	read := compat.MustLookup("control.groups.list")
	write := compat.MustLookup("control.groups.settings.update")
	destructive := compat.MustLookup("control.groups.delete")
	secret := compat.MustLookup("control.group-credentials.reveal")

	if err := p.Authorize(read, compat.VersionSupported); err != nil {
		t.Fatalf("observer must read: %v", err)
	}
	if err := p.Authorize(write, compat.VersionSupported); err == nil {
		t.Fatal("observer must not write")
	}
	if err := p.Authorize(destructive, compat.VersionSupported); err == nil {
		t.Fatal("observer must not delete")
	}
	if err := p.Authorize(secret, compat.VersionSupported); err == nil {
		t.Fatal("observer must not reveal secrets")
	}

	op := mustPolicy(t, config.PolicyConfig{Role: config.RoleOperator})
	if err := op.Authorize(write, compat.VersionSupported); err != nil {
		t.Fatalf("operator must write non-destructive settings: %v", err)
	}
	if err := op.Authorize(destructive, compat.VersionSupported); err == nil {
		t.Fatal("operator must not delete groups")
	}
	if err := op.Authorize(secret, compat.VersionSupported); err == nil {
		t.Fatal("operator must not reveal secrets")
	}
	if err := op.Authorize(compat.MustLookup("control.proxies.test"), compat.VersionSupported); err != nil {
		t.Fatalf("operator may run probes: %v", err)
	}

	admin := mustPolicy(t, config.PolicyConfig{Role: config.RoleAdmin})
	if err := admin.Authorize(destructive, compat.VersionSupported); err != nil {
		t.Fatalf("admin must delete: %v", err)
	}
	if err := admin.Authorize(secret, compat.VersionSupported); err == nil {
		t.Fatal("admin must not reveal secrets without the secret role")
	}

	secretPolicy := mustPolicy(t, config.PolicyConfig{Role: config.RoleSecretOperator})
	if err := secretPolicy.Authorize(secret, compat.VersionSupported); err != nil {
		t.Fatalf("secret-operator must reveal: %v", err)
	}
}

func TestUnknownVersionBlocksWritesNotReads(t *testing.T) {
	p := mustPolicy(t, config.PolicyConfig{Role: config.RoleSecretOperator})
	if err := p.Authorize(compat.MustLookup("control.groups.list"), compat.VersionUnknown); err != nil {
		t.Fatalf("reads must stay available on an unknown version: %v", err)
	}
	for _, id := range []string{"control.groups.settings.update", "control.group-credentials.reveal", "control.proxies.test", "control.settings.update"} {
		err := p.Authorize(compat.MustLookup(id), compat.VersionUnknown)
		if err == nil {
			t.Fatalf("%s must be blocked on an unknown version", id)
		}
		if d, ok := err.(*Denial); !ok || d.Code != "UPSTREAM_VERSION_UNVERIFIED" {
			t.Fatalf("unexpected error for %s: %v", id, err)
		}
	}
}

func TestRetiredRouteIsRefused(t *testing.T) {
	p := mustPolicy(t, config.PolicyConfig{Role: config.RoleAdmin})
	err := p.Authorize(compat.MustLookup("control.groups.retired-update"), compat.VersionSupported)
	if err == nil {
		t.Fatal("retired route must be refused")
	}
}

func TestCapabilities(t *testing.T) {
	obs := mustPolicy(t, config.PolicyConfig{Role: config.RoleObserver}).Capabilities(compat.VersionSupported)
	if !obs.Read || obs.Write || obs.Secrets {
		t.Fatalf("unexpected observer capabilities %+v", obs)
	}
	unknown := mustPolicy(t, config.PolicyConfig{Role: config.RoleSecretOperator}).Capabilities(compat.VersionUnknown)
	if !unknown.Read || unknown.Write || unknown.Secrets || unknown.Probe {
		t.Fatalf("unknown version must disable writes/probes/secrets: %+v", unknown)
	}
}

func TestTargetPolicy(t *testing.T) {
	p := mustPolicy(t, config.PolicyConfig{
		Role:                config.RoleOperator,
		AllowedProbeTargets: []string{"127.0.0.1", "10.1.2.0/24", ".internal.test"},
	})
	cases := []struct {
		url  string
		ok   bool
		code string
	}{
		{"https://api.example.com/v1", true, ""},
		{"http://127.0.0.1:8080", true, ""},
		{"http://10.1.2.5:3128", true, ""},
		{"http://10.9.9.9:3128", false, "TARGET_PRIVATE"},
		{"http://169.254.169.254/latest/meta-data", false, "TARGET_METADATA"},
		{"http://metadata.google.internal/", false, "TARGET_METADATA"},
		{"http://169.254.1.1/", false, "TARGET_LINKLOCAL"},
		{"ftp://example.com", false, "TARGET_SCHEME"},
		{"not-a-url", false, "TARGET_INVALID"},
		{"http://proxy.internal.test:3128", true, ""},
	}
	for _, tc := range cases {
		err := p.CheckTarget(tc.url)
		if tc.ok && err != nil {
			t.Errorf("CheckTarget(%q) = %v, want allowed", tc.url, err)
		}
		if !tc.ok {
			d, okAll := err.(*Denial)
			if !okAll || d.Code != tc.code {
				t.Errorf("CheckTarget(%q) = %v, want %s", tc.url, err, tc.code)
			}
		}
	}
}

func TestDeniedTargetWins(t *testing.T) {
	p := mustPolicy(t, config.PolicyConfig{
		Role:                config.RoleOperator,
		AllowedProbeTargets: []string{"10.0.0.0/8"},
		DenyProbeTargets:    []string{"10.5.0.0/16"},
	})
	if err := p.CheckTarget("http://10.5.1.1:8080"); err == nil {
		t.Fatal("deny list must override the allow list")
	}
	if err := p.CheckTarget("http://10.6.1.1:8080"); err != nil {
		t.Fatalf("allowed range must pass: %v", err)
	}
}

package compat

import (
	"strings"
	"testing"
	"time"
)

func TestTableShape(t *testing.T) {
	all := All()
	if len(all) != 93 {
		t.Fatalf("expected 93 control route entries (94 including process /health), got %d", len(all))
	}
	seen := map[string]bool{}
	for _, op := range all {
		if seen[op.ID] {
			t.Errorf("duplicate operation id %s", op.ID)
		}
		seen[op.ID] = true
		if op.Method == "" || op.Path == "" {
			t.Errorf("%s has empty method/path", op.ID)
		}
		if op.Effect == "" || op.Scope == "" || op.Risk == "" {
			t.Errorf("%s is missing effect/scope/risk", op.ID)
		}
		if op.Effect == EffectRead && op.IdemKey {
			t.Errorf("%s is a read but requires an idempotency key", op.ID)
		}
	}
	if !seen["control.groups.retired-update"] {
		t.Error("retired PUT /groups/:id must stay in the table for drift audit")
	}
}

func TestIdempotentRoutesAreExactlyTheDocumentedSeven(t *testing.T) {
	var idem []string
	for _, op := range All() {
		if op.IdemKey {
			idem = append(idem, op.ID)
		}
	}
	if len(idem) != 7 {
		t.Fatalf("expected exactly 7 idempotency-key routes, got %d: %v", len(idem), idem)
	}
}

func TestAmbiguousWriteClassification(t *testing.T) {
	cases := map[string]bool{
		"control.groups.create":                      true,  // mutation + Idempotency-Key
		"control.groups.settings.update":             true,  // mutation, no key
		"control.groups.delete":                      true,  // destructive
		"control.access-keys.create":                 true,  // secret export that persists
		"control.access-keys.rotate":                 true,  // secret export that persists
		"control.proxies.reveal":                     false, // secret export, read-only
		"control.group-credentials.download":         false, // secret export, read-only
		"control.group-credentials.download-all":     false,
		"control.groups.list":                        false, // read
		"control.proxies.test":                       false, // external probe, no config write
		"control.settings.request-redaction.preview": false,
	}
	for id, want := range cases {
		if got := MustLookup(id).AmbiguousWrite(); got != want {
			t.Errorf("%s.AmbiguousWrite() = %v, want %v", id, got, want)
		}
	}
}

func TestClassifyVersion(t *testing.T) {
	cases := map[string]VersionStatus{
		"":                  VersionMissing,
		"2.0.0-rc.67":       VersionSupported,
		"v2.0.0-rc.67":      VersionSupported,
		"2.0.0-rc.67+dev":   VersionSupported,
		"2.0.0-rc.68":       VersionSupported,
		"v2.0.0-rc.68":      VersionSupported,
		"2.0.0-rc.68+dirty": VersionSupported,
		"2.0.0-rc.69":       VersionSupported,
		"v2.0.0-rc.69":      VersionSupported,
		"2.0.0-rc.69+audit": VersionSupported,
		"2.0.0-rc.68-extra": VersionUnknown,
		"1.9.0":             VersionUnknown,
		"2.0.0":             VersionUnknown,
	}
	for version, want := range cases {
		if got := ClassifyVersion(version); got != want {
			t.Errorf("ClassifyVersion(%q) = %s, want %s", version, got, want)
		}
	}
}

// TestSupportedReleasesCarryAuditMetadata pins that accepting an upstream
// release is an audit entry, not a range: every accepted release is listed
// with its commit, audit date and the evidence that decided the audit. rc.69
// is the newest entry; a later release still has no entry and stays blocked.
func TestSupportedReleasesCarryAuditMetadata(t *testing.T) {
	byVersion := map[string]ReleaseAudit{}
	for _, r := range SupportedReleases {
		byVersion[r.Version] = r
		if strings.ContainsAny(r.Version, "*<>=~^") {
			t.Fatalf("audit entry %q looks like a range or wildcard; acceptance is exact-match only", r.Version)
		}
		if len(r.Commit) != 40 {
			t.Fatalf("%s commit %q is not a full 40-character SHA", r.Version, r.Commit)
		}
		if _, err := time.Parse("2006-01-02", r.AuditedAt); err != nil {
			t.Fatalf("%s audit date %q is not a date: %v", r.Version, r.AuditedAt, err)
		}
		if !strings.Contains(r.Evidence, "http_routes.go") {
			t.Fatalf("%s evidence must name the inspected route file: %q", r.Version, r.Evidence)
		}
	}
	rc67, ok := byVersion["2.0.0-rc.67"]
	if !ok {
		t.Fatal("rc.67 audit entry is missing")
	}
	if rc67.Commit != "92571e687fd7ce31f5f3a7cdb667c26181bc2499" {
		t.Fatalf("rc.67 metadata incomplete: %+v", rc67)
	}
	rc68, ok := byVersion["2.0.0-rc.68"]
	if !ok {
		t.Fatal("rc.68 audit entry is missing")
	}
	if rc68.Commit != "eed3d7cb2d7f7f07c7b5592ebcec69f679853076" {
		t.Fatalf("rc.68 metadata incomplete: %+v", rc68)
	}
	if !strings.Contains(rc68.Evidence, "header_rules.default") {
		t.Fatalf("rc.68 evidence must name the additive surface: %q", rc68.Evidence)
	}
	rc69, ok := byVersion["2.0.0-rc.69"]
	if !ok {
		t.Fatal("rc.69 audit entry is missing")
	}
	if rc69.Commit != "55b7f69ba1c5ebda235cb80186dd881c78aa110f" || rc69.AuditedAt == "" {
		t.Fatalf("rc.69 metadata incomplete: %+v", rc69)
	}
	for _, want := range []string{"d9e69058cc969574279a9159ac186c7679629fcc4e49aab5fd711a042e8d3426", "0 non-test control files", "https"} {
		if !strings.Contains(rc69.Evidence, want) {
			t.Fatalf("rc.69 evidence must state %q: %q", want, rc69.Evidence)
		}
	}
	if len(SupportedReleases) != 3 {
		t.Fatalf("expected exactly three audited releases, got %d: %v", len(SupportedReleases), SupportedVersions)
	}
	if Release != "2.0.0-rc.67" {
		t.Fatalf("Release must stay the transcribed table release, got %s", Release)
	}
	if Count() != 93 {
		t.Fatalf("route table must stay 93 entries, got %d", Count())
	}
}

// TestFutureReleaseStaysBlocked is the fail-closed half of the gate: a version
// after the newest audit entry, a near miss on that entry, and a range or
// wildcard string are all unknown, so writes/probes/secrets stay refused.
func TestFutureReleaseStaysBlocked(t *testing.T) {
	for _, v := range []string{
		"2.0.0-rc.70", "v2.0.0-rc.70", "2.0.0-rc.69.1", "2.0.0-rc.69x",
		"2.0.0-rc.7", "2.0.0-rc.690", "2.0.0-rc.69+", "2.0.0-rc.70+dirty",
		"2.0.0-rc.*", ">=2.0.0-rc.69", "^2.0.0", "latest", "*",
	} {
		if got := ClassifyVersion(v); got != VersionUnknown {
			t.Errorf("ClassifyVersion(%q) = %s, want unknown", v, got)
		}
	}
	if ClassifyVersion("") != VersionMissing {
		t.Error("an empty version must stay missing, not supported")
	}
}

func TestResolvePath(t *testing.T) {
	op := MustLookup("control.group-credentials.detail")
	path, err := op.Resolve(map[string]string{"group_id": "3", "credential_id": "9"})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/groups/3/credentials/9" {
		t.Fatalf("unexpected path %q", path)
	}
	if _, err := op.Resolve(map[string]string{"group_id": "3"}); err == nil {
		t.Fatal("expected an unresolved-parameter error")
	}
}

func TestParseUintParam(t *testing.T) {
	if _, err := ParseUintParam("id", "0"); err == nil {
		t.Fatal("zero must be rejected")
	}
	if _, err := ParseUintParam("id", "01"); err == nil {
		t.Fatal("leading zero must be rejected")
	}
	if v, err := ParseUintParam("id", "42"); err != nil || v != 42 {
		t.Fatalf("unexpected %v %v", v, err)
	}
}

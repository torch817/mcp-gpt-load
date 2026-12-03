package tools

// Regression tests for the enumerated read-carrier coverage gap. Each test
// states the truth invariant and fails on the pre-repair tree. All upstream
// documents are synthetic rc.67/68-shaped fixtures; nothing here contacts a
// live instance or changes upstream state.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/fakeapi"
)

// A withheld request body must be labelled: an absent body in the tool result
// does not prove the upstream log has none.
func TestCoverageRepairLogGetMarksWithheldBody(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	env, err := h.api.logGet(h.ctx(), LogGetIn{RequestID: "req-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, leaked := asMap(t, env.Data)["request_body"]; leaked {
		t.Fatal("request_body leaked without include_request_body")
	}
	quality := joined(env.Completeness.DataQuality)
	if !strings.Contains(quality, "withheld") || !strings.Contains(quality, "does not prove") {
		t.Fatalf("withheld body is not distinguished from an absent body: %q", quality)
	}
}

// usage collection health is the carrier whose whole purpose is telemetry loss.
// An omitted member must not be rendered as null without a signal.
func TestCoverageRepairCollectionHealthMarksMissingMember(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /usage"] = rawEnvelope(t, map[string]any{
		"granularity": "hour", "bucket_width_ms": 3600000, "observed_at_ms": 1,
		"summary": map[string]any{"request_count": 1},
	})
	env, err := h.api.collectionHealth(h.ctx(), CollectionHealthIn{FromMS: 1000, ToMS: 2000})
	if err != nil {
		t.Fatal(err)
	}
	doc := asMap(t, env.Data)
	if doc["usage_collection_health_missing"] != true {
		t.Fatalf("an omitted usage collection_health member is not marked: %v", doc)
	}
	quality := joined(env.Completeness.DataQuality)
	if !strings.Contains(quality, "collection_health") || !strings.Contains(quality, "undercount") {
		t.Fatalf("missing telemetry member does not explain undercount risk: %q", quality)
	}
}

// A half-supplied window was previously accepted and silently ignored.
func TestCoverageRepairCollectionHealthHalfWindowIsNotSilent(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	env, err := h.api.collectionHealth(h.ctx(), CollectionHealthIn{FromMS: 1000})
	if err != nil {
		t.Fatal(err)
	}
	doc := asMap(t, env.Data)
	if doc["window_applied"] != false {
		t.Fatalf("a from_ms-only window is not reported as unapplied: %v", doc)
	}
	if !strings.Contains(joined(env.Completeness.DataQuality), "together") {
		t.Fatalf("half window is silently ignored: %q", env.Completeness.DataQuality)
	}
	if got := h.fake.RequestCount("GET", "/api/usage"); got != 0 {
		t.Fatalf("a half window caused %d usage reads, want 0", got)
	}
}

// A bounded section of a configuration snapshot must say it was bounded or
// unreadable; a short counts map must not read as an empty section.
func TestCoverageRepairConfigExportReportsSectionTruncation(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	items := make([]any, 0, 150)
	for i := 0; i < 150; i++ {
		items = append(items, map[string]any{"id": 1000 + i, "model_id": fmt.Sprintf("m-%d", i)})
	}
	h.fake.RawOnce["GET /model-prices"] = rawEnvelope(t, map[string]any{
		"items": items, "total": len(items), "page": 1, "page_size": 100,
	})
	out, err := h.api.configExport(h.ctx(), ConfigExportIn{})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Truncated {
		t.Fatal("a section stopped before completeness was proven, but the snapshot says truncated=false")
	}
	doc := asMap(t, out)
	if !strings.Contains(joined(doc["section_truncated"]), "model_prices") {
		t.Fatalf("bounded section is not named: %v", doc["section_truncated"])
	}
	if !strings.Contains(joined(out.Warnings), "model_prices") {
		t.Fatalf("bounded section is not warned about: %v", out.Warnings)
	}
	if out.Artifact == nil {
		t.Fatal("the snapshot artifact was not written")
	}
	diff, err := h.api.configDiff(h.ctx(), SnapshotQueryIn{ArtifactID: out.Artifact.ID, InstanceID: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, section := range diff.Diff {
		if section.Section == "model_prices" {
			if !strings.Contains(section.Note, "not proven absent") {
				t.Fatalf("a diff over a truncated section does not carry the caveat: %+v", section)
			}
			return
		}
	}
	t.Fatal("the diff has no model_prices section")
}

// A failed section read was swallowed entirely; its absence in the snapshot is
// not proof that the section is empty.
func TestCoverageRepairConfigExportReportsSectionReadFailure(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.FailOnce["GET /settings"] = 403
	out, err := h.api.configExport(h.ctx(), ConfigExportIn{})
	if err != nil {
		t.Fatal(err)
	}
	doc := asMap(t, out)
	errors, _ := doc["section_errors"].(map[string]any)
	if errors["settings"] == nil || errors["settings"] == "" {
		t.Fatalf("a failed settings read is not recorded: %v", doc["section_errors"])
	}
	if !strings.Contains(joined(out.Warnings), "settings") {
		t.Fatalf("a failed settings read is not warned about: %v", out.Warnings)
	}
}

// Per-group detail reads are bounded too; a failed read must be named.
func TestCoverageRepairConfigExportReportsGroupDetailFailure(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.FailOnce["GET /groups/1/settings"] = 403
	out, err := h.api.configExport(h.ctx(), ConfigExportIn{IncludeGroupDetails: true})
	if err != nil {
		t.Fatal(err)
	}
	doc := asMap(t, out)
	errors, _ := doc["section_errors"].(map[string]any)
	if errors["group:1/settings"] == nil || errors["group:1/settings"] == "" {
		t.Fatalf("a failed group settings read is not recorded: %v", doc["section_errors"])
	}
}

// The target inventory is read with the same 100-group cap; dropped warnings
// made a truncated target look complete when checking for name collisions.
func TestCoverageRepairMigrationReportsTargetTruncation(t *testing.T) {
	h := newHarness(t, config.RoleObserver, true)
	second := h.withSecondInstance(t)
	for id := uint64(200); id < 320; id++ {
		second.Groups[id] = &fakeapi.Group{ID: id, Name: fmt.Sprintf("target-%d", id),
			ChannelID: "openai", ConnectionType: "api_key", PriceMultiplier: "1.0", Enabled: true,
			Params: []byte(`{}`), Credentials: map[uint64]*fakeapi.Credential{}}
	}
	out, err := h.api.migrationPreview(h.ctx(), MigrationPreviewIn{SourceInstanceID: "test", TargetInstanceID: "mirror"})
	if err != nil {
		t.Fatal(err)
	}
	warns := joined(out.Warnings)
	if !strings.Contains(warns, "target") || !strings.Contains(warns, "truncat") {
		t.Fatalf("a truncated target inventory is not reported: %v", out.Warnings)
	}
}

// An unknown upstream version is not evidence of compatibility.
func TestCoverageRepairMigrationUnknownVersionIsNotCompatible(t *testing.T) {
	h := newHarness(t, config.RoleObserver, true)
	second := h.withSecondInstance(t)
	h.fake.Version = "2.0.0-rc.99"
	second.Version = "2.0.0-rc.99"
	out, err := h.api.migrationPreview(h.ctx(), MigrationPreviewIn{SourceInstanceID: "test", TargetInstanceID: "mirror"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Compatible {
		t.Fatal("two unverified versions are reported as compatible")
	}
	warns := joined(out.Warnings)
	if !strings.Contains(warns, "unknown") && !strings.Contains(warns, "not established") {
		t.Fatalf("unknown version compatibility is not explained: %v", out.Warnings)
	}
}

// The tool promises explicit skips. An unreadable models document must skip
// that group with a reason instead of aborting or inventing an empty model set.
func TestCoverageRepairMigrationSkipsUnreadableModels(t *testing.T) {
	h := newHarness(t, config.RoleObserver, true)
	h.withSecondInstance(t)
	h.fake.Groups[1].Name = "source-alpha"
	h.fake.Groups[2].Name = "source-beta"
	h.fake.FailOnce["GET /groups/1/models"] = 403
	out, err := h.api.migrationPreview(h.ctx(), MigrationPreviewIn{SourceInstanceID: "test", TargetInstanceID: "mirror"})
	if err != nil {
		t.Fatalf("one unreadable models document aborted the whole preview: %v", err)
	}
	var found bool
	for _, item := range out.Items {
		if item.SourceGroupID == 1 {
			found = true
			if item.Action != "skip" || !strings.Contains(item.Reason, "models") {
				t.Fatalf("unreadable models is not an explicit skip: %+v", item)
			}
		}
	}
	if !found {
		t.Fatalf("source group 1 is missing from the preview: %+v", out.Items)
	}
}

// A missing models member in a clone preview is an upstream shape problem, not
// a user input problem; it must not be reported as an empty model list.
func TestCoverageRepairGroupClonePreviewRejectsMissingModelsMember(t *testing.T) {
	h := newHarness(t, config.RoleObserver, true)
	h.fake.RawOnce["GET /groups/1/models"] = rawEnvelope(t, map[string]any{"total": 0, "pending": []any{}})
	_, err := h.api.groupClonePreview(h.ctx(), ClonePreviewIn{GroupID: 1, NewName: "alpha-clone"})
	if err == nil {
		t.Fatal("a models document without an items member produced a plan")
	}
	mustCode(t, err, "RESPONSE_SHAPE")
}

// group_models_update was reconciled by reading group settings, which cannot
// observe the models document at all.
func TestCoverageRepairReconcileModelsUpdateReadsModels(t *testing.T) {
	h := newHarness(t, config.RoleOperator, true)
	plan, err := h.api.changePreview(h.ctx(), ChangePreviewIn{
		Summary: "models", Steps: []ChangeStep{{Op: "group_models_update", GroupID: 1,
			Models: []GroupModelIn{{ID: "gpt-x", AliasEnabled: ptr(false)}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.api.changeApply(h.ctx(), ChangeApplyIn{PlanID: plan.PlanID}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	h.fake.FailOnce["GET /groups/1/models"] = 403
	out, err := h.api.operationReconcile(h.ctx(), ReconcileIn{PlanID: plan.PlanID})
	if err != nil {
		t.Fatal(err)
	}
	if out.Steps[0].Verdict == "verified" {
		t.Fatalf("a models update was verified from a settings read (observed=%q)", out.Steps[0].Observed)
	}
	if !strings.Contains(out.Steps[0].Observed, "models") {
		t.Fatalf("the readback does not name the models document: %+v", out.Steps[0])
	}
}

// An absent request_log member is not zero dropped writes.
func TestCoverageRepairDoctorDoesNotClearAbsentTelemetryCounters(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /health"] = rawEnvelope(t, map[string]any{
		"observed_at_ms": 1, "version": fakeapi.Version, "snapshot_revision": 7,
		"counts": map[string]any{}, "groups": []any{},
	})
	out, err := h.api.doctor(h.ctx(), InstanceIn{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range out.Checks {
		if strings.HasSuffix(c.Name, "telemetry") {
			if c.Status == "ok" {
				t.Fatalf("absent request_log counters were reported as ok: %+v", c)
			}
			if !strings.Contains(c.Detail, "unknown") && !strings.Contains(c.Detail, "not reported") {
				t.Fatalf("absent counters are not explained: %+v", c)
			}
			return
		}
	}
	t.Fatal("doctor did not report a telemetry check")
}

// A control-health document without request_log counters cannot support "ok".
func TestCoverageRepairConnectionCheckDoesNotClearAbsentTelemetryCounters(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /health"] = rawEnvelope(t, map[string]any{
		"observed_at_ms": 1, "version": fakeapi.Version, "snapshot_revision": 7,
		"counts": map[string]any{}, "groups": []any{},
	})
	out, err := h.api.connectionCheck(h.ctx(), InstanceIn{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Instances) != 1 {
		t.Fatalf("instances: %+v", out.Instances)
	}
	if out.Instances[0].ControlHealth == "ok" {
		t.Fatalf("absent request_log counters were reported as ok: %+v", out.Instances[0])
	}
}

// usage_report's requested-interval/omitted-echo behaviour had no regression
// test even though usage_summary did.
func TestCoverageRepairUsageReportRecordsRequestedInterval(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	h.fake.RawOnce["GET /usage"] = rawEnvelope(t, map[string]any{
		"granularity": "hour", "bucket_width_ms": 3600000, "observed_at_ms": 1,
		"summary": map[string]any{"request_count": 5, "estimated_cost_nano_usd": "10"},
		"series":  []any{}, "distributions": map[string]any{"model": map[string]any{}},
		"collection_health": map[string]any{},
	})
	persist := false
	out, err := h.api.usageReport(h.ctx(), UsageReportIn{
		FromMS: 1_700_000_000_000, ToMS: 1_700_003_600_000, Format: "markdown", Persist: &persist,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Report == nil || out.Report.RequestedInterval == nil {
		t.Fatalf("requested interval is not structured: %+v", out.Report)
	}
	if out.Report.RequestedInterval.FromMS != 1_700_000_000_000 || out.Report.RequestedInterval.ToMS != 1_700_003_600_000 {
		t.Fatalf("requested interval is wrong: %+v", out.Report.RequestedInterval)
	}
	if !strings.Contains(joined(out.Report.Warnings), "omitted from_ms/to_ms") {
		t.Fatalf("omitted upstream echo is not a structured warning: %v", out.Report.Warnings)
	}
	if !strings.Contains(out.ReportText, "requested") || !strings.Contains(out.ReportText, "2023-11-14") {
		t.Fatalf("rendered report omits the requested window:\n%s", out.ReportText)
	}
}

// A price record's cost columns are decimal USD per token; the raw upstream
// field names do not state the unit.
func TestCoverageRepairModelPriceGetStatesCostUnits(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	env, err := h.api.modelPriceGet(h.ctx(), PriceIDIn{PriceID: 20})
	if err != nil {
		t.Fatal(err)
	}
	if env.Completeness == nil {
		t.Fatal("model price detail carries no unit statement")
	}
	quality := joined(env.Completeness.DataQuality)
	if !strings.Contains(quality, "USD") || !strings.Contains(quality, "per token") {
		t.Fatalf("price cost units are not stated: %q", quality)
	}
}

// The impact response has no per-id status; an unknown id looks like a proxy
// with no references.
func TestCoverageRepairProxyImpactLabelsUnknownIDs(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	env, err := h.api.proxyImpact(h.ctx(), ProxyImpactIn{IDs: []uint64{999}})
	if err != nil {
		t.Fatal(err)
	}
	warns := joined(env.Warnings)
	if !strings.Contains(warns, "per-id") || !strings.Contains(warns, "does not exist") {
		t.Fatalf("unknown-id semantics are not stated: %v", env.Warnings)
	}
}

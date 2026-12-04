package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/artifacts"
	"github.com/torch817/mcp-gpt-load/internal/compat"
	"github.com/torch817/mcp-gpt-load/internal/journal"
)

// ConfigSnapshot is a point-in-time, redacted configuration view. It is a best
// effort read: runtime counters, history and secrets are not included, and a
// concurrent change during collection is not detected.
type ConfigSnapshot struct {
	Instance      string                     `json:"instance_id"`
	Version       string                     `json:"upstream_version,omitempty"`
	CollectedAt   time.Time                  `json:"collected_at"`
	Groups        []json.RawMessage          `json:"groups"`
	GroupSettings map[string]json.RawMessage `json:"group_settings,omitempty"`
	GroupModels   map[string]json.RawMessage `json:"group_models,omitempty"`
	Models        json.RawMessage            `json:"project_models,omitempty"`
	ClientCatalog json.RawMessage            `json:"client_catalog,omitempty"`
	Prices        json.RawMessage            `json:"model_prices,omitempty"`
	Proxies       json.RawMessage            `json:"proxies,omitempty"`
	AccessKeys    json.RawMessage            `json:"access_keys,omitempty"`
	Settings      json.RawMessage            `json:"settings,omitempty"`
	Truncated     bool                       `json:"truncated"`
	// SectionErrors names a bounded section whose read failed; its absence
	// from this snapshot is not evidence that it was empty upstream.
	SectionErrors map[string]string `json:"section_errors,omitempty"`
	// SectionTruncated names a section whose page cap or non-paginated shape
	// stopped collection before completeness was proven.
	SectionTruncated []string `json:"section_truncated,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
}

type ConfigExportIn struct {
	InstanceID          string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	IncludeGroupDetails bool   `json:"include_group_details,omitempty" jsonschema:"also read per-group settings and models (bounded)"`
	MaxGroups           int    `json:"max_groups,omitempty" jsonschema:"cap on groups collected, default min(limits.max_rows,100)"`
}

type ConfigExportOut struct {
	InstanceID string          `json:"instance_id"`
	Artifact   *artifacts.Meta `json:"artifact,omitempty"`
	Counts     map[string]int  `json:"counts"`
	Truncated  bool            `json:"truncated"`
	// SectionErrors and SectionTruncated explain a missing or short section;
	// a count that is absent from Counts is not a proven zero.
	SectionErrors    map[string]string `json:"section_errors,omitempty"`
	SectionTruncated []string          `json:"section_truncated,omitempty"`
	Warnings         []string          `json:"warnings,omitempty"`
}

func (a *API) collectGroups(ctx context.Context, instanceID string, max int) ([]json.RawMessage, bool, []string, error) {
	var items []json.RawMessage
	var warnings []string
	truncated := false
	ctx, cancel := a.durationContext(ctx)
	defer cancel()
	pageSize := 100
	if a.Config.Limits.MaxPageSize < pageSize {
		pageSize = a.Config.Limits.MaxPageSize
	}
	for page := 1; ; page++ {
		q := toValues(map[string]string{"page": itoa(page), "page_size": itoa(pageSize)})
		env, err := a.read(ctx, instanceID, "control.groups.list", nil, q)
		if err != nil {
			return nil, false, warnings, err
		}
		var coll struct {
			Items      []json.RawMessage `json:"items"`
			Pagination Pagination        `json:"pagination"`
		}
		if err := json.Unmarshal(env.RawData(), &coll); err != nil {
			return nil, false, warnings, toolErr("RESPONSE_SHAPE", "groups collection is not the documented shape")
		}
		items = append(items, coll.Items...)
		if len(items) >= max {
			items = items[:max]
			truncated = coll.Pagination.TotalItems > int64(max)
			if truncated {
				warnings = append(warnings, fmt.Sprintf("group collection truncated at %d of %d", max, coll.Pagination.TotalItems))
			}
			break
		}
		if coll.Pagination.TotalPages > 0 && int64(page) >= coll.Pagination.TotalPages {
			break
		}
		if len(coll.Items) == 0 {
			break
		}
		if page > 50 {
			truncated = true
			warnings = append(warnings, "stopped after 50 pages")
			break
		}
	}
	return items, truncated, warnings, nil
}

// collectList reads up to maxPages of a paginated list. The bool is true when
// the page cap or a non-paginated shape stopped the read before completeness
// was proven; a caller must not present the result as the whole collection.
func (a *API) collectList(ctx context.Context, instanceID, opID string, maxPages int) (json.RawMessage, bool, error) {
	var all []json.RawMessage
	truncated := false
	ctx, cancel := a.durationContext(ctx)
	defer cancel()
	for page := 1; page <= maxPages; page++ {
		q := toValues(map[string]string{"page": itoa(page), "page_size": "100"})
		env, err := a.read(ctx, instanceID, opID, nil, q)
		if err != nil {
			return nil, truncated, err
		}
		var coll struct {
			Items      []json.RawMessage `json:"items"`
			Pagination Pagination        `json:"pagination"`
			Total      int64             `json:"total"`
		}
		if err := json.Unmarshal(env.RawData(), &coll); err != nil {
			return env.RawData(), truncated, nil
		}
		all = append(all, coll.Items...)
		if coll.Pagination.TotalPages > 0 {
			if int64(page) >= coll.Pagination.TotalPages {
				return mustJSON(all), truncated, nil
			}
			continue
		}
		// rc.67 always page-counts these lists. Without that member, stop as
		// soon as completeness is not proven rather than re-reading a page
		// and silently duplicating rows.
		if len(coll.Items) > 100 || coll.Total > int64(len(all)) {
			return mustJSON(all), true, nil
		}
		if len(coll.Items) < 100 {
			return mustJSON(all), truncated, nil
		}
		if page == maxPages {
			truncated = true
		}
	}
	return mustJSON(all), truncated, nil
}

func (a *API) collectSnapshot(ctx context.Context, in ConfigExportIn) (*ConfigSnapshot, error) {
	instance, err := a.Instances.Resolve(in.InstanceID)
	if err != nil {
		return nil, toolErr("INSTANCE_NOT_FOUND", "%s", err.Error())
	}
	version, status, _ := a.Instances.Version(ctx, instance)
	snap := &ConfigSnapshot{Instance: instance.ID, Version: version, CollectedAt: time.Now().UTC()}
	if status != compat.VersionSupported {
		snap.Warnings = append(snap.Warnings, "snapshot collected from an unverified upstream version; section shapes may differ")
	}
	max := a.Config.Limits.MaxRows
	if max <= 0 || max > 100 {
		max = 100
	}
	if in.MaxGroups > 0 && in.MaxGroups < max {
		max = in.MaxGroups
	}
	groups, truncated, warnings, err := a.collectGroups(ctx, in.InstanceID, max)
	if err != nil {
		return nil, err
	}
	snap.Groups = groups
	snap.Truncated = truncated
	snap.Warnings = append(snap.Warnings, warnings...)
	noteSection := func(section string, truncated bool) {
		if truncated {
			snap.Truncated = true
			snap.SectionTruncated = append(snap.SectionTruncated, section)
			snap.Warnings = append(snap.Warnings, section+
				" stopped before completeness was proven (page cap or no pagination member); later items may be missing, so this section is not the whole collection")
		}
	}
	readList := func(section, opID string, maxPages int, assign func(json.RawMessage)) {
		raw, trunc, err := a.collectList(ctx, in.InstanceID, opID, maxPages)
		if err != nil {
			if snap.SectionErrors == nil {
				snap.SectionErrors = map[string]string{}
			}
			snap.SectionErrors[section] = AsToolError(err).Code
			snap.Warnings = append(snap.Warnings, section+
				" was not read ("+AsToolError(err).Code+"); its absence from this snapshot is not evidence that it is empty")
			return
		}
		noteSection(section, trunc)
		assign(raw)
	}
	if in.IncludeGroupDetails {
		snap.GroupSettings = map[string]json.RawMessage{}
		snap.GroupModels = map[string]json.RawMessage{}
		noteGroupError := func(section, code string) {
			if snap.SectionErrors == nil {
				snap.SectionErrors = map[string]string{}
			}
			snap.SectionErrors[section] = code
			snap.Warnings = append(snap.Warnings, section+
				" was not read ("+code+"); its absence from this snapshot is not evidence that it is empty")
		}
		for _, raw := range groups {
			var g struct {
				ID uint64 `json:"id"`
			}
			if json.Unmarshal(raw, &g) != nil || g.ID == 0 {
				continue
			}
			key := itoa64(int64(g.ID))
			settingsKey := "group:" + key + "/settings"
			if env, err := a.read(ctx, in.InstanceID, "control.groups.settings.get", map[string]string{"group_id": key}, nil); err != nil {
				noteGroupError(settingsKey, AsToolError(err).Code)
			} else if problem := groupSettingsProblem(env.RawData()); problem != "" {
				noteGroupError(settingsKey, "RESPONSE_SHAPE")
			} else {
				snap.GroupSettings[key] = env.RawData()
			}
			modelsKey := "group:" + key + "/models"
			if env, err := a.read(ctx, in.InstanceID, "control.groups.models.get", map[string]string{"group_id": key}, nil); err != nil {
				noteGroupError(modelsKey, AsToolError(err).Code)
			} else {
				var doc struct {
					Items *[]json.RawMessage `json:"items"`
				}
				if json.Unmarshal(env.RawData(), &doc) != nil || doc.Items == nil {
					noteGroupError(modelsKey, "RESPONSE_SHAPE")
				} else {
					snap.GroupModels[key] = env.RawData()
				}
			}
		}
	}
	readList("project_models", "control.models.list", 5, func(raw json.RawMessage) { snap.Models = raw })
	if env, err := a.read(ctx, in.InstanceID, "control.models.client-catalog.get", nil, nil); err != nil {
		if snap.SectionErrors == nil {
			snap.SectionErrors = map[string]string{}
		}
		snap.SectionErrors["client_catalog"] = AsToolError(err).Code
		snap.Warnings = append(snap.Warnings, "client_catalog was not read ("+AsToolError(err).Code+"); its absence from this snapshot is not evidence that it is empty")
	} else {
		snap.ClientCatalog = env.RawData()
	}
	readList("model_prices", "control.model-prices.list", 5, func(raw json.RawMessage) { snap.Prices = raw })
	readList("proxies", "control.proxies.list", 3, func(raw json.RawMessage) { snap.Proxies = raw })
	readList("access_keys", "control.access-keys.list", 3, func(raw json.RawMessage) { snap.AccessKeys = raw })
	if env, err := a.read(ctx, in.InstanceID, "control.settings.get", nil, nil); err != nil {
		if snap.SectionErrors == nil {
			snap.SectionErrors = map[string]string{}
		}
		snap.SectionErrors["settings"] = AsToolError(err).Code
		snap.Warnings = append(snap.Warnings, "settings was not read ("+AsToolError(err).Code+"); its absence from this snapshot is not evidence that it is empty")
	} else {
		snap.Settings = env.RawData()
	}
	return snap, nil
}

// config_export writes a snapshot artifact and returns counts only.
func (a *API) configExport(ctx context.Context, in ConfigExportIn) (ConfigExportOut, error) {
	snap, err := a.collectSnapshot(ctx, in)
	if err != nil {
		return ConfigExportOut{}, err
	}
	out := ConfigExportOut{InstanceID: snap.Instance, Truncated: snap.Truncated, Warnings: snap.Warnings,
		SectionErrors: snap.SectionErrors, SectionTruncated: snap.SectionTruncated}
	out.Counts = snapshotCounts(snap)
	out.Warnings = append(out.Warnings,
		"configuration export is not a database backup: history, runtime counters, per-credential secrets and OAuth tokens are not included")
	if a.Artifacts == nil {
		out.Warnings = append(out.Warnings, "no artifact root: snapshot was not persisted")
		return out, nil
	}
	payload, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return ConfigExportOut{}, toolErr("REPORT_RENDER_FAILED", "%s", err.Error())
	}
	meta, err := a.Artifacts.PutText(artifacts.KindSnapshot, "application/json", payload, artifacts.Meta{
		Operation: "gptload_config_export", Instance: snap.Instance, Source: "configuration snapshot", Redacted: true,
	})
	if err != nil {
		return ConfigExportOut{}, toolErr("ARTIFACT_WRITE_FAILED", "%s", err.Error())
	}
	out.Artifact = &meta
	return out, nil
}

func snapshotCounts(snap *ConfigSnapshot) map[string]int {
	counts := map[string]int{"groups": len(snap.Groups)}
	for _, section := range []struct {
		name string
		raw  json.RawMessage
	}{
		{"project_models", snap.Models}, {"model_prices", snap.Prices},
		{"proxies", snap.Proxies}, {"access_keys", snap.AccessKeys},
	} {
		if len(section.raw) == 0 {
			continue
		}
		var items []json.RawMessage
		if json.Unmarshal(section.raw, &items) == nil {
			counts[section.name] = len(items)
		}
	}
	return counts
}

type SnapshotQueryIn struct {
	ArtifactID      string `json:"artifact_id" jsonschema:"snapshot artifact id from gptload_config_export"`
	InstanceID      string `json:"instance_id,omitempty" jsonschema:"when set, compare the snapshot with this live instance instead of a second artifact"`
	OtherArtifactID string `json:"other_artifact_id,omitempty" jsonschema:"second snapshot artifact to compare with"`
}

type SectionDiff struct {
	Section string   `json:"section"`
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
	Changed []string `json:"changed,omitempty"`
	Same    int      `json:"same"`
	Note    string   `json:"note,omitempty"`
}

type ConfigDiffOut struct {
	Left     string        `json:"left"`
	Right    string        `json:"right"`
	Diff     []SectionDiff `json:"diff"`
	Warnings []string      `json:"warnings"`
}

func (a *API) loadSnapshot(id string) (*ConfigSnapshot, error) {
	if a.Artifacts == nil {
		return nil, toolErr("ARTIFACTS_DISABLED", "snapshot comparison needs an artifact root")
	}
	meta, payload, err := a.Artifacts.Get(id)
	if err != nil {
		return nil, toolErr("ARTIFACT_NOT_FOUND", "snapshot artifact is missing or expired")
	}
	if meta.Kind != artifacts.KindSnapshot {
		return nil, toolErr("ARTIFACT_KIND", "artifact %s is not a configuration snapshot", id)
	}
	var snap ConfigSnapshot
	if err := json.Unmarshal(payload, &snap); err != nil {
		return nil, toolErr("ARTIFACT_CORRUPT", "snapshot artifact is not decodable")
	}
	return &snap, nil
}

func (a *API) configDiff(ctx context.Context, in SnapshotQueryIn) (ConfigDiffOut, error) {
	left, err := a.loadSnapshot(in.ArtifactID)
	if err != nil {
		return ConfigDiffOut{}, err
	}
	var right *ConfigSnapshot
	switch {
	case in.InstanceID != "":
		right, err = a.collectSnapshot(ctx, ConfigExportIn{InstanceID: in.InstanceID, IncludeGroupDetails: true})
	case in.OtherArtifactID != "":
		right, err = a.loadSnapshot(in.OtherArtifactID)
	default:
		return ConfigDiffOut{}, toolErr("INVALID_PARAMETER", "provide instance_id or other_artifact_id")
	}
	if err != nil {
		return ConfigDiffOut{}, err
	}
	out := ConfigDiffOut{
		Left:     left.Instance + "@" + left.CollectedAt.Format(time.RFC3339),
		Right:    right.Instance + "@" + right.CollectedAt.Format(time.RFC3339),
		Warnings: []string{"comparison is structural: runtime state, counters and secrets are not part of a snapshot"},
	}
	out.Diff = append(out.Diff, diffKeyed("groups", left.Groups, right.Groups, groupKey))
	out.Diff = append(out.Diff, diffRecords("project_models", left.Models, right.Models, "id"))
	out.Diff = append(out.Diff, diffRecords("model_prices", left.Prices, right.Prices, "id"))
	out.Diff = append(out.Diff, diffRecords("proxies", left.Proxies, right.Proxies, "id"))
	out.Diff = append(out.Diff, diffRecords("access_keys", left.AccessKeys, right.AccessKeys, "id"))
	out.Diff = append(out.Diff, diffGroupDetails("group_settings", left.GroupSettings, right.GroupSettings))
	out.Diff = append(out.Diff, diffGroupDetails("group_models", left.GroupModels, right.GroupModels))
	for i := range out.Diff {
		if note := sectionDiffCaveat(out.Diff[i].Section, left, right); note != "" {
			out.Diff[i].Note = note
		}
	}
	if len(left.Warnings) > 0 || len(right.Warnings) > 0 {
		out.Warnings = append(out.Warnings, "one or both snapshots reported collection warnings; missing sections are not proven absent")
	}
	return out, nil
}

func groupKey(raw json.RawMessage) string {
	var g struct {
		ID   uint64 `json:"id"`
		Name string `json:"name"`
	}
	_ = json.Unmarshal(raw, &g)
	if g.Name != "" {
		return g.Name
	}
	return itoa64(int64(g.ID))
}

func canonicalHash(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		sum := sha256.Sum256(raw)
		return hex.EncodeToString(sum[:])
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		sum := sha256.Sum256(raw)
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func diffKeyed(section string, left, right []json.RawMessage, keyFn func(json.RawMessage) string) SectionDiff {
	out := SectionDiff{Section: section}
	lmap := map[string]string{}
	rmap := map[string]string{}
	for _, raw := range left {
		lmap[keyFn(raw)] = canonicalHash(raw)
	}
	for _, raw := range right {
		rmap[keyFn(raw)] = canonicalHash(raw)
	}
	for k, lh := range lmap {
		if rh, ok := rmap[k]; !ok {
			out.Removed = append(out.Removed, k)
		} else if rh != lh {
			out.Changed = append(out.Changed, k)
		} else {
			out.Same++
		}
	}
	for k := range rmap {
		if _, ok := lmap[k]; !ok {
			out.Added = append(out.Added, k)
		}
	}
	sort.Strings(out.Added)
	sort.Strings(out.Removed)
	sort.Strings(out.Changed)
	return out
}

func diffRecords(section string, left, right json.RawMessage, keyField string) SectionDiff {
	var l, r []json.RawMessage
	_ = json.Unmarshal(left, &l)
	_ = json.Unmarshal(right, &r)
	return diffKeyed(section, l, r, func(raw json.RawMessage) string {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return canonicalHash(raw)
		}
		if v, ok := obj[keyField]; ok {
			var id uint64
			if json.Unmarshal(v, &id) == nil {
				return itoa64(int64(id))
			}
			var s string
			if json.Unmarshal(v, &s) == nil {
				return s
			}
		}
		return canonicalHash(raw)
	})
}

func diffGroupDetails(section string, left, right map[string]json.RawMessage) SectionDiff {
	out := SectionDiff{Section: section}
	for k, lv := range left {
		rv, ok := right[k]
		if !ok {
			out.Removed = append(out.Removed, k)
			continue
		}
		if canonicalHash(lv) != canonicalHash(rv) {
			out.Changed = append(out.Changed, k)
		} else {
			out.Same++
		}
	}
	for k := range right {
		if _, ok := left[k]; !ok {
			out.Added = append(out.Added, k)
		}
	}
	sort.Strings(out.Added)
	sort.Strings(out.Removed)
	sort.Strings(out.Changed)
	return out
}

func sectionDiffCaveat(section string, snapshots ...*ConfigSnapshot) string {
	key := section
	for _, s := range snapshots {
		for _, t := range s.SectionTruncated {
			if t == key {
				return "one or both snapshots stopped this section before completeness was proven; added/removed keys are not proven absent"
			}
		}
		if _, ok := s.SectionErrors[key]; ok {
			return "one or both snapshots could not read this section; a missing key is not proof that it was absent upstream"
		}
		if section == "group_settings" || section == "group_models" {
			suffix := "/settings"
			if section == "group_models" {
				suffix = "/models"
			}
			for k := range s.SectionErrors {
				if strings.HasPrefix(k, "group:") && strings.HasSuffix(k, suffix) {
					return "at least one group's " + strings.TrimPrefix(suffix, "/") +
						" document could not be read; a missing key is not proof that it was absent upstream"
				}
			}
		}
	}
	return ""
}

type ConfigImportPreviewIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"target instance"`
	ArtifactID string `json:"artifact_id" jsonschema:"snapshot artifact to compare against the live instance"`
}

type ConfigImportPreviewOut struct {
	Diff      ConfigDiffOut `json:"diff"`
	ApplyPath string        `json:"apply_path"`
	Warnings  []string      `json:"warnings"`
}

func (a *API) configImportPreview(ctx context.Context, in ConfigImportPreviewIn) (ConfigImportPreviewOut, error) {
	diff, err := a.configDiff(ctx, SnapshotQueryIn{ArtifactID: in.ArtifactID, InstanceID: in.InstanceID})
	if err != nil {
		return ConfigImportPreviewOut{}, err
	}
	return ConfigImportPreviewOut{
		Diff:      diff,
		ApplyPath: "rc.67 exposes no whole-configuration import route: apply individual changes through gptload_change_preview with typed steps",
		Warnings: []string{
			"missing credentials and secrets are never restored from a snapshot",
			"ID remap is not automatic for cross-instance imports",
		},
	}, nil
}

type ClonePreviewIn struct {
	InstanceID         string `json:"instance_id,omitempty" jsonschema:"instance holding the source group"`
	GroupID            uint64 `json:"group_id" jsonschema:"source group id"`
	NewName            string `json:"new_name" jsonschema:"name for the cloned group"`
	IncludeCredentials bool   `json:"include_credentials,omitempty" jsonschema:"not supported: credentials are never cloned by this tool"`
}

type ClonePreviewOut struct {
	PlanID   string         `json:"plan_id,omitempty"`
	Source   string         `json:"source_group"`
	NewName  string         `json:"new_name"`
	Steps    []PlanStepView `json:"steps"`
	Warnings []string       `json:"warnings"`
}

func (a *API) groupClonePreview(ctx context.Context, in ClonePreviewIn) (ClonePreviewOut, error) {
	if err := requireNonEmpty("new_name", in.NewName); err != nil {
		return ClonePreviewOut{}, err
	}
	if a.Journal == nil {
		return ClonePreviewOut{}, toolErr("JOURNAL_DISABLED", "cloning needs a journal")
	}
	p, err := groupParams(in.GroupID)
	if err != nil {
		return ClonePreviewOut{}, err
	}
	settingsEnv, err := a.read(ctx, in.InstanceID, "control.groups.settings.get", p, nil)
	if err != nil {
		return ClonePreviewOut{}, err
	}
	if problem := groupSettingsProblem(settingsEnv.RawData()); problem != "" {
		return ClonePreviewOut{}, toolErr("RESPONSE_SHAPE", "the group settings read returned no usable document: %s", problem)
	}
	var settings struct {
		ChannelID          string          `json:"channel_id"`
		ConnectionType     string          `json:"connection_type"`
		Params             json.RawMessage `json:"params"`
		Priority           int32           `json:"priority"`
		PriceMultiplier    string          `json:"price_multiplier"`
		ValidationModel    *string         `json:"validation_model"`
		ValidationProtocol *string         `json:"validation_protocol"`
		Enabled            bool            `json:"enabled"`
	}
	if err := json.Unmarshal(settingsEnv.RawData(), &settings); err != nil {
		return ClonePreviewOut{}, toolErr("RESPONSE_SHAPE", "group settings are not the documented shape")
	}
	modelsEnv, err := a.read(ctx, in.InstanceID, "control.groups.models.get", p, nil)
	if err != nil {
		return ClonePreviewOut{}, err
	}
	var models struct {
		Items *[]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(modelsEnv.RawData(), &models); err != nil || models.Items == nil {
		return ClonePreviewOut{}, toolErr("RESPONSE_SHAPE",
			"the group models read returned no items member; an empty plan model list would hide an unread document")
	}
	modelDoc := mustJSON(*models.Items)

	step := ChangeStep{
		Op: "group_create", ConfirmName: in.NewName, ChannelID: settings.ChannelID,
		ConnectionType: settings.ConnectionType, Params: settings.Params, Models: modelDoc,
		Priority: &settings.Priority, PriceMultiplier: &settings.PriceMultiplier,
	}
	plan, err := a.changePreview(ctx, ChangePreviewIn{
		InstanceID: in.InstanceID,
		Summary:    "clone group " + itoa64(int64(in.GroupID)) + " to " + in.NewName,
		Steps:      []ChangeStep{step},
	})
	if err != nil {
		return ClonePreviewOut{}, err
	}
	out := ClonePreviewOut{PlanID: plan.PlanID, Source: itoa64(int64(in.GroupID)), NewName: in.NewName, Steps: plan.Steps}
	out.Warnings = append(out.Warnings,
		"the clone contains configuration only: credentials, OAuth stages, runtime counters, quota history and cooldowns are not copied",
		"copying provider credentials is a separate privileged flow (gptload_credentials_export + manual operator import); it is never automatic")
	if in.IncludeCredentials {
		out.Warnings = append(out.Warnings, "include_credentials was ignored: this tool never clones secrets")
	}
	return out, nil
}

type CloneApplyIn struct {
	PlanID string `json:"plan_id" jsonschema:"clone plan id"`
}

func (a *API) groupCloneApply(ctx context.Context, in CloneApplyIn) (ChangeApplyOut, error) {
	return a.changeApply(ctx, ChangeApplyIn{PlanID: in.PlanID})
}

type MigrationPreviewIn struct {
	SourceInstanceID string `json:"source_instance_id" jsonschema:"instance to read from"`
	TargetInstanceID string `json:"target_instance_id" jsonschema:"instance to write to"`
	NamePrefix       string `json:"name_prefix,omitempty" jsonschema:"prefix added to migrated group names"`
	DryRunOnly       bool   `json:"dry_run_only,omitempty" jsonschema:"only produce the comparison, no plan"`
}

type MigrationItem struct {
	SourceGroupID uint64 `json:"source_group_id"`
	Name          string `json:"name"`
	Action        string `json:"action"`
	Reason        string `json:"reason"`
}

type MigrationPreviewOut struct {
	Source     string          `json:"source_instance"`
	Target     string          `json:"target_instance"`
	Compatible bool            `json:"versions_compatible"`
	Items      []MigrationItem `json:"items"`
	PlanID     string          `json:"plan_id,omitempty"`
	Steps      []PlanStepView  `json:"steps,omitempty"`
	Warnings   []string        `json:"warnings"`
}

func (a *API) migrationPreview(ctx context.Context, in MigrationPreviewIn) (MigrationPreviewOut, error) {
	src, err := a.Instances.Resolve(in.SourceInstanceID)
	if err != nil {
		return MigrationPreviewOut{}, toolErr("INSTANCE_NOT_FOUND", "source: %s", err.Error())
	}
	dst, err := a.Instances.Resolve(in.TargetInstanceID)
	if err != nil {
		return MigrationPreviewOut{}, toolErr("INSTANCE_NOT_FOUND", "target: %s", err.Error())
	}
	if src.ID == dst.ID {
		return MigrationPreviewOut{}, toolErr("INVALID_PARAMETER", "source and target instances must differ")
	}
	srcVersion, srcStatus, srcVerErr := a.Instances.Version(ctx, src)
	dstVersion, dstStatus, dstVerErr := a.Instances.Version(ctx, dst)
	out := MigrationPreviewOut{Source: src.ID, Target: dst.ID}
	// "Compatible" is a claim about two verified releases. Two unverified
	// builds are not evidence of compatibility, even when their labels match.
	out.Compatible = srcStatus == compat.VersionSupported && dstStatus == compat.VersionSupported
	switch {
	case srcStatus == compat.VersionSupported && dstStatus == compat.VersionSupported:
		// both are in the verified release set
	case srcStatus != compat.VersionSupported && dstStatus != compat.VersionSupported:
		out.Warnings = append(out.Warnings,
			"version compatibility is not established: neither source ("+versionLabel(srcVersion, srcStatus, srcVerErr)+
				") nor target ("+versionLabel(dstVersion, dstStatus, dstVerErr)+") is a verified release")
	case srcStatus != compat.VersionSupported:
		out.Warnings = append(out.Warnings,
			"version compatibility is not established: source "+versionLabel(srcVersion, srcStatus, srcVerErr)+
				" is not a verified release")
	default:
		out.Warnings = append(out.Warnings,
			"version compatibility is not established: target "+versionLabel(dstVersion, dstStatus, dstVerErr)+
				" is not a verified release")
	}
	srcGroups, _, warns, err := a.collectGroups(ctx, src.ID, 100)
	if err != nil {
		return MigrationPreviewOut{}, err
	}
	out.Warnings = append(out.Warnings, warns...)
	dstGroups, dstTruncated, dstWarns, err := a.collectGroups(ctx, dst.ID, 100)
	if err != nil {
		return MigrationPreviewOut{}, err
	}
	out.Warnings = append(out.Warnings, dstWarns...)
	if dstTruncated {
		out.Warnings = append(out.Warnings,
			"the target group inventory was truncated; name collisions beyond the read page are not detected, so a create step may target an existing name")
	}
	existing := map[string]bool{}
	for _, raw := range dstGroups {
		var g struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &g)
		existing[g.Name] = true
	}
	var steps []ChangeStep
	for _, raw := range srcGroups {
		var g struct {
			ID   uint64 `json:"id"`
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &g)
		name := in.NamePrefix + g.Name
		item := MigrationItem{SourceGroupID: g.ID, Name: name}
		if existing[name] {
			item.Action = "skip"
			item.Reason = "a group with this name already exists on the target"
			out.Items = append(out.Items, item)
			continue
		}
		settingsEnv, serr := a.read(ctx, src.ID, "control.groups.settings.get", map[string]string{"group_id": itoa64(int64(g.ID))}, nil)
		if serr != nil {
			item.Action = "skip"
			item.Reason = "settings unreadable: " + AsToolError(serr).Code
			out.Items = append(out.Items, item)
			continue
		}
		if problem := groupSettingsProblem(settingsEnv.RawData()); problem != "" {
			item.Action = "skip"
			item.Reason = "settings unusable: " + problem
			out.Items = append(out.Items, item)
			continue
		}
		var settings struct {
			ChannelID       string          `json:"channel_id"`
			ConnectionType  string          `json:"connection_type"`
			Params          json.RawMessage `json:"params"`
			Priority        int32           `json:"priority"`
			PriceMultiplier string          `json:"price_multiplier"`
		}
		if err := json.Unmarshal(settingsEnv.RawData(), &settings); err != nil {
			item.Action = "skip"
			item.Reason = "settings malformed: " + err.Error()
			out.Items = append(out.Items, item)
			continue
		}
		modelsEnv, merr := a.read(ctx, src.ID, "control.groups.models.get", map[string]string{"group_id": itoa64(int64(g.ID))}, nil)
		if merr != nil {
			item.Action = "skip"
			item.Reason = "models unreadable: " + AsToolError(merr).Code
			out.Items = append(out.Items, item)
			continue
		}
		var m struct {
			Items *[]json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(modelsEnv.RawData(), &m); err != nil || m.Items == nil {
			item.Action = "skip"
			item.Reason = "models document has no items member"
			out.Items = append(out.Items, item)
			continue
		}
		modelsDoc := mustJSON(*m.Items)
		item.Action = "create"
		item.Reason = "group configuration (no credentials) is recreated on the target"
		out.Items = append(out.Items, item)
		steps = append(steps, ChangeStep{
			Op: "group_create", ConfirmName: name, ChannelID: settings.ChannelID,
			ConnectionType: settings.ConnectionType, Params: settings.Params, Models: modelsDoc,
			Priority: &settings.Priority, PriceMultiplier: &settings.PriceMultiplier,
		})
	}
	if !in.DryRunOnly && len(steps) > 0 {
		plan, perr := a.changePreview(ctx, ChangePreviewIn{
			InstanceID: dst.ID,
			Summary:    "migration " + src.ID + " -> " + dst.ID + " (" + itoa(len(steps)) + " groups)",
			Steps:      steps,
		})
		if perr != nil {
			return MigrationPreviewOut{}, perr
		}
		out.PlanID = plan.PlanID
		out.Steps = plan.Steps
	}
	out.Warnings = append(out.Warnings,
		"credentials, OAuth stages, quota history and runtime counters are not migrated",
		"target credentials must exist before the migrated groups can serve traffic",
		"IDs are not portable: the plan creates new groups with new ids on the target")
	return out, nil
}

func versionLabel(version string, status compat.VersionStatus, errText string) string {
	label := version
	if strings.TrimSpace(label) == "" {
		label = "version unavailable"
	}
	label += " (" + string(status) + ")"
	if errText != "" {
		label += ": " + errText
	}
	return label
}

type MigrationApplyIn struct {
	PlanID string `json:"plan_id" jsonschema:"migration plan id from gptload_migration_preview"`
}

func (a *API) migrationApply(ctx context.Context, in MigrationApplyIn) (ChangeApplyOut, error) {
	return a.changeApply(ctx, ChangeApplyIn{PlanID: in.PlanID})
}

type SnapshotCompareIn struct {
	ArtifactID      string `json:"artifact_id" jsonschema:"first snapshot artifact"`
	OtherArtifactID string `json:"other_artifact_id" jsonschema:"second snapshot artifact"`
}

func (a *API) snapshotCompare(ctx context.Context, in SnapshotCompareIn) (ConfigDiffOut, error) {
	if in.OtherArtifactID == "" {
		return ConfigDiffOut{}, toolErr("INVALID_PARAMETER", "other_artifact_id is required")
	}
	return a.configDiff(ctx, SnapshotQueryIn{ArtifactID: in.ArtifactID, OtherArtifactID: in.OtherArtifactID})
}

func RegisterClone(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_config_export", Title: "Export configuration snapshot",
		Description: "Collect a redacted, bounded configuration snapshot into an artifact. Not a database backup; no secrets.",
		Annotations: mutating(false, false),
	}, a.configExport)
	add(s, &mcp.Tool{
		Name: "gptload_config_diff", Title: "Diff configuration",
		Description: "Compare a snapshot artifact with another snapshot or with a live instance, section by section.",
		Annotations: readOnly(),
	}, a.configDiff)
	add(s, &mcp.Tool{
		Name: "gptload_snapshot_compare", Title: "Compare snapshots",
		Description: "Compare two snapshot artifacts by keyed entities.",
		Annotations: readOnly(),
	}, a.snapshotCompare)
	add(s, &mcp.Tool{
		Name: "gptload_config_import_preview", Title: "Preview configuration import",
		Description: "Diff a snapshot against a live instance and state the apply path. rc.67 has no whole-config import route.",
		Annotations: readOnly(),
	}, a.configImportPreview)
	add(s, &mcp.Tool{
		Name: "gptload_group_clone_preview", Title: "Preview group clone",
		Description: "Build a change plan that recreates a group's configuration under a new name. Credentials are never cloned.",
		Annotations: mutating(false, false),
	}, a.groupClonePreview)
	add(s, &mcp.Tool{
		Name: "gptload_group_clone_apply", Title: "Apply group clone",
		Description: "Apply a clone plan through the change-set pipeline (approval required unless delegated).",
		Annotations: mutating(false, false),
	}, a.groupCloneApply)
	add(s, &mcp.Tool{
		Name: "gptload_migration_preview", Title: "Preview cross-instance migration",
		Description: "Plan group configuration migration between two configured instances with explicit skips and version checks.",
		Annotations: mutating(false, false),
	}, a.migrationPreview)
	add(s, &mcp.Tool{
		Name: "gptload_migration_apply", Title: "Apply migration plan",
		Description: "Apply a migration plan through the change-set pipeline.",
		Annotations: mutating(false, false),
	}, a.migrationApply)
	return []string{
		"gptload_config_export", "gptload_config_diff", "gptload_snapshot_compare",
		"gptload_config_import_preview", "gptload_group_clone_preview", "gptload_group_clone_apply",
		"gptload_migration_preview", "gptload_migration_apply",
	}
}

var _ = strings.TrimSpace
var _ = journal.StatusApplied

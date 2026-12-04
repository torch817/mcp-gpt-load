package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/analytics"
	"github.com/torch817/mcp-gpt-load/internal/artifacts"
)

type UsageFilters struct {
	InstanceID    string  `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	FromMS        int64   `json:"from_ms" jsonschema:"window start, epoch milliseconds (UTC)"`
	ToMS          int64   `json:"to_ms" jsonschema:"window end, epoch milliseconds (UTC)"`
	GroupID       *uint64 `json:"group_id,omitempty" jsonschema:"filter by group id"`
	AccessKeyID   *uint64 `json:"access_key_id,omitempty" jsonschema:"filter by access key id"`
	ChannelID     string  `json:"channel_id,omitempty" jsonschema:"filter by channel id"`
	CredentialID  *uint64 `json:"credential_id,omitempty" jsonschema:"filter by credential id"`
	UpstreamModel string  `json:"upstream_model,omitempty" jsonschema:"filter by upstream model"`
}

func (f UsageFilters) query() (map[string]string, error) {
	if f.FromMS <= 0 || f.ToMS <= f.FromMS {
		return nil, toolErr("INVALID_PARAMETER", "from_ms/to_ms must define a positive window")
	}
	if f.ToMS-f.FromMS > 366*24*3600*1000 {
		return nil, toolErr("LIMIT_EXCEEDED", "usage windows longer than 366 days are refused")
	}
	q := map[string]string{"from_ms": itoa64(f.FromMS), "to_ms": itoa64(f.ToMS)}
	if f.GroupID != nil {
		q["group_id"] = itoa64(int64(*f.GroupID))
	}
	if f.AccessKeyID != nil {
		q["access_key_id"] = itoa64(int64(*f.AccessKeyID))
	}
	if f.ChannelID != "" {
		q["channel_id"] = f.ChannelID
	}
	if f.CredentialID != nil {
		q["credential_id"] = itoa64(int64(*f.CredentialID))
	}
	if f.UpstreamModel != "" {
		q["upstream_model"] = f.UpstreamModel
	}
	return q, nil
}

func (a *API) fetchUsage(ctx context.Context, in UsageFilters) (*analytics.Usage, string, string, error) {
	q, err := in.query()
	if err != nil {
		return nil, "", "", err
	}
	env, err := a.read(ctx, in.InstanceID, "control.usage", nil, toValues(q))
	if err != nil {
		return nil, "", "", err
	}
	usage, err := analytics.Parse(env.RawData())
	if err != nil {
		return nil, "", "", toolErr("RESPONSE_SHAPE", "%s", err.Error())
	}
	version := env.UpstreamVersion
	instance := env.InstanceID
	return usage, instance, version, nil
}

type UsageSummaryOut struct {
	InstanceID        string                        `json:"instance_id"`
	ObservedAt        string                        `json:"observed_at"`
	UpstreamVersion   string                        `json:"upstream_version,omitempty"`
	Interval          analytics.Interval            `json:"interval_utc"`
	RequestedInterval analytics.Interval            `json:"requested_interval_utc"`
	Filters           map[string]string             `json:"filters,omitempty"`
	Usage             *analytics.Usage              `json:"usage"`
	Health            []string                      `json:"data_quality,omitempty"`
	Distributions     []analytics.DistributionTruth `json:"distribution_interpretation,omitempty"`
	Notes             []string                      `json:"notes"`
}

func (a *API) usageSummary(ctx context.Context, in UsageFilters) (UsageSummaryOut, error) {
	q, err := in.query()
	if err != nil {
		return UsageSummaryOut{}, err
	}
	usage, instance, version, err := a.fetchUsage(ctx, in)
	if err != nil {
		return UsageSummaryOut{}, err
	}
	requested := analytics.Interval{FromMS: in.FromMS, ToMS: in.ToMS}
	health := analytics.HealthNotes(usage)
	if note := intervalTruthNote(requested, analytics.Interval{FromMS: usage.FromMS, ToMS: usage.ToMS}); note != "" {
		health = append(health, note)
	}
	return UsageSummaryOut{
		InstanceID:        instance,
		ObservedAt:        time.Now().UTC().Format(time.RFC3339Nano),
		UpstreamVersion:   version,
		Interval:          analytics.Interval{FromMS: usage.FromMS, ToMS: usage.ToMS},
		RequestedInterval: requested,
		Filters:           q,
		Usage:             usage,
		Health:            health,
		Distributions:     analytics.DescribeDistributions(usage.Distributions),
		Notes: []string{
			"granularity and bucket width are computed by GPT Load; this server never invents granularity/group_by parameters",
			"cost is an estimate from the price table, not a provider invoice",
			"subscription groups carry no per-token bill: for them the estimate is a reference value of the quota that was consumed, not money charged. Per-window subscription reference cost comes from gptload_subscription_quota",
			"distribution items are top-5 plus an Other aggregate, not a complete leaderboard",
		},
	}, nil
}

type UsageCompareIn struct {
	InstanceID    string  `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	FromMS        int64   `json:"from_ms" jsonschema:"current window start"`
	ToMS          int64   `json:"to_ms" jsonschema:"current window end"`
	PrevFromMS    int64   `json:"prev_from_ms,omitempty" jsonschema:"previous window start; defaults to the same length immediately before from_ms"`
	PrevToMS      int64   `json:"prev_to_ms,omitempty" jsonschema:"previous window end; defaults to from_ms"`
	GroupID       *uint64 `json:"group_id,omitempty"`
	AccessKeyID   *uint64 `json:"access_key_id,omitempty"`
	ChannelID     string  `json:"channel_id,omitempty"`
	CredentialID  *uint64 `json:"credential_id,omitempty"`
	UpstreamModel string  `json:"upstream_model,omitempty"`
}

type UsageCompareOut struct {
	InstanceID        string               `json:"instance_id"`
	Current           analytics.Interval   `json:"current_interval_utc"`
	Previous          analytics.Interval   `json:"previous_interval_utc"`
	RequestedCurrent  analytics.Interval   `json:"requested_current_interval_utc"`
	RequestedPrevious analytics.Interval   `json:"requested_previous_interval_utc"`
	CurrentFilters    map[string]string    `json:"current_filters,omitempty"`
	PreviousFilters   map[string]string    `json:"previous_filters,omitempty"`
	WindowsOverlap    bool                 `json:"windows_overlap"`
	OverlapMS         int64                `json:"overlap_ms,omitempty"`
	Comparison        analytics.Comparison `json:"comparison"`
	CurrentSummary    analytics.Aggregate  `json:"current_summary"`
	PreviousSummary   analytics.Aggregate  `json:"previous_summary"`
	Health            []string             `json:"data_quality,omitempty"`
	Notes             []string             `json:"notes"`
}

func (a *API) usageCompare(ctx context.Context, in UsageCompareIn) (UsageCompareOut, error) {
	curFilters := UsageFilters{
		InstanceID: in.InstanceID, FromMS: in.FromMS, ToMS: in.ToMS, GroupID: in.GroupID,
		AccessKeyID: in.AccessKeyID, ChannelID: in.ChannelID, CredentialID: in.CredentialID,
		UpstreamModel: in.UpstreamModel,
	}
	if curFilters.FromMS <= 0 || curFilters.ToMS <= curFilters.FromMS {
		return UsageCompareOut{}, toolErr("INVALID_PARAMETER", "from_ms/to_ms must define a positive window")
	}
	width := curFilters.ToMS - curFilters.FromMS
	prevFrom, prevTo := in.PrevFromMS, in.PrevToMS
	if prevFrom == 0 && prevTo == 0 {
		prevTo = curFilters.FromMS
		prevFrom = prevTo - width
	}
	if prevFrom <= 0 || prevTo <= prevFrom {
		return UsageCompareOut{}, toolErr("INVALID_PARAMETER", "previous window is invalid")
	}
	if prevTo-prevFrom != width {
		return UsageCompareOut{}, toolErr("INVALID_PARAMETER",
			"previous window width (%d ms) must equal the current window width (%d ms); absolute deltas across unequal periods are refused",
			prevTo-prevFrom, width)
	}
	prevFilters := curFilters
	prevFilters.FromMS, prevFilters.ToMS = prevFrom, prevTo

	curQuery, err := curFilters.query()
	if err != nil {
		return UsageCompareOut{}, err
	}
	prevQuery, err := prevFilters.query()
	if err != nil {
		return UsageCompareOut{}, err
	}

	cur, instance, _, err := a.fetchUsage(ctx, curFilters)
	if err != nil {
		return UsageCompareOut{}, err
	}
	prev, _, _, err := a.fetchUsage(ctx, prevFilters)
	if err != nil {
		return UsageCompareOut{}, err
	}
	requestedCurrent := analytics.Interval{FromMS: curFilters.FromMS, ToMS: curFilters.ToMS}
	requestedPrevious := analytics.Interval{FromMS: prevFilters.FromMS, ToMS: prevFilters.ToMS}
	health := append(
		windowHealth("previous window", requestedPrevious, analytics.Interval{FromMS: prev.FromMS, ToMS: prev.ToMS}, prev),
		windowHealth("current window", requestedCurrent, analytics.Interval{FromMS: cur.FromMS, ToMS: cur.ToMS}, cur)...)
	out := UsageCompareOut{
		InstanceID:        instance,
		Current:           analytics.Interval{FromMS: cur.FromMS, ToMS: cur.ToMS},
		Previous:          analytics.Interval{FromMS: prev.FromMS, ToMS: prev.ToMS},
		RequestedCurrent:  requestedCurrent,
		RequestedPrevious: requestedPrevious,
		CurrentFilters:    curQuery,
		PreviousFilters:   prevQuery,
		Comparison:        analytics.Compare(prev.Summary, cur.Summary),
		CurrentSummary:    cur.Summary,
		PreviousSummary:   prev.Summary,
		Health:            health,
		Notes: []string{
			"both windows are read from /api/usage at call time; the comparison is only as complete as the upstream counters",
			"a percentage change of \"n/a\" means the previous period had zero for that metric",
		},
	}
	overlap := minInt64(requestedCurrent.ToMS, requestedPrevious.ToMS) - maxInt64(requestedCurrent.FromMS, requestedPrevious.FromMS)
	if overlap > 0 {
		out.WindowsOverlap = true
		out.OverlapMS = overlap
		out.Notes = append(out.Notes, fmt.Sprintf(
			"the comparison windows overlap by %d ms; each delta compares two reads over partly the same interval, so the periods are not independent even though the arithmetic is valid",
			overlap))
	}
	return out, nil
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// windowHealth labels each data-quality note with the window it describes and
// adds an interval-truth note when the upstream echo is absent or different.
func windowHealth(label string, requested, echo analytics.Interval, u *analytics.Usage) []string {
	notes := analytics.HealthNotes(u)
	out := make([]string, 0, len(notes)+1)
	for _, note := range notes {
		out = append(out, label+": "+note)
	}
	if note := intervalTruthNote(requested, echo); note != "" {
		out = append(out, label+": "+note)
	}
	return out
}

// intervalTruthNote compares the requested window with the upstream echo.
func intervalTruthNote(requested, echo analytics.Interval) string {
	if echo.FromMS == 0 && echo.ToMS == 0 {
		return fmt.Sprintf("upstream response omitted from_ms/to_ms; interval_utc is zero. The requested window was %s and is recorded as the requested interval",
			requested.String())
	}
	if echo != requested {
		return fmt.Sprintf("upstream echoed interval %s, which differs from the requested window %s; interval_utc reflects the upstream echo",
			echo.String(), requested.String())
	}
	return ""
}

type UsageReportIn struct {
	InstanceID    string  `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	FromMS        int64   `json:"from_ms" jsonschema:"window start, epoch milliseconds (UTC)"`
	ToMS          int64   `json:"to_ms" jsonschema:"window end, epoch milliseconds (UTC)"`
	GroupID       *uint64 `json:"group_id,omitempty"`
	AccessKeyID   *uint64 `json:"access_key_id,omitempty"`
	ChannelID     string  `json:"channel_id,omitempty"`
	CredentialID  *uint64 `json:"credential_id,omitempty"`
	UpstreamModel string  `json:"upstream_model,omitempty"`
	Format        string  `json:"format,omitempty" jsonschema:"json|markdown|csv, default json; report_text always carries the rendered document"`
	Persist       *bool   `json:"persist,omitempty" jsonschema:"write the report to an artifact (default true); report_text is returned in-band either way"`
	DisplayTZ     string  `json:"display_timezone,omitempty" jsonschema:"IANA timezone label recorded in the report; calculations stay UTC"`
}

type UsageReportOut struct {
	InstanceID string `json:"instance_id"`
	Format     string `json:"format"`
	// ReportText is the rendered document for the requested format: markdown,
	// CSV, or pretty JSON. It is the same bytes the artifact holds, returned
	// in-band so the caller can read the report without the local-only
	// artifact CLI. The structured Report below is always present.
	ReportText string            `json:"report_text"`
	Report     *analytics.Report `json:"report"`
	Artifact   *artifacts.Meta   `json:"artifact,omitempty"`
	// ArtifactError is set when the report was rendered but could not be
	// persisted; ReportText and Report stay populated.
	ArtifactError string   `json:"artifact_error,omitempty"`
	Warnings      []string `json:"warnings,omitempty"`
}

// renderReport produces the in-band document for a usage report. One payload
// serves both report_text and the artifact, so the two can never disagree.
func renderReport(report analytics.Report, format string) ([]byte, string, string, error) {
	switch format {
	case "json":
		payload, err := report.JSON()
		return payload, "application/json", "json", err
	case "markdown":
		return []byte(report.Markdown()), "text/markdown", "md", nil
	case "csv":
		payload, err := report.CSV()
		return payload, "text/csv", "csv", err
	}
	return nil, "", "", toolErr("INVALID_PARAMETER", "format must be json, markdown or csv")
}

func (a *API) usageReport(ctx context.Context, in UsageReportIn) (UsageReportOut, error) {
	if in.DisplayTZ != "" {
		if _, err := time.LoadLocation(in.DisplayTZ); err != nil {
			return UsageReportOut{}, toolErr("INVALID_PARAMETER",
				"display_timezone must be an IANA timezone name (for example Europe/Moscow); %q is not one: %s", in.DisplayTZ, err)
		}
	}
	filters := UsageFilters{
		InstanceID: in.InstanceID, FromMS: in.FromMS, ToMS: in.ToMS, GroupID: in.GroupID,
		AccessKeyID: in.AccessKeyID, ChannelID: in.ChannelID, CredentialID: in.CredentialID,
		UpstreamModel: in.UpstreamModel,
	}
	usage, instance, version, err := a.fetchUsage(ctx, filters)
	if err != nil {
		return UsageReportOut{}, err
	}
	format := in.Format
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "markdown" && format != "csv" {
		return UsageReportOut{}, toolErr("INVALID_PARAMETER", "format must be json, markdown or csv")
	}
	requested := analytics.Interval{FromMS: in.FromMS, ToMS: in.ToMS}
	echoed := analytics.Interval{FromMS: usage.FromMS, ToMS: usage.ToMS}
	report := analytics.Report{
		Instance:          instance,
		GeneratedAt:       time.Now().UTC(),
		Interval:          echoed,
		RequestedInterval: &requested,
		DisplayTZ:         in.DisplayTZ,
		UpstreamVer:       version,
		Usage:             usage,
		Warnings:          analytics.HealthNotes(usage),
		Distributions:     analytics.DescribeDistributions(usage.Distributions),
		Notes:             []string{"cost is an estimate from the price table, not a provider invoice; for subscription groups it is a reference value of consumed quota, not money charged", "top-5 distributions include an Other aggregate", "display_timezone is an informational label; every timestamp in this report is UTC"},
	}
	if note := intervalTruthNote(requested, echoed); note != "" {
		report.Warnings = append(report.Warnings, note)
	}
	report.Filters = map[string]string{}
	if in.GroupID != nil {
		report.Filters["group_id"] = itoa64(int64(*in.GroupID))
	}
	if in.AccessKeyID != nil {
		report.Filters["access_key_id"] = itoa64(int64(*in.AccessKeyID))
	}
	if in.ChannelID != "" {
		report.Filters["channel_id"] = in.ChannelID
	}
	if in.CredentialID != nil {
		report.Filters["credential_id"] = itoa64(int64(*in.CredentialID))
	}
	if in.UpstreamModel != "" {
		report.Filters["upstream_model"] = in.UpstreamModel
	}

	out := UsageReportOut{InstanceID: instance, Format: format, Report: &report}
	payload, contentType, ext, err := renderReport(report, format)
	if err != nil {
		return UsageReportOut{}, toolErr("REPORT_RENDER_FAILED", "%s", err.Error())
	}
	out.ReportText = string(payload)
	persist := true
	if in.Persist != nil {
		persist = *in.Persist
	}
	if !persist {
		return out, nil
	}
	if a.Artifacts == nil {
		out.Warnings = append(out.Warnings, "no artifact root configured: report returned inline only")
		return out, nil
	}
	meta, err := a.Artifacts.PutText(artifacts.KindReport, contentType, payload, artifacts.Meta{
		Operation: "gptload_usage_report", Instance: instance, Source: "usage report",
		Redacted: true, Note: "usage report " + ext,
	})
	if err != nil {
		out.ArtifactError = "ARTIFACT_WRITE_FAILED"
		out.Warnings = append(out.Warnings, "the report was rendered but not persisted: "+err.Error()+
			". report_text and report are returned inline, and no artifact exists for this call")
		return out, nil
	}
	out.Artifact = &meta
	return out, nil
}

// RouteInspect is the documented rc.67 route/inspect request. rc.67 rejects a
// zero access_key_id with VALIDATION_FAILED, so the key is required here too.
type RouteInspectIn struct {
	InstanceID    string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Protocol      string `json:"protocol" jsonschema:"protocol, e.g. openai-completions, anthropic, gemini"`
	ExternalModel string `json:"external_model" jsonschema:"model name the client asks for"`
	AccessKeyID   uint64 `json:"access_key_id" jsonschema:"required; rc.67 rejects route inspection with a zero or missing access_key_id. Use gptload_access_keys_list to find the id"`
}

type RouteGroup struct {
	Priority                  int     `json:"priority"`
	GroupID                   uint64  `json:"group_id"`
	GroupName                 string  `json:"group_name"`
	ChannelID                 string  `json:"channel_id"`
	RouteMode                 string  `json:"route_mode"`
	RouteRequirementSatisfied bool    `json:"route_requirement_satisfied"`
	UpstreamModel             *string `json:"upstream_model,omitempty"`
	WeightManual              *int    `json:"weight_manual,omitempty"`
	Included                  bool    `json:"included"`
	Routable                  bool    `json:"routable"`
	ReasonCode                string  `json:"reason_code,omitempty"`
	Credentials               []any   `json:"credentials,omitempty"`
}

type RouteInspectOut struct {
	InstanceID       string       `json:"instance_id"`
	ObservedAt       string       `json:"observed_at"`
	ObservedAtMS     int64        `json:"observed_at_ms"`
	SnapshotRevision uint64       `json:"snapshot_revision"`
	RouteStrategy    string       `json:"route_strategy"`
	Protocol         string       `json:"protocol"`
	Operation        string       `json:"operation"`
	RouteRequirement string       `json:"route_requirement"`
	ExternalModel    string       `json:"external_model"`
	AccessKey        any          `json:"access_key,omitempty"`
	Routable         bool         `json:"routable"`
	ReasonCode       string       `json:"reason_code,omitempty"`
	Groups           []RouteGroup `json:"groups,omitempty"`
	Stale            bool         `json:"stale"`
	Notes            []string     `json:"notes"`
}

func (a *API) routeInspect(ctx context.Context, in RouteInspectIn) (RouteInspectOut, error) {
	if err := requireNonEmpty("protocol", in.Protocol); err != nil {
		return RouteInspectOut{}, err
	}
	if err := requireNonEmpty("external_model", in.ExternalModel); err != nil {
		return RouteInspectOut{}, err
	}
	if in.AccessKeyID == 0 {
		return RouteInspectOut{}, toolErr("INVALID_PARAMETER",
			"access_key_id is required: rc.67 rejects route inspection with a zero access key id")
	}
	body := map[string]any{"protocol": in.Protocol, "external_model": in.ExternalModel, "access_key_id": in.AccessKeyID}
	env, err := a.invokeEnvelope(ctx, in.InstanceID, "control.route.inspect", nil, body, "")
	if err != nil {
		return RouteInspectOut{}, err
	}
	var raw struct {
		ObservedAtMS     int64        `json:"observed_at_ms"`
		SnapshotRevision uint64       `json:"snapshot_revision"`
		RouteStrategy    string       `json:"route_strategy"`
		Protocol         string       `json:"protocol"`
		Operation        string       `json:"operation"`
		RouteRequirement string       `json:"route_requirement"`
		ExternalModel    *string      `json:"external_model"`
		AccessKey        any          `json:"access_key"`
		Routable         bool         `json:"routable"`
		ReasonCode       string       `json:"reason_code"`
		Groups           []RouteGroup `json:"groups"`
	}
	if err := json.Unmarshal(env.RawData(), &raw); err != nil {
		return RouteInspectOut{}, toolErr("RESPONSE_SHAPE", "route/inspect does not match rc.67: %s", err.Error())
	}
	stale := time.Since(time.UnixMilli(raw.ObservedAtMS)) > 30*time.Second
	echoedModel := ""
	if raw.ExternalModel != nil {
		echoedModel = *raw.ExternalModel
	}
	out := RouteInspectOut{
		InstanceID: env.InstanceID, ObservedAt: env.ObservedAt, ObservedAtMS: raw.ObservedAtMS,
		SnapshotRevision: raw.SnapshotRevision, RouteStrategy: raw.RouteStrategy,
		Protocol: raw.Protocol, Operation: raw.Operation, RouteRequirement: raw.RouteRequirement,
		ExternalModel: echoedModel, AccessKey: raw.AccessKey, Routable: raw.Routable,
		ReasonCode: raw.ReasonCode, Groups: raw.Groups, Stale: stale,
		Notes: []string{
			"this explains the snapshot observed at observed_at_ms; it is not a simulator and not a model request",
			"cooldown and weights are point-in-time: the next request may select differently",
		},
	}
	if raw.Protocol != "" && raw.Protocol != in.Protocol {
		out.Notes = append(out.Notes, fmt.Sprintf(
			"upstream echoed protocol %q for the requested %q; the snapshot describes the echoed operation, not the request this tool sent",
			raw.Protocol, in.Protocol))
	}
	if raw.ExternalModel != nil && *raw.ExternalModel != in.ExternalModel {
		out.Notes = append(out.Notes, fmt.Sprintf(
			"upstream echoed external_model %q for the requested %q; the snapshot describes the echoed model",
			*raw.ExternalModel, in.ExternalModel))
	}
	if stale {
		out.Notes = append(out.Notes, fmt.Sprintf("snapshot is older than 30s (observed_at_ms=%d); re-read before acting", raw.ObservedAtMS))
	}
	return out, nil
}

type RouteMatrixIn struct {
	InstanceID   string   `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Protocol     string   `json:"protocol" jsonschema:"protocol applied to every model"`
	Models       []string `json:"models" jsonschema:"models to inspect, at most limits.max_probe_per_call"`
	AccessKeyIDs []uint64 `json:"access_key_ids" jsonschema:"required; one or more access key ids, because rc.67 route inspection needs a nonzero access_key_id; the matrix is models x keys"`
}

type RouteMatrixOut struct {
	InstanceID    string            `json:"instance_id"`
	Protocol      string            `json:"protocol"`
	Rows          []RouteInspectOut `json:"rows"`
	Revisions     []uint64          `json:"snapshot_revisions"`
	RequestedRows int               `json:"requested_rows"`
	CompletedRows int               `json:"completed_rows"`
	FailedRows    int               `json:"failed_rows"`
	Complete      bool              `json:"complete"`
	Warnings      []string          `json:"warnings"`
}

func (a *API) routeMatrix(ctx context.Context, in RouteMatrixIn) (RouteMatrixOut, error) {
	if in.Models == nil {
		return RouteMatrixOut{}, toolErr("INVALID_PARAMETER", "models is required")
	}
	if len(in.AccessKeyIDs) == 0 {
		return RouteMatrixOut{}, toolErr("INVALID_PARAMETER",
			"access_key_ids is required: rc.67 route inspection needs a nonzero access_key_id for every row")
	}
	limit := a.Config.Limits.MaxProbePerCall
	if limit <= 0 {
		limit = 10
	}
	combos := len(in.Models) * len(in.AccessKeyIDs)
	if combos > limit {
		return RouteMatrixOut{}, toolErr("LIMIT_EXCEEDED", "route matrix would call %d combinations; limit is %d", combos, limit)
	}
	out := RouteMatrixOut{InstanceID: in.InstanceID, Protocol: in.Protocol, RequestedRows: combos}
	seen := map[uint64]bool{}
	for _, model := range in.Models {
		for _, key := range in.AccessKeyIDs {
			req := RouteInspectIn{InstanceID: in.InstanceID, Protocol: in.Protocol, ExternalModel: model, AccessKeyID: key}
			row, err := a.routeInspect(ctx, req)
			if err != nil {
				out.Warnings = append(out.Warnings, model+" / key "+itoa64(int64(key))+": "+AsToolError(err).Code)
				continue
			}
			out.Rows = append(out.Rows, row)
			if !seen[row.SnapshotRevision] {
				seen[row.SnapshotRevision] = true
				out.Revisions = append(out.Revisions, row.SnapshotRevision)
			}
		}
	}
	if len(out.Revisions) > 1 {
		out.Warnings = append(out.Warnings, "rows came from more than one snapshot revision: the configuration changed during the matrix")
	}
	out.CompletedRows = len(out.Rows)
	out.FailedRows = out.RequestedRows - out.CompletedRows
	out.Complete = out.FailedRows == 0
	if !out.Complete {
		out.Warnings = append(out.Warnings, fmt.Sprintf(
			"%d of %d requested model/key rows failed and are absent from rows; this matrix is incomplete",
			out.FailedRows, out.RequestedRows))
	}
	return out, nil
}

type ImpactIn struct {
	InstanceID   string   `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	Protocol     string   `json:"protocol" jsonschema:"protocol for the route check"`
	Models       []string `json:"models" jsonschema:"models whose routeability should be checked"`
	GroupIDs     []uint64 `json:"group_ids,omitempty" jsonschema:"groups that a planned change would affect"`
	AccessKeyIDs []uint64 `json:"access_key_ids,omitempty" jsonschema:"access keys to inspect; required when models is set because rc.67 route inspection needs a nonzero access_key_id"`
}

type ImpactOut struct {
	InstanceID string            `json:"instance_id"`
	Checks     []RouteInspectOut `json:"route_checks"`
	Facts      []Fact            `json:"facts"`
	Warnings   []string          `json:"warnings"`
}

func (a *API) changeImpact(ctx context.Context, in ImpactIn) (ImpactOut, error) {
	out := ImpactOut{InstanceID: in.InstanceID}
	if len(in.Models) == 0 {
		out.Facts = append(out.Facts, Fact{Source: "change_impact",
			Fact: "no models supplied; route checks were skipped, so this call says nothing about model routability"})
		if len(in.AccessKeyIDs) > 0 {
			out.Warnings = append(out.Warnings,
				"access_key_ids were supplied without models; no route check ran. Pass models to inspect their routes")
		}
	} else {
		matrix, err := a.routeMatrix(ctx, RouteMatrixIn{
			InstanceID: in.InstanceID, Protocol: in.Protocol, Models: in.Models, AccessKeyIDs: in.AccessKeyIDs,
		})
		if err != nil {
			return out, err
		}
		out.Checks = matrix.Rows
		out.Warnings = append(out.Warnings, matrix.Warnings...)
	}
	for _, groupID := range in.GroupIDs {
		env, err := a.groupGet(ctx, GroupIn{InstanceID: in.InstanceID, GroupID: groupID})
		if err != nil {
			out.Warnings = append(out.Warnings, "group "+itoa64(int64(groupID))+": "+AsToolError(err).Code)
			continue
		}
		var summary struct {
			Name    string `json:"name"`
			Enabled bool   `json:"enabled"`
		}
		_ = json.Unmarshal(env.RawData(), &summary)
		out.Facts = append(out.Facts, Fact{Source: "groups.get", Fact: fmt.Sprintf("group %d %q enabled=%t", groupID, summary.Name, summary.Enabled)})
	}
	out.Warnings = append(out.Warnings,
		"static analysis: this compares references in the current snapshot and does not replay the scheduler for an unapplied diff",
		"a change that keeps the same references can still change routing through weights, cooldowns and health")
	return out, nil
}

func RegisterReports(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_usage_summary", Title: "Usage summary",
		Description: "Typed /api/usage summary with exact nano-USD strings, completeness flags and the honest top-5+Other distribution reading.",
		Annotations: readOnly(),
	}, a.usageSummary)
	add(s, &mcp.Tool{
		Name: "gptload_usage_compare", Title: "Compare usage periods",
		Description: "Deterministic period-over-period comparison of two equal windows with exact integer cost math.",
		Annotations: readOnly(),
	}, a.usageCompare)
	add(s, &mcp.Tool{
		Name: "gptload_usage_report", Title: "Export a usage report",
		Description: "Render a JSON/Markdown/CSV usage report with data-quality notes. The rendered document is returned in report_text for every format and persist setting, and stored as a redacted artifact when an artifact root exists.",
		Annotations: mutating(false, false),
	}, a.usageReport)
	add(s, &mcp.Tool{
		Name: "gptload_route_inspect", Title: "Inspect a route",
		Description: "Explain the current routing decision for (protocol, model, access key) with snapshot revision and reason codes.",
		Annotations: readOnly(),
	}, a.routeInspect)
	add(s, &mcp.Tool{
		Name: "gptload_route_matrix", Title: "Route matrix",
		Description: "Bounded matrix of route inspections across models and access keys; warns when snapshot revisions differ.",
		Annotations: readOnly(),
	}, a.routeMatrix)
	add(s, &mcp.Tool{
		Name: "gptload_change_impact", Title: "Static change impact",
		Description: "Check routeability and group state for a planned change. Static analysis, not a scheduler simulation.",
		Annotations: readOnly(),
	}, a.changeImpact)
	return []string{
		"gptload_usage_summary", "gptload_usage_compare", "gptload_usage_report",
		"gptload_route_inspect", "gptload_route_matrix", "gptload_change_impact",
	}
}

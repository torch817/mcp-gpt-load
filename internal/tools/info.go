package tools

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/compat"
	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/contracts"
	"github.com/torch817/mcp-gpt-load/internal/instances"
	"github.com/torch817/mcp-gpt-load/internal/journal"
	"github.com/torch817/mcp-gpt-load/internal/policy"
)

type InstanceReport struct {
	InstanceID      string               `json:"instance_id"`
	BaseURLHost     string               `json:"base_url_host"`
	UpstreamVersion string               `json:"upstream_version,omitempty"`
	VersionStatus   string               `json:"version_status"`
	Principal       string               `json:"principal,omitempty"`
	Capabilities    policy.CapabilitySet `json:"capabilities"`
	Warnings        []string             `json:"warnings,omitempty"`
}

type ServerInfoOut struct {
	ServerName    string           `json:"server_name"`
	ServerVersion string           `json:"server_version"`
	Protocol      string           `json:"mcp_protocol"`
	Release       string           `json:"verified_gptload_release"`
	RouteCount    int              `json:"registered_routes"`
	ToolCount     int              `json:"tool_count"`
	Role          string           `json:"role"`
	UptimeSeconds int64            `json:"uptime_seconds"`
	Instances     []InstanceReport `json:"instances"`
	NotSupported  []string         `json:"not_supported"`
}

func (a *API) instanceReports(ctx context.Context) []InstanceReport {
	var out []InstanceReport
	for _, inst := range a.Instances.All() {
		rep := InstanceReport{InstanceID: inst.ID, BaseURLHost: hostOf(inst.BaseURL)}
		version, status, verr := a.Instances.Version(ctx, inst)
		rep.UpstreamVersion = version
		rep.VersionStatus = string(status)
		if verr != "" {
			rep.Warnings = append(rep.Warnings, "version probe: "+verr)
		}
		if session, err := a.Instances.Session(ctx, inst); err == nil {
			rep.Principal = session.PrincipalType
			if session.PrincipalType != "" && session.PrincipalType != "admin" {
				rep.Warnings = append(rep.Warnings, "upstream principal is "+session.PrincipalType+": only the documented GET allowlist is available, mutations will be refused by upstream")
			}
		} else if te := AsToolError(err); te != nil {
			rep.Warnings = append(rep.Warnings, "auth/session: "+te.Code+": "+te.Message)
		}
		caps := a.Policy.Capabilities(status)
		if rep.Principal != "" && rep.Principal != "admin" {
			caps.Write, caps.Destruct, caps.Probe, caps.Secrets = false, false, false, false
		}
		rep.Capabilities = caps
		out = append(out, rep)
	}
	return out
}

func (a *API) serverInfo(ctx context.Context, in InstanceIn) (ServerInfoOut, error) {
	_ = in
	return ServerInfoOut{
		ServerName:    a.Config.ServerName,
		ServerVersion: a.Version,
		Protocol:      "2025-11-25",
		Release:       compat.Release,
		RouteCount:    compat.Count(),
		ToolCount:     len(contracts.Tools()),
		Role:          string(a.Policy.Role()),
		UptimeSeconds: int64(time.Since(a.StartedAt).Seconds()),
		Instances:     a.instanceReports(ctx),
		NotSupported: []string{
			"channel create/delete (only GET /api/channels exists in rc.67)",
			"generic task API",
			"database restore or transaction across resources",
			"atomic cross-resource rollback",
			"remote human approval channel (local CLI approval only)",
			"DELETE /api/proxies/:id (deletion is a batch action)",
		},
	}, nil
}

type CapabilitiesOut struct {
	Release      string               `json:"verified_gptload_release"`
	Role         string               `json:"role"`
	Capabilities policy.CapabilitySet `json:"capabilities"`
	Instances    []InstanceReport     `json:"instances"`
	Limits       map[string]int64     `json:"limits"`
	ApprovalMode string               `json:"approval_mode"`
	ToolFamilies map[string]int       `json:"tools_by_effect"`
	Unsupported  []string             `json:"unsupported"`
}

func (a *API) capabilities(ctx context.Context, in InstanceIn) (CapabilitiesOut, error) {
	_ = in
	byEffect := map[string]int{}
	for _, op := range compat.All() {
		if op.Internal != "" && op.Retired {
			continue
		}
		byEffect[string(op.Effect)]++
	}
	approval := "local-cli-approval"
	if a.Policy.AllowUnapprovedApply() {
		approval = "delegated-by-config"
	}
	caps := a.Policy.Capabilities(compat.VersionSupported)
	return CapabilitiesOut{
		Release:      compat.Release,
		Role:         string(a.Policy.Role()),
		Capabilities: caps,
		Instances:    a.instanceReports(ctx),
		Limits:       a.effectiveLimits(),
		ApprovalMode: approval,
		ToolFamilies: byEffect,
		Unsupported: []string{
			"full leaderboard over all entities (upstream returns top-5 plus an Other aggregate)",
			"latency percentiles (not exposed by /api/usage)",
			"future-route simulation (route/inspect explains the current snapshot only)",
			"secret artifacts through MCP resources/read (CLI only)",
		},
	}, nil
}

// effectiveLimits is the configured request bounds plus the journal bounds the
// server enforces on its own state.
func (a *API) effectiveLimits() map[string]int64 {
	out := map[string]int64{
		"max_page_size":      int64(a.Config.Limits.MaxPageSize),
		"max_batch":          int64(a.Config.Limits.MaxBatch),
		"max_rows":           int64(a.Config.Limits.MaxRows),
		"max_response_bytes": int64(a.Config.Limits.MaxResponseBytes),
		"max_duration_ms":    int64(a.Config.Limits.MaxDurationMS),
		"request_timeout_ms": int64(a.Config.Limits.RequestTimeoutMS),
	}
	if a.Journal != nil {
		for k, v := range a.Journal.Limits() {
			out[k] = v
		}
	}
	return out
}

func (a *API) journalLimit(key string) int64 {
	if a.Journal == nil {
		return 0
	}
	return a.Journal.Limits()[key]
}

type ConnectionCheckOut struct {
	Instances []ConnectionReport `json:"instances"`
}

type ConnectionReport struct {
	InstanceID    string `json:"instance_id"`
	ProcessHealth string `json:"process_health"`
	ProcessDetail string `json:"process_detail,omitempty"`
	AuthOK        bool   `json:"auth_ok"`
	Principal     string `json:"principal,omitempty"`
	AuthError     string `json:"auth_error,omitempty"`
	Version       string `json:"version,omitempty"`
	VersionStatus string `json:"version_status"`
	ControlHealth string `json:"control_health,omitempty"`
	Diagnosis     string `json:"diagnosis"`
}

func (a *API) connectionCheck(ctx context.Context, in InstanceIn) (ConnectionCheckOut, error) {
	var out ConnectionCheckOut
	for _, inst := range a.Instances.All() {
		if in.InstanceID != "" && in.InstanceID != inst.ID {
			continue
		}
		rep := ConnectionReport{InstanceID: inst.ID}
		if !inst.Ready() {
			rep.ProcessHealth = "not_configured"
			rep.ProcessDetail = inst.LoadErr
			rep.AuthError = "CONFIG_ERROR"
			rep.VersionStatus = "missing"
			rep.Diagnosis = "instance credentials are not configured: " + inst.LoadErr
			out.Instances = append(out.Instances, rep)
			continue
		}
		if health, err := inst.Client.ProcessHealth(ctx); err == nil {
			rep.ProcessHealth = "ok"
			if v, ok := health["status"]; ok {
				var s string
				_ = json.Unmarshal(v, &s)
				rep.ProcessDetail = "status=" + s
			}
		} else {
			rep.ProcessHealth = "unreachable"
			rep.ProcessDetail = AsToolError(err).Code
		}
		if session, err := a.Instances.Session(ctx, inst); err == nil {
			rep.AuthOK = session.Authenticated
			rep.Principal = session.PrincipalType
		} else {
			rep.AuthError = AsToolError(err).Code
		}
		version, status, _ := a.Instances.Version(ctx, inst)
		rep.Version = version
		rep.VersionStatus = string(status)
		if h, err := a.read(ctx, inst.ID, "control.health", nil, nil); err == nil {
			var health struct {
				Version    string `json:"version"`
				RequestLog *struct {
					DroppedTotal      uint64 `json:"dropped_total"`
					WriteFailureTotal uint64 `json:"write_failure_total"`
				} `json:"request_log"`
			}
			if json.Unmarshal(h.RawData(), &health) != nil || health.RequestLog == nil {
				// A success envelope without the documented counters does not
				// prove zero loss; say the state is unknown instead of "ok".
				rep.ControlHealth = "unknown"
			} else {
				rep.ControlHealth = "ok"
				if health.RequestLog.DroppedTotal > 0 || health.RequestLog.WriteFailureTotal > 0 {
					rep.ControlHealth = "degraded"
				}
			}
		}
		switch {
		case rep.ProcessHealth != "ok":
			rep.Diagnosis = "process unreachable: check base_url, network and that GPT Load is running"
		case !rep.AuthOK:
			rep.Diagnosis = "process is up but authentication failed: check the configured AUTH_KEY (no retry, lockout is possible)"
		case rep.VersionStatus != string(compat.VersionSupported):
			rep.Diagnosis = "authenticated, but the version is not the verified release; reads are allowed and writes are blocked"
		default:
			rep.Diagnosis = "authenticated against the verified release"
		}
		out.Instances = append(out.Instances, rep)
	}
	if len(out.Instances) == 0 {
		return out, toolErr("INSTANCE_NOT_FOUND", "no instance matched instance_id %q", in.InstanceID)
	}
	return out, nil
}

type HealthOut struct {
	Instance       string `json:"instance_id"`
	ObservedAt     string `json:"observed_at"`
	Process        any    `json:"process_health,omitempty"`
	ProcessError   string `json:"process_error,omitempty"`
	Control        any    `json:"control_health,omitempty"`
	ControlError   string `json:"control_error,omitempty"`
	Interpretation string `json:"interpretation"`
}

func (a *API) health(ctx context.Context, in InstanceIn) (HealthOut, error) {
	inst, err := a.Instances.Resolve(in.InstanceID)
	if err != nil {
		return HealthOut{}, toolErr("INSTANCE_NOT_FOUND", "%s", err.Error())
	}
	out := HealthOut{Instance: inst.ID, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if !inst.Ready() {
		out.ProcessError = "CONFIG_ERROR"
		out.ControlError = "CONFIG_ERROR"
		out.Interpretation = "instance credentials are not configured: " + inst.LoadErr
		return out, nil
	}
	if h, perr := inst.Client.ProcessHealth(ctx); perr == nil {
		out.Process = mustJSON(h)
	} else {
		out.ProcessError = AsToolError(perr).Code
	}
	if h, cerr := a.read(ctx, inst.ID, "control.health", nil, nil); cerr == nil {
		out.Control = h.Data
	} else {
		out.ControlError = AsToolError(cerr).Code
	}
	switch {
	case out.ProcessError != "":
		out.Interpretation = "process health is unavailable: treat the instance as down until proven otherwise"
	case out.ControlError != "":
		out.Interpretation = "process is alive but authenticated runtime health failed: control plane or data layer is unhealthy"
	default:
		out.Interpretation = "process and control health both answered; read request_log counters for telemetry loss"
	}
	return out, nil
}

type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok|warn|fail|skipped
	Detail string `json:"detail"`
}

type DoctorOut struct {
	Checks  []Check `json:"checks"`
	Verdict string  `json:"verdict"`
}

func (a *API) doctor(ctx context.Context, in InstanceIn) (DoctorOut, error) {
	var out DoctorOut
	report := func(name, status, detail string) {
		out.Checks = append(out.Checks, Check{Name: name, Status: status, Detail: detail})
	}
	report("config.instances", "ok", itoa(len(a.Config.Instances))+" configured")
	report("policy.role", "ok", string(a.Policy.Role()))
	if a.Config.Artifacts.Root == "" {
		report("artifacts.root", "warn", "no artifact root: secret operations will be refused")
	} else if info, err := os.Stat(a.Config.Artifacts.Root); err != nil {
		report("artifacts.root", "fail", "artifact root is not accessible")
	} else if info.Mode().Perm()&0o077 != 0 {
		report("artifacts.root", "warn", "artifact root is group/world accessible")
	} else {
		report("artifacts.root", "ok", "owner-only directory present")
	}
	if a.Journal == nil {
		report("journal", "warn", "no journal: change sets cannot be resumed or reconciled")
	} else {
		report("journal", "ok", a.Journal.Dir())
	}
	for _, inst := range a.Instances.All() {
		if in.InstanceID != "" && in.InstanceID != inst.ID {
			continue
		}
		prefix := "instance[" + inst.ID + "]."
		if !inst.Ready() {
			report(prefix+"config", "fail", inst.LoadErr)
			continue
		}
		if _, err := inst.Client.ProcessHealth(ctx); err != nil {
			report(prefix+"process", "fail", AsToolError(err).Code)
		} else {
			report(prefix+"process", "ok", "GET /health answered")
		}
		if session, err := a.Instances.Session(ctx, inst); err != nil {
			report(prefix+"auth", "fail", AsToolError(err).Code)
		} else {
			report(prefix+"auth", "ok", "principal="+session.PrincipalType)
		}
		version, status, verr := a.Instances.Version(ctx, inst)
		switch status {
		case compat.VersionSupported:
			report(prefix+"version", "ok", version)
		case compat.VersionMissing:
			report(prefix+"version", "warn", "version could not be read: "+verr)
		default:
			report(prefix+"version", "warn", version+" is not the verified release; writes are blocked")
		}
		if env, err := a.read(ctx, inst.ID, "control.health", nil, nil); err != nil {
			report(prefix+"control_health", "fail", AsToolError(err).Code)
		} else {
			var h struct {
				RequestLog *struct {
					DroppedTotal      uint64 `json:"dropped_total"`
					WriteFailureTotal uint64 `json:"write_failure_total"`
				} `json:"request_log"`
			}
			if json.Unmarshal(env.RawData(), &h) != nil || h.RequestLog == nil {
				report(prefix+"telemetry", "warn", "control health carried no request_log counters; telemetry loss is unknown, not zero")
			} else if h.RequestLog.DroppedTotal > 0 || h.RequestLog.WriteFailureTotal > 0 {
				report(prefix+"telemetry", "warn", "request log dropped or failed writes are non-zero; analytics totals are lower bounds")
			} else {
				report(prefix+"telemetry", "ok", "no dropped/failed request-log writes reported")
			}
		}
	}
	fails, warns := 0, 0
	for _, c := range out.Checks {
		switch c.Status {
		case "fail":
			fails++
		case "warn":
			warns++
		}
	}
	switch {
	case fails > 0:
		out.Verdict = "not usable: fix failed checks; this doctor never restarts, updates or discovers"
	case warns > 0:
		out.Verdict = "usable with warnings"
	default:
		out.Verdict = "configured instance answers all local checks"
	}
	return out, nil
}

type PolicyStatusOut struct {
	Role            string               `json:"role"`
	ApprovalMode    string               `json:"approval_mode"`
	AllowUnapproved bool                 `json:"allow_unapproved_apply"`
	Limits          map[string]int64     `json:"limits"`
	ArtifactRoot    string               `json:"artifact_root_configured"`
	JournalDir      string               `json:"journal_dir,omitempty"`
	Capabilities    policy.CapabilitySet `json:"capabilities_for_verified_release"`
	Notes           []string             `json:"notes"`
}

func (a *API) policyStatus(ctx context.Context, in InstanceIn) (PolicyStatusOut, error) {
	_ = ctx
	_ = in
	approval := "local-cli"
	if a.Policy.AllowUnapprovedApply() {
		approval = "delegated-by-config"
	}
	out := PolicyStatusOut{
		Role:            string(a.Policy.Role()),
		ApprovalMode:    approval,
		AllowUnapproved: a.Policy.AllowUnapprovedApply(),
		Limits: map[string]int64{
			"max_page_size":      int64(a.Config.Limits.MaxPageSize),
			"max_batch":          int64(a.Config.Limits.MaxBatch),
			"max_rows":           int64(a.Config.Limits.MaxRows),
			"max_probe_per_call": int64(a.Config.Limits.MaxProbePerCall),
			"max_duration_ms":    int64(a.Config.Limits.MaxDurationMS),
			"max_plan_bytes":     a.journalLimit("max_plan_bytes"),
			"max_plans":          a.journalLimit("max_plans"),
		},
		ArtifactRoot: boolWord(a.Config.Artifacts.Root != ""),
		Capabilities: a.Policy.Capabilities(compat.VersionSupported),
	}
	if a.Journal != nil {
		out.JournalDir = a.Journal.Dir()
	}
	out.Notes = []string{
		"roles here are enforced by the MCP server, not by GPT Load: upstream sees one shared AUTH_KEY and cannot attribute actions to an MCP actor",
		"stdio identity is the OS account and config; no tool accepts an actor id",
		"secret artifacts are readable only by the local CLI, never through MCP resources",
	}
	return out, nil
}

type AuditLogIn struct {
	PlanID string `json:"plan_id,omitempty" jsonschema:"optional plan id filter"`
	Limit  int    `json:"limit,omitempty" jsonschema:"most recent entries, default 50, max 500"`
}

type AuditLogOut struct {
	Entries   []journalEntryView `json:"entries"`
	Note      string             `json:"note"`
	Available int                `json:"available"`
	Truncated bool               `json:"truncated"`
	Omitted   int                `json:"omitted"`
}

type journalEntryView struct {
	At             string            `json:"at"`
	PlanID         string            `json:"plan_id,omitempty"`
	StepIndex      int               `json:"step_index,omitempty"`
	MutationID     string            `json:"mutation_id,omitempty"`
	Instance       string            `json:"instance,omitempty"`
	Tool           string            `json:"tool,omitempty"`
	Operation      string            `json:"operation"`
	Status         string            `json:"status"`
	ErrorCode      string            `json:"error_code,omitempty"`
	Detail         string            `json:"detail,omitempty"`
	ResultHash     string            `json:"result_hash,omitempty"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
	MayHaveApplied bool              `json:"may_have_applied,omitempty"`
	Target         map[string]string `json:"target,omitempty"`
	ArtifactID     string            `json:"artifact_id,omitempty"`
}

func journalEntryViewFrom(e journal.Entry) journalEntryView {
	return journalEntryView{
		At: e.At.Format(time.RFC3339), PlanID: e.PlanID, StepIndex: e.StepIndex,
		MutationID: e.MutationID, Instance: e.Instance, Tool: e.Tool,
		Operation: e.Operation, Status: string(e.Status), ErrorCode: e.ErrorCode,
		Detail: e.Detail, ResultHash: e.ResultHash, IdempotencyKey: e.IdempotencyKey,
		MayHaveApplied: e.MayHaveApplied, Target: e.Target, ArtifactID: e.ArtifactID,
	}
}

func (a *API) auditLog(ctx context.Context, in AuditLogIn) (AuditLogOut, error) {
	_ = ctx
	if a.Journal == nil {
		return AuditLogOut{}, toolErr("JOURNAL_DISABLED", "no journal is configured")
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	entries, available, err := a.Journal.EntriesWithTotal(in.PlanID, limit)
	if err != nil {
		return AuditLogOut{}, toolErr("JOURNAL_READ_FAILED", "%s", err.Error())
	}
	out := AuditLogOut{Note: "this is the MCP journal of its own mutation attempts, not the GPT Load audit log",
		Available: available, Omitted: available - len(entries), Truncated: available > len(entries)}
	if in.Limit > 500 {
		out.Note += "; limit was capped at 500"
	}
	for _, e := range entries {
		out.Entries = append(out.Entries, journalEntryViewFrom(e))
	}
	return out, nil
}

type CollectionHealthIn struct {
	InstanceID string `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	FromMS     int64  `json:"from_ms,omitempty" jsonschema:"optional usage window start for collection health"`
	ToMS       int64  `json:"to_ms,omitempty" jsonschema:"optional usage window end"`
}

func (a *API) collectionHealth(ctx context.Context, in CollectionHealthIn) (Envelope, error) {
	env, err := a.read(ctx, in.InstanceID, "control.health", nil, nil)
	if err != nil {
		return Envelope{}, err
	}
	out := map[string]any{"control_health": env.RawData()}
	quality := []string{"dropped/write-failure counters are cumulative for the process lifetime; non-zero means analytics undercount"}
	applied := false
	if in.FromMS > 0 || in.ToMS > 0 {
		out["requested_window"] = map[string]any{"from_ms": in.FromMS, "to_ms": in.ToMS}
	}
	switch {
	case in.FromMS <= 0 && in.ToMS <= 0:
		quality = append(quality, "no usage window was requested; only control-process counters were read")
	case in.FromMS <= 0 || in.ToMS <= 0:
		quality = append(quality, "from_ms and to_ms must be supplied together; no usage window was read, so collection health is not scoped to the requested interval")
	case in.ToMS <= in.FromMS:
		quality = append(quality, "to_ms must be greater than from_ms; no usage window was read")
	default:
		applied = true
		usageEnv, uerr := a.read(ctx, in.InstanceID, "control.usage", nil, toValues(map[string]string{
			"from_ms": itoa64(in.FromMS), "to_ms": itoa64(in.ToMS),
		}))
		if uerr != nil {
			out["usage_error"] = AsToolError(uerr).Code
			quality = append(quality, "the usage collection-health read failed, so telemetry loss for this window is unknown, not zero")
		} else {
			var u struct {
				CollectionHealth json.RawMessage `json:"collection_health"`
			}
			_ = json.Unmarshal(usageEnv.RawData(), &u)
			if len(u.CollectionHealth) == 0 || string(u.CollectionHealth) == "null" {
				out["usage_collection_health_missing"] = true
				quality = append(quality, "the upstream usage response omitted collection_health; dropped-record and failed-write counts for this window are missing, so analytics undercount cannot be assessed")
			} else {
				out["usage_collection_health"] = u.CollectionHealth
			}
		}
	}
	out["window_applied"] = applied
	env.SetData(mustJSON(out))
	env.Provenance = "native_api+composed"
	env.Completeness = &Completeness{Scope: "telemetry", Partial: true, DataQuality: quality}
	return *env, nil
}

func (a *API) homeDashboard(ctx context.Context, in InstanceIn) (Envelope, error) {
	env, err := a.read(ctx, in.InstanceID, "control.home", nil, nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Completeness = &Completeness{Scope: "home", Partial: true,
		DataQuality: []string{"access_keys lists active keys only (upstream filters status=active); use gptload_access_keys_list for the full paginated inventory"}}
	return *env, nil
}

func (a *API) homeStatistics(ctx context.Context, in InstanceIn) (Envelope, error) {
	env, err := a.read(ctx, in.InstanceID, "control.home.statistics", nil, nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Completeness = &Completeness{Scope: "home_statistics", Partial: true,
		DataQuality: []string{
			"rankings are the upstream top-5 with no total or Other bucket; they are not a complete leaderboard",
			"range is the upstream default 24h; use gptload_usage_summary with an explicit window for exact totals",
		}}
	return *env, nil
}

func (a *API) systemInfo(ctx context.Context, in InstanceIn) (Envelope, error) {
	env, err := a.read(ctx, in.InstanceID, "control.system.info", nil, nil)
	if err != nil {
		return Envelope{}, err
	}
	return *env, nil
}

func (a *API) updateCheck(ctx context.Context, in InstanceIn) (Envelope, error) {
	env, err := a.read(ctx, in.InstanceID, "control.system.update", nil, nil)
	if err != nil {
		return Envelope{}, err
	}
	env.Warnings = append(env.Warnings, "update availability only: this server never downloads or installs an update")
	return *env, nil
}

func itoa(n int) string { return itoa64(int64(n)) }

// RunDoctor exposes the doctor checks to the CLI without going through MCP.
func (a *API) RunDoctor(ctx context.Context, instanceID string) (DoctorOut, error) {
	return a.doctor(ctx, InstanceIn{InstanceID: instanceID})
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func boolWord(v bool) string {
	if v {
		return "configured"
	}
	return "disabled"
}

var _ = config.RoleObserver
var _ = instances.Instance{}
var _ = sort.Strings

// RegisterInfo wires the self-description, health, diagnostics and policy tools.
func RegisterInfo(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_server_info", Title: "Server and instance info",
		Description: "Describe this MCP server, the verified GPT Load release, configured instances, their version status and capabilities, and what is not supported.",
		Annotations: readOnly(),
	}, a.serverInfo)
	add(s, &mcp.Tool{
		Name: "gptload_capabilities", Title: "Capabilities",
		Description: "Effective role, limits, approval mode and per-instance capability matrix. Unknown upstream versions disable writes, probes and secrets.",
		Annotations: readOnly(),
	}, a.capabilities)
	add(s, &mcp.Tool{
		Name: "gptload_connection_check", Title: "Connection check",
		Description: "Separate process reachability, authentication and version compatibility for each instance; distinguishes timeout from unsupported.",
		Annotations: readOnly(),
	}, a.connectionCheck)
	add(s, &mcp.Tool{
		Name: "gptload_health", Title: "Health",
		Description: "Process /health and authenticated /api/health side by side, with an interpretation of which layer is unhealthy.",
		Annotations: readOnly(),
	}, a.health)
	add(s, &mcp.Tool{
		Name: "gptload_doctor", Title: "Diagnose this installation",
		Description: "Check config, artifacts, journal, auth, version and telemetry counters. Never restarts, updates, runs discovery or touches the database.",
		Annotations: readOnly(),
	}, a.doctor)
	add(s, &mcp.Tool{
		Name: "gptload_policy_status", Title: "Policy status",
		Description: "Show the effective MCP role, limits, approval mode and the limits of that model (GPT Load sees one shared AUTH_KEY).",
		Annotations: readOnly(),
	}, a.policyStatus)
	add(s, &mcp.Tool{
		Name: "gptload_audit_log", Title: "MCP journal",
		Description: "Return this server's own journal of mutation attempts. It is not the GPT Load audit log.",
		Annotations: readOnly(),
	}, a.auditLog)
	add(s, &mcp.Tool{
		Name: "gptload_collection_health", Title: "Telemetry health",
		Description: "Runtime health plus usage collection health for a window: dropped records and failed writes mean analytics undercount.",
		Annotations: readOnly(),
	}, a.collectionHealth)
	add(s, &mcp.Tool{
		Name: "gptload_home_dashboard", Title: "Home dashboard",
		Description: "Return the authenticated /api/home dashboard payload. Its access_keys list is the active-only subset, not the full inventory: use gptload_access_keys_list for that, or gptload_home_statistics for top-5 rankings.",
		Annotations: readOnly(),
	}, a.homeDashboard)
	add(s, &mcp.Tool{
		Name: "gptload_home_statistics", Title: "Home statistics",
		Description: "Return /api/home/statistics: upstream top-5 rankings for the default 24h range, with no total or Other bucket. It is not a complete leaderboard; use gptload_usage_summary with an explicit window for exact totals, or gptload_home_dashboard for the dashboard payload.",
		Annotations: readOnly(),
	}, a.homeStatistics)
	add(s, &mcp.Tool{
		Name: "gptload_subscription_accounts", Title: "Subscription accounts (home widget)",
		Description: "Return the GPT Load home subscription widget: at most 4 accounts with activity in the last 24h, sanitized and explicitly marked incomplete. It is not the account inventory; use gptload_subscription_quota for the complete paginated inventory with quota windows and estimated reference cost.",
		Annotations: readOnly(),
	}, a.subscriptionAccounts)
	add(s, &mcp.Tool{
		Name: "gptload_system_info", Title: "System info",
		Description: "Return /api/system/info: version, deployment, database and secret sources (paths only, never values).",
		Annotations: readOnly(),
	}, a.systemInfo)
	add(s, &mcp.Tool{
		Name: "gptload_update_check", Title: "Check for updates",
		Description: "Check whether a newer GPT Load release exists. This server never downloads or installs it.",
		Annotations: readOnly(),
	}, a.updateCheck)
	return []string{
		"gptload_server_info", "gptload_capabilities", "gptload_connection_check", "gptload_health",
		"gptload_doctor", "gptload_policy_status", "gptload_audit_log", "gptload_collection_health",
		"gptload_home_dashboard", "gptload_home_statistics", "gptload_subscription_accounts",
		"gptload_system_info", "gptload_update_check",
	}
}

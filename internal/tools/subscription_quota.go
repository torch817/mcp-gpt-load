package tools

// Complete, read-only subscription quota inventory.
//
// The GPT Load home widget (/home/subscription-accounts) is a UI summary: at
// most four subscription accounts that had at least one successful upstream
// attempt in the last 24 hours, deduplicated by credential identity. It is not
// the account inventory. This file adds a bounded, paginated read that walks
// every subscription group and credential, reads the per-credential observation
// for quota windows, and reports the estimated reference cost that GPT Load
// derives from its price table.
//
// Invariants kept here:
//   - window identity comes from window_seconds, never from the upstream id
//     ("primary"/"secondary") or label_key, which can contradict the duration;
//   - an absent window/used/remaining value stays absent (null), never zero;
//   - a complete claim needs a clean read of every page and a count match;
//   - costs are per window and never summed across overlapping windows;
//   - the payload carries ids, masks and status only: no e-mail, proxy or
//     account payload.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/torch817/mcp-gpt-load/internal/analytics"
	"github.com/torch817/mcp-gpt-load/internal/compat"
)

const (
	homeSubscriptionViewLimit = 4
	homeSubscriptionWindowMS  = int64(24 * 60 * 60 * 1000)
	// maxQuotaGroups bounds one inventory call; the group collection is small
	// in practice and this keeps a pathological instance from fanning out.
	maxQuotaGroups = 200
	// defaultQuotaCredentials and maxQuotaCredentials bound the per-credential
	// detail reads that carry estimated reference cost.
	defaultQuotaCredentials = 200
	maxQuotaCredentials     = 500
)

// QuotaWindowUsageView is the observed usage inside one quota window. Tokens
// are token counts of that window, not a capacity claim.
type QuotaWindowUsageView struct {
	Source          string `json:"source,omitempty"`
	RequestCount    int64  `json:"request_count"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	TotalTokens     int64  `json:"total_tokens"`
	DataComplete    bool   `json:"data_complete"`
	UsageComplete   bool   `json:"usage_complete"`
	PricingComplete bool   `json:"pricing_complete"`
	WindowStartMS   int64  `json:"window_start_ms"`
	WindowEndMS     int64  `json:"window_end_ms"`
	LastUsedAtMS    *int64 `json:"last_used_at_ms,omitempty"`
}

// QuotaWindowView is one quota window with its duration as the identity.
type QuotaWindowView struct {
	WindowSeconds                 *int64                `json:"window_seconds"`
	WindowKind                    string                `json:"window_kind"`
	PeriodLabel                   string                `json:"period_label,omitempty"`
	Scope                         string                `json:"scope,omitempty"`
	SourceID                      string                `json:"source_id,omitempty"`
	Unit                          string                `json:"unit,omitempty"`
	ModelIDs                      []string              `json:"model_ids,omitempty"`
	Label                         string                `json:"label,omitempty"`
	UpstreamID                    string                `json:"upstream_id,omitempty"`
	UpstreamLabelKey              string                `json:"upstream_label_key,omitempty"`
	LabelConflictsWithSeconds     bool                  `json:"label_conflicts_with_seconds,omitempty"`
	UsedPercent                   *float64              `json:"used_percent"`
	RemainingPercent              *float64              `json:"remaining_percent"`
	UtilizationRatio              *float64              `json:"utilization_ratio"`
	State                         string                `json:"state,omitempty"`
	ResetAtMS                     *int64                `json:"reset_at_ms"`
	ResetInSeconds                *int64                `json:"reset_in_seconds,omitempty"`
	ObservedAtMS                  *int64                `json:"observed_at_ms"`
	ObservedAgeSeconds            *int64                `json:"observed_age_seconds,omitempty"`
	EstimatedReferenceCostNanoUSD *string               `json:"estimated_reference_cost_nano_usd"`
	Usage                         *QuotaWindowUsageView `json:"usage,omitempty"`
}

// windowKind names a window by its duration only.
func windowKind(seconds *int64) string {
	if seconds == nil || *seconds <= 0 {
		return "unknown"
	}
	switch *seconds {
	case 5 * 60 * 60:
		return "5h"
	case 7 * 24 * 60 * 60:
		return "7d"
	default:
		return "custom"
	}
}

// periodLabel renders a duration the way the upstream display label does.
func periodLabel(seconds *int64) string {
	if seconds == nil || *seconds <= 0 {
		return ""
	}
	const (
		minute = int64(60)
		hour   = 60 * minute
		day    = 24 * hour
	)
	switch {
	case *seconds%day == 0:
		return fmt.Sprintf("%dd", *seconds/day)
	case *seconds%hour == 0:
		return fmt.Sprintf("%dh", *seconds/hour)
	case *seconds%minute == 0:
		return fmt.Sprintf("%dmin", *seconds/minute)
	default:
		return fmt.Sprintf("%ds", *seconds)
	}
}

// labelContradictsSeconds reports a display label whose implied period differs
// from the observed window. rc.67 sets label_key from the wire field name
// (primary -> session, secondary -> weekly), so a seven-day window can carry
// label_key "session". The duration wins; the contradiction is surfaced.
func labelContradictsSeconds(seconds *int64, labelKey string) bool {
	if seconds == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(labelKey)) {
	case "quota.label.session", "session":
		return *seconds != 5*60*60
	case "quota.label.weekly", "weekly":
		return *seconds != 7*24*60*60
	default:
		return false
	}
}

type observationWindow struct {
	SourceID      string   `json:"source_id,omitempty"`
	ID            string   `json:"id"`
	Label         string   `json:"label"`
	LabelKey      string   `json:"label_key,omitempty"`
	Scope         string   `json:"scope"`
	Unit          string   `json:"unit"`
	Used          *float64 `json:"used,omitempty"`
	Limit         *float64 `json:"limit,omitempty"`
	Remaining     *float64 `json:"remaining,omitempty"`
	Utilization   *float64 `json:"utilization,omitempty"`
	ResetAtMS     *int64   `json:"reset_at_ms,omitempty"`
	WindowSeconds *int64   `json:"window_seconds,omitempty"`
	ModelIDs      []string `json:"model_ids,omitempty"`
	State         string   `json:"state"`
	IsPrimary     bool     `json:"is_primary,omitempty"`
	ObservedUsage *struct {
		WindowStartMS                 int64  `json:"window_start_ms"`
		WindowEndMS                   int64  `json:"window_end_ms"`
		Source                        string `json:"source"`
		DataComplete                  bool   `json:"data_complete"`
		UsageComplete                 bool   `json:"usage_complete"`
		PricingComplete               bool   `json:"pricing_complete"`
		RequestCount                  int64  `json:"request_count"`
		InputTokens                   int64  `json:"input_tokens"`
		OutputTokens                  int64  `json:"output_tokens"`
		TotalTokens                   int64  `json:"total_tokens"`
		EstimatedReferenceCostNanoUSD string `json:"estimated_reference_cost_nano_usd"`
		LastUsedAtMS                  *int64 `json:"last_used_at_ms,omitempty"`
	} `json:"observed_usage,omitempty"`
}

// quotaObservation is the subset of the credential observation this server
// reads. It never decodes account identity or secret material.
type quotaObservation struct {
	State              string `json:"state"`
	ObservationVersion uint64 `json:"observation_version"`
	ObservedAtMS       *int64 `json:"observed_at_ms"`
	Snapshot           *struct {
		Plan struct {
			Name  string `json:"name"`
			Level string `json:"level"`
		} `json:"plan_summary"`
		QuotaWindows          []observationWindow `json:"quota_windows"`
		ResetCreditsAvailable *int64              `json:"reset_credits_available"`
	} `json:"snapshot"`
}

func (o quotaObservation) windows() []observationWindow {
	if o.Snapshot == nil {
		return nil
	}
	return o.Snapshot.QuotaWindows
}

func (o quotaObservation) plan() (name, level string) {
	if o.Snapshot == nil {
		return "", ""
	}
	return o.Snapshot.Plan.Name, o.Snapshot.Plan.Level
}

func (o quotaObservation) resetCredits() *int64 {
	if o.Snapshot == nil {
		return nil
	}
	return o.Snapshot.ResetCreditsAvailable
}

// quotaWindowView converts one upstream window without inventing values.
func quotaWindowView(w observationWindow, observedAtMS *int64, now time.Time) QuotaWindowView {
	view := QuotaWindowView{
		WindowSeconds:             w.WindowSeconds,
		WindowKind:                windowKind(w.WindowSeconds),
		PeriodLabel:               periodLabel(w.WindowSeconds),
		Scope:                     w.Scope,
		Unit:                      w.Unit,
		Label:                     w.Label,
		UpstreamID:                w.ID,
		UpstreamLabelKey:          w.LabelKey,
		LabelConflictsWithSeconds: labelContradictsSeconds(w.WindowSeconds, w.LabelKey),
		UsedPercent:               w.Used,
		RemainingPercent:          w.Remaining,
		UtilizationRatio:          w.Utilization,
		State:                     w.State,
		ResetAtMS:                 w.ResetAtMS,
		ObservedAtMS:              observedAtMS,
	}
	if w.ResetAtMS != nil && *w.ResetAtMS > 0 {
		view.ResetInSeconds = i64Ptr(maxInt64(0, (*w.ResetAtMS-now.UnixMilli())/1000))
	}
	if observedAtMS != nil && *observedAtMS > 0 {
		view.ObservedAgeSeconds = i64Ptr(maxInt64(0, (now.UnixMilli()-*observedAtMS)/1000))
	}
	if w.ObservedUsage != nil {
		view.Usage = &QuotaWindowUsageView{
			Source: w.ObservedUsage.Source, RequestCount: w.ObservedUsage.RequestCount,
			InputTokens: w.ObservedUsage.InputTokens, OutputTokens: w.ObservedUsage.OutputTokens,
			TotalTokens: w.ObservedUsage.TotalTokens, DataComplete: w.ObservedUsage.DataComplete,
			UsageComplete: w.ObservedUsage.UsageComplete, PricingComplete: w.ObservedUsage.PricingComplete,
			WindowStartMS: w.ObservedUsage.WindowStartMS, WindowEndMS: w.ObservedUsage.WindowEndMS,
			LastUsedAtMS: w.ObservedUsage.LastUsedAtMS,
		}
		if cost := strings.TrimSpace(w.ObservedUsage.EstimatedReferenceCostNanoUSD); cost != "" {
			view.EstimatedReferenceCostNanoUSD = &cost
		}
	}
	return view
}

func i64Ptr(v int64) *int64 { return &v }

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// accountKeyFor derives a stable non-secret account identity from the channel
// and the credential mask. The mask is the only identity the documented read
// routes expose; two different secrets that share a mask would merge here, so
// the credential ids are always returned for audit.
func accountKeyFor(channelID, mask string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(channelID)) + "\x00" + mask))
	return hex.EncodeToString(sum[:8])
}

// --- complete inventory ------------------------------------------------------

// SubscriptionQuotaIn scopes one inventory read.
type SubscriptionQuotaIn struct {
	InstanceID     string   `json:"instance_id,omitempty" jsonschema:"configured instance id"`
	GroupIDs       []uint64 `json:"group_ids,omitempty" jsonschema:"optional subscription group ids; omit to read every subscription group"`
	IncludeCost    *bool    `json:"include_cost,omitempty" jsonschema:"default true. Read each credential detail for the estimated reference cost of its quota windows. false skips those reads and reports cost as not requested"`
	MaxCredentials int      `json:"max_credentials,omitempty" jsonschema:"default 200, max 500. Bounds the per-credential detail reads; exceeding it marks the result truncated"`
}

type SubscriptionQuotaInventory struct {
	Complete                    bool     `json:"complete"`
	PartialReasons              []string `json:"partial_reasons,omitempty"`
	SubscriptionGroups          int64    `json:"subscription_groups"`
	SubscriptionGroupsRead      int      `json:"subscription_groups_read"`
	GroupsTruncated             bool     `json:"groups_truncated,omitempty"`
	ExcludedGroupIDs            []uint64 `json:"excluded_group_ids,omitempty"`
	CredentialsObserved         int      `json:"credentials_observed"`
	AccountsDeduplicated        int      `json:"accounts_deduplicated"`
	CredentialsTruncated        bool     `json:"credentials_truncated,omitempty"`
	OmittedCredentials          int      `json:"omitted_credentials,omitempty"`
	CredentialPagesRead         int      `json:"credential_pages_read"`
	EffectiveCredentialPageSize int      `json:"effective_credential_page_size,omitempty"`
	PageSizeMismatches          []string `json:"page_size_mismatches,omitempty"`
	FailedReads                 []string `json:"failed_reads,omitempty"`
	CountMismatches             []string `json:"count_mismatches,omitempty"`
	CostComplete                bool     `json:"cost_complete"`
	CostPartialReasons          []string `json:"cost_partial_reasons,omitempty"`
	IdentitySource              string   `json:"identity_source"`
}

// QuotaAccount is one deduplicated subscription account.
type QuotaAccount struct {
	AccountKey             string            `json:"account_key"`
	ChannelID              string            `json:"channel_id"`
	CredentialIDs          []uint64          `json:"credential_ids"`
	GroupIDs               []uint64          `json:"group_ids"`
	PlanName               string            `json:"plan_name,omitempty"`
	PlanLevel              string            `json:"plan_level,omitempty"`
	ConfiguredStatuses     map[string]int    `json:"configured_statuses"`
	EffectiveStatuses      map[string]int    `json:"effective_statuses"`
	AvailableCredentials   int               `json:"available_credentials"`
	UnavailableCredentials int               `json:"unavailable_credentials"`
	CooldownUntilMS        *int64            `json:"cooldown_until_ms,omitempty"`
	AuthStates             map[string]int    `json:"auth_states,omitempty"`
	ObservationStates      map[string]int    `json:"observation_states,omitempty"`
	ObservedAtMS           *int64            `json:"observed_at_ms"`
	ObservedAgeSeconds     *int64            `json:"observed_age_seconds,omitempty"`
	ResetCreditsAvailable  *int64            `json:"reset_credits_available"`
	ResetCreditsConflict   bool              `json:"reset_credits_conflict,omitempty"`
	Windows                []QuotaWindowView `json:"windows"`
	Warnings               []string          `json:"warnings,omitempty"`
}

// QuotaWindowAggregate is a per-duration rollup across accounts.
type QuotaWindowAggregate struct {
	WindowSeconds                 *int64   `json:"window_seconds"`
	WindowKind                    string   `json:"window_kind"`
	PeriodLabel                   string   `json:"period_label,omitempty"`
	AccountsTotal                 int      `json:"accounts_total"`
	AccountsWithUsed              int      `json:"accounts_with_used"`
	Coverage                      float64  `json:"coverage_ratio"`
	UsedPercentagePointsSum       *float64 `json:"used_percentage_points_sum"`
	AccountsExhausted             int      `json:"accounts_exhausted"`
	EarliestResetAtMS             *int64   `json:"earliest_reset_at_ms,omitempty"`
	AccountsWithCost              int      `json:"accounts_with_cost"`
	PricingCompleteAccounts       int      `json:"pricing_complete_accounts"`
	CostCoverage                  float64  `json:"cost_coverage_ratio"`
	EstimatedReferenceCostNanoUSD string   `json:"estimated_reference_cost_nano_usd"`
	CostIsLowerBound              bool     `json:"cost_is_lower_bound"`
	LabelMismatchAccounts         int      `json:"label_mismatch_accounts,omitempty"`
	Note                          string   `json:"note"`
}

// SubscriptionCostEstimate keeps the native estimate unit and its provenance
// next to the coverage it has.
type SubscriptionCostEstimate struct {
	Requested     bool              `json:"requested"`
	Unit          string            `json:"unit"`
	Currency      string            `json:"currency"`
	Basis         string            `json:"basis"`
	Provenance    string            `json:"provenance"`
	BilledAPICost string            `json:"billed_api_cost"`
	ByWindow      []QuotaWindowCost `json:"by_window,omitempty"`
	Note          string            `json:"note"`
}

type QuotaWindowCost struct {
	WindowSeconds                 *int64 `json:"window_seconds"`
	WindowKind                    string `json:"window_kind"`
	AccountsWithUsed              int    `json:"accounts_with_used"`
	AccountsWithCost              int    `json:"accounts_with_cost"`
	PricingCompleteAccounts       int    `json:"pricing_complete_accounts"`
	EstimatedReferenceCostNanoUSD string `json:"estimated_reference_cost_nano_usd"`
	LowerBound                    bool   `json:"lower_bound"`
}

type SubscriptionQuotaOut struct {
	ObservedAtMS int64                      `json:"observed_at_ms"`
	Inventory    SubscriptionQuotaInventory `json:"inventory"`
	Accounts     []QuotaAccount             `json:"accounts"`
	Windows      []QuotaWindowAggregate     `json:"windows"`
	Cost         SubscriptionCostEstimate   `json:"estimated_cost"`
	Notes        []string                   `json:"notes"`
}

// subscriptionQuota reads the complete subscription inventory. Every page is
// counted; a failed page or a count mismatch turns the claim into partial.
func (a *API) subscriptionQuota(ctx context.Context, in SubscriptionQuotaIn) (Envelope, error) {
	maxCreds := in.MaxCredentials
	if maxCreds <= 0 {
		maxCreds = defaultQuotaCredentials
	}
	if maxCreds > maxQuotaCredentials {
		return Envelope{}, toolErr("LIMIT_EXCEEDED", "max_credentials must not exceed %d", maxQuotaCredentials)
	}
	includeCost := true
	if in.IncludeCost != nil {
		includeCost = *in.IncludeCost
	}
	if a.Config.Limits.MaxDurationMS > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(a.Config.Limits.MaxDurationMS)*time.Millisecond)
		defer cancel()
	}
	now := time.Now().UTC()
	pageSize, err := a.credentialPageSizeFor(100)
	if err != nil {
		return Envelope{}, err
	}
	groups, inv, err := a.readSubscriptionGroups(ctx, in.InstanceID, in.GroupIDs)
	if err != nil {
		return Envelope{}, err
	}
	inv.EffectiveCredentialPageSize = pageSize
	inv.IdentitySource = "channel_id+mask"

	var members []quotaMember
	for _, g := range groups {
		page := 1
		groupItems := 0
		for {
			q := pageQuery(page, pageSize, 0, nil)
			env, rerr := a.read(ctx, in.InstanceID, "control.group-credentials.list",
				map[string]string{"group_id": itoa64(int64(g.ID))}, q)
			if rerr != nil {
				inv.addPartial("credential page " + itoa64(int64(g.ID)) + ":" + itoa(page) + " failed: " + AsToolError(rerr).Code)
				inv.FailedReads = append(inv.FailedReads, "group "+itoa64(int64(g.ID))+" page "+itoa(page)+": "+AsToolError(rerr).Code)
				break
			}
			var coll struct {
				Items []struct {
					CredentialID     uint64            `json:"credential_id"`
					Mask             string            `json:"mask"`
					ConfiguredStatus string            `json:"configured_status"`
					EffectiveStatus  string            `json:"effective_status"`
					ConnectionType   string            `json:"connection_type"`
					AuthState        string            `json:"auth_state"`
					CooldownUntilMS  *int64            `json:"cooldown_until_ms"`
					Observation      *quotaObservation `json:"observation"`
				} `json:"items"`
				Pagination Pagination `json:"pagination"`
			}
			if derr := json.Unmarshal(env.RawData(), &coll); derr != nil {
				inv.addPartial("credential page " + itoa64(int64(g.ID)) + ":" + itoa(page) + " did not decode")
				inv.FailedReads = append(inv.FailedReads, "group "+itoa64(int64(g.ID))+" page "+itoa(page)+": RESPONSE_SHAPE")
				break
			}
			inv.CredentialPagesRead++
			if coll.Pagination.PageSize > 0 && int(coll.Pagination.PageSize) != pageSize {
				inv.PageSizeMismatches = appendUnique(inv.PageSizeMismatches,
					fmt.Sprintf("group %d page %d: requested %d, upstream reported %d", g.ID, page, pageSize, coll.Pagination.PageSize))
			}
			for _, item := range coll.Items {
				if len(members) >= maxCreds {
					inv.CredentialsTruncated = true
					break
				}
				if item.ConnectionType != "" && item.ConnectionType != "subscription" {
					continue
				}
				obs := quotaObservation{}
				if item.Observation != nil {
					obs = *item.Observation
				}
				members = append(members, quotaMember{
					groupID: g.ID, channelID: g.ChannelID, credentialID: item.CredentialID,
					mask:   item.Mask,
					status: item.EffectiveStatus, configuredStatus: item.ConfiguredStatus, authState: item.AuthState,
					cooldown: item.CooldownUntilMS, observation: obs,
				})
				groupItems++
			}
			inv.CredentialsObserved = len(members)
			if inv.CredentialsTruncated {
				if coll.Pagination.TotalItems > 0 {
					inv.OmittedCredentials += int(coll.Pagination.TotalItems) - groupItems
				}
				inv.addPartial(fmt.Sprintf("max_credentials=%d reached; the rest of group %d and any later groups were not read", maxCreds, g.ID))
				break
			}
			if coll.Pagination.TotalPages <= 0 || page >= int(coll.Pagination.TotalPages) {
				if coll.Pagination.TotalItems > 0 && int64(groupItems) != coll.Pagination.TotalItems {
					inv.CountMismatches = appendUnique(inv.CountMismatches,
						fmt.Sprintf("group %d: collected %d of %d upstream items", g.ID, groupItems, coll.Pagination.TotalItems))
					inv.addPartial("credential count mismatch in group " + itoa64(int64(g.ID)))
				}
				break
			}
			page++
		}
		if inv.CredentialsTruncated {
			break
		}
	}
	inv.CredentialsObserved = len(members)
	inv.AccountsDeduplicated = countAccounts(members)

	// Detailed reads carry the estimated reference cost; the collection route
	// does not. They are read only when cost was requested.
	if includeCost {
		for i := range members {
			m := &members[i]
			if ctx.Err() != nil {
				m.detailErr = "DEADLINE"
				inv.addCostPartial("credential detail reads stopped at the call budget")
				break
			}
			env, derr := a.read(ctx, in.InstanceID, "control.group-credentials.detail",
				map[string]string{"group_id": itoa64(int64(m.groupID)), "credential_id": itoa64(int64(m.credentialID))}, nil)
			if derr != nil {
				m.detailErr = AsToolError(derr).Code
				inv.FailedReads = append(inv.FailedReads, "credential "+itoa64(int64(m.credentialID))+": "+m.detailErr)
				inv.addCostPartial("credential detail read failed; cost coverage is incomplete")
				continue
			}
			var detail struct {
				Observation *quotaObservation `json:"observation"`
			}
			if jerr := json.Unmarshal(env.RawData(), &detail); jerr != nil || detail.Observation == nil {
				m.detailErr = "RESPONSE_SHAPE"
				inv.FailedReads = append(inv.FailedReads, "credential "+itoa64(int64(m.credentialID))+": RESPONSE_SHAPE")
				inv.addCostPartial("credential detail did not decode; cost coverage is incomplete")
				continue
			}
			m.observation = *detail.Observation
		}
	}

	accounts := buildQuotaAccounts(members, now)
	out := SubscriptionQuotaOut{
		ObservedAtMS: observedAt(accounts, now),
		Inventory:    inv,
		Accounts:     accounts,
		Windows:      aggregateQuotaWindows(accounts),
		Cost:         costEstimate(accounts, includeCost),
		Notes: []string{
			"window identity is window_seconds; upstream id/label_key are reported but never used as a duration",
			"used percent is percentage points of that window's limit; the rollup sums percentage points across accounts and is not a token count or an equal-capacity claim",
			"estimated reference cost is what GPT Load prices the observed usage at from its model price table; it is not a provider invoice or a billed API charge",
			"overlapping windows (for example 5h and 7d on the same account) cover the same traffic; the cost of two windows must not be added together",
		},
	}
	env := Envelope{
		InstanceID:   instanceOf(a, in.InstanceID),
		Operation:    "control.groups.list+control.group-credentials.list+control.group-credentials.detail",
		ObservedAt:   now.Format(time.RFC3339Nano),
		Provenance:   "native_api+composed",
		Effect:       string(compat.EffectRead),
		Completeness: &Completeness{Scope: "subscription_quota", Records: int64(len(accounts)), Partial: !inv.Complete || !inv.CostComplete},
	}
	if inv.PartialReasons != nil {
		env.Completeness.DataQuality = append(env.Completeness.DataQuality, inv.PartialReasons...)
	}
	if inv.CostPartialReasons != nil {
		env.Completeness.DataQuality = append(env.Completeness.DataQuality, inv.CostPartialReasons...)
	}
	env.SetData(mustJSON(out))
	return env, nil
}

func observedAt(accounts []QuotaAccount, now time.Time) int64 {
	var newest int64
	for _, account := range accounts {
		if account.ObservedAtMS != nil && *account.ObservedAtMS > newest {
			newest = *account.ObservedAtMS
		}
	}
	if newest == 0 {
		return now.UnixMilli()
	}
	return newest
}

func instanceOf(a *API, id string) string {
	if id != "" {
		return id
	}
	if len(a.Config.Instances) == 1 {
		return a.Config.Instances[0].ID
	}
	return "default"
}

func (inv *SubscriptionQuotaInventory) addPartial(reason string) {
	inv.Complete = false
	inv.PartialReasons = appendUnique(inv.PartialReasons, reason)
}

func (inv *SubscriptionQuotaInventory) addCostPartial(reason string) {
	inv.CostComplete = false
	inv.CostPartialReasons = appendUnique(inv.CostPartialReasons, reason)
}

func appendUnique(list []string, value string) []string {
	for _, existing := range list {
		if existing == value {
			return list
		}
	}
	return append(list, value)
}

// readSubscriptionGroups enumerates subscription groups with page counting.
func (a *API) readSubscriptionGroups(ctx context.Context, instanceID string, only []uint64) ([]quotaGroupRef, SubscriptionQuotaInventory, error) {
	inv := SubscriptionQuotaInventory{Complete: true, CostComplete: true}
	pageSize := a.Config.Limits.MaxPageSize
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 100
	}
	var groups []quotaGroupRef
	if len(only) > 0 {
		for _, id := range only {
			if id == 0 {
				return nil, inv, toolErr("INVALID_PARAMETER", "group_ids must be positive")
			}
			env, err := a.read(ctx, instanceID, "control.groups.get", map[string]string{"group_id": itoa64(int64(id))}, nil)
			if err != nil {
				inv.addPartial("group " + itoa64(int64(id)) + " could not be read: " + AsToolError(err).Code)
				inv.FailedReads = append(inv.FailedReads, "group "+itoa64(int64(id))+": "+AsToolError(err).Code)
				continue
			}
			var g struct {
				ID             uint64 `json:"id"`
				ChannelID      string `json:"channel_id"`
				ConnectionType string `json:"connection_type"`
				Enabled        bool   `json:"enabled"`
			}
			if err := json.Unmarshal(env.RawData(), &g); err != nil {
				inv.addPartial("group " + itoa64(int64(id)) + " did not decode")
				continue
			}
			if g.ConnectionType != "subscription" {
				inv.ExcludedGroupIDs = append(inv.ExcludedGroupIDs, id)
				continue
			}
			groups = append(groups, quotaGroupRef{ID: g.ID, ChannelID: g.ChannelID, Enabled: g.Enabled})
		}
		inv.SubscriptionGroups = int64(len(groups) + len(inv.ExcludedGroupIDs))
		inv.SubscriptionGroupsRead = len(groups)
		return groups, inv, nil
	}
	page := 1
	collected := 0
	for {
		q := pageQuery(page, pageSize, 0, map[string]string{"connection_type": "subscription"})
		env, err := a.read(ctx, instanceID, "control.groups.list", nil, q)
		if err != nil {
			if page == 1 {
				return nil, inv, err
			}
			inv.addPartial("group page " + itoa(page) + " failed: " + AsToolError(err).Code)
			inv.FailedReads = append(inv.FailedReads, "groups page "+itoa(page)+": "+AsToolError(err).Code)
			break
		}
		var coll struct {
			Items []struct {
				ID             uint64 `json:"id"`
				ChannelID      string `json:"channel_id"`
				ConnectionType string `json:"connection_type"`
				Enabled        bool   `json:"enabled"`
			} `json:"items"`
			Pagination Pagination `json:"pagination"`
		}
		if derr := json.Unmarshal(env.RawData(), &coll); derr != nil {
			inv.addPartial("group page " + itoa(page) + " did not decode")
			break
		}
		for _, item := range coll.Items {
			if item.ConnectionType != "subscription" {
				continue
			}
			groups = append(groups, quotaGroupRef{ID: item.ID, ChannelID: item.ChannelID, Enabled: item.Enabled})
		}
		collected += len(coll.Items)
		if len(groups) > maxQuotaGroups {
			groups = groups[:maxQuotaGroups]
			inv.GroupsTruncated = true
			inv.addPartial("subscription group inventory exceeded the internal group bound")
			break
		}
		if coll.Pagination.TotalPages <= 0 || page >= int(coll.Pagination.TotalPages) {
			if coll.Pagination.TotalItems > 0 && int64(collected) != coll.Pagination.TotalItems {
				inv.CountMismatches = appendUnique(inv.CountMismatches,
					fmt.Sprintf("groups: collected %d of %d upstream items", collected, coll.Pagination.TotalItems))
				inv.addPartial("group count mismatch")
			}
			break
		}
		page++
	}
	inv.SubscriptionGroups = int64(len(groups))
	inv.SubscriptionGroupsRead = len(groups)
	return groups, inv, nil
}

type quotaGroupRef struct {
	ID        uint64
	ChannelID string
	Enabled   bool
}

// buildQuotaAccounts deduplicates members by channel+mask and merges windows.
type quotaMember struct {
	groupID          uint64
	channelID        string
	credentialID     uint64
	mask             string
	status           string
	configuredStatus string
	authState        string
	cooldown         *int64
	observation      quotaObservation
	detailErr        string
}

func buildQuotaAccounts(members []quotaMember, now time.Time) []QuotaAccount {
	order := []string{}
	byKey := map[string]*QuotaAccount{}
	windowPick := map[string]map[string]observationWindow{} // account -> window key -> window
	windowPickAt := map[string]map[string]int64{}
	for _, m := range members {
		key := accountKeyFor(m.channelID, m.mask)
		account := byKey[key]
		if account == nil {
			account = &QuotaAccount{
				AccountKey: key, ChannelID: m.channelID,
				ConfiguredStatuses: map[string]int{}, EffectiveStatuses: map[string]int{},
				AuthStates: map[string]int{}, ObservationStates: map[string]int{},
				ResetCreditsAvailable: nil, Warnings: []string{},
			}
			byKey[key] = account
			order = append(order, key)
			windowPick[key] = map[string]observationWindow{}
			windowPickAt[key] = map[string]int64{}
		}
		account.CredentialIDs = appendUniqueUint(account.CredentialIDs, m.credentialID)
		account.GroupIDs = appendUniqueUint(account.GroupIDs, m.groupID)
		account.EffectiveStatuses[m.status]++
		account.ConfiguredStatuses[m.configuredStatus]++
		if m.status == "available" {
			account.AvailableCredentials++
		} else if m.status != "" {
			account.UnavailableCredentials++
		}
		account.AuthStates[m.authState]++
		if m.detailErr != "" {
			account.Warnings = appendUnique(account.Warnings, "detail read failed ("+m.detailErr+"): cost for this credential is unknown")
		}
		if m.observation.State != "" {
			account.ObservationStates[m.observation.State]++
		}
		if name, level := m.observation.plan(); name != "" && account.PlanName == "" {
			account.PlanName, account.PlanLevel = name, level
		}
		if m.cooldown != nil {
			if account.CooldownUntilMS == nil || *m.cooldown > *account.CooldownUntilMS {
				account.CooldownUntilMS = m.cooldown
			}
		}
		if obs := m.observation.ObservedAtMS; obs != nil {
			if account.ObservedAtMS == nil || *obs > *account.ObservedAtMS {
				account.ObservedAtMS = obs
			}
		}
		// Reset credits belong to the account, not the group membership. Two
		// members that disagree mean the account state is ambiguous.
		if credits := m.observation.resetCredits(); credits != nil {
			if account.ResetCreditsAvailable == nil {
				account.ResetCreditsAvailable = credits
			} else if *account.ResetCreditsAvailable != *credits {
				account.ResetCreditsConflict = true
			}
		}
		observedAt := int64(0)
		if m.observation.ObservedAtMS != nil {
			observedAt = *m.observation.ObservedAtMS
		}
		for _, w := range m.observation.windows() {
			wk := windowKey(w)
			previous, exists := windowPick[key][wk]
			if !exists || preferWindow(w, observedAt, previous, windowPickAt[key][wk]) {
				windowPick[key][wk] = w
				windowPickAt[key][wk] = observedAt
			}
		}
	}
	out := make([]QuotaAccount, 0, len(order))
	for _, key := range order {
		account := byKey[key]
		if account.ResetCreditsConflict {
			account.ResetCreditsAvailable = nil
			account.Warnings = append(account.Warnings, "group members report different reset-credit counts for the same account; reported as unknown")
		}
		if account.ObservedAtMS != nil {
			account.ObservedAgeSeconds = i64Ptr(maxInt64(0, (now.UnixMilli()-*account.ObservedAtMS)/1000))
			if *account.ObservedAgeSeconds > 24*3600 {
				account.Warnings = appendUnique(account.Warnings, "quota observation is older than 24h; values are stale")
			}
		}
		windowKeys := make([]string, 0, len(windowPick[key]))
		for wk := range windowPick[key] {
			windowKeys = append(windowKeys, wk)
		}
		sort.Strings(windowKeys)
		sort.Slice(windowKeys, func(i, j int) bool {
			left, right := windowPick[key][windowKeys[i]], windowPick[key][windowKeys[j]]
			leftSeconds, rightSeconds := int64(math.MaxInt64), int64(math.MaxInt64)
			if left.WindowSeconds != nil {
				leftSeconds = *left.WindowSeconds
			}
			if right.WindowSeconds != nil {
				rightSeconds = *right.WindowSeconds
			}
			if leftSeconds != rightSeconds {
				return leftSeconds < rightSeconds
			}
			return windowKeys[i] < windowKeys[j]
		})
		account.Windows = make([]QuotaWindowView, 0, len(windowKeys))
		for _, wk := range windowKeys {
			w := windowPick[key][wk]
			view := quotaWindowView(w, account.ObservedAtMS, now)
			account.Windows = append(account.Windows, view)
			if view.LabelConflictsWithSeconds {
				account.Warnings = appendUnique(account.Warnings,
					fmt.Sprintf("upstream label %q says a different period than window_seconds %d; the duration is authoritative", w.LabelKey, *w.WindowSeconds))
			}
		}
		out = append(out, *account)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AccountKey < out[j].AccountKey })
	return out
}

func windowKey(w observationWindow) string {
	return strings.Join([]string{
		w.Scope, w.SourceID, windowKind(w.WindowSeconds), periodLabel(w.WindowSeconds), w.Unit,
		strings.Join(w.ModelIDs, ","),
	}, "|")
}

func countAccounts(members []quotaMember) int {
	keys := map[string]struct{}{}
	for _, m := range members {
		keys[accountKeyFor(m.channelID, m.mask)] = struct{}{}
	}
	return len(keys)
}

// preferWindow keeps the newest observation; between equally fresh ones it
// prefers the copy that carries observed usage (cost) and complete pricing.
func preferWindow(candidate observationWindow, candidateAt int64, current observationWindow, currentAt int64) bool {
	if candidateAt != currentAt {
		return candidateAt > currentAt
	}
	if (candidate.ObservedUsage != nil) != (current.ObservedUsage != nil) {
		return candidate.ObservedUsage != nil
	}
	if candidate.ObservedUsage != nil && current.ObservedUsage != nil {
		return candidate.ObservedUsage.PricingComplete && !current.ObservedUsage.PricingComplete
	}
	return false
}

func appendUniqueUint(list []uint64, value uint64) []uint64 {
	for _, existing := range list {
		if existing == value {
			return list
		}
	}
	return append(list, value)
}

// aggregateQuotaWindows rolls accounts up per window duration. Windows with
// different durations are separate rows and are never combined.
func aggregateQuotaWindows(accounts []QuotaAccount) []QuotaWindowAggregate {
	type bucket struct {
		agg      QuotaWindowAggregate
		cost     *big.Int
		complete int
		withCost int
		lower    bool
	}
	buckets := map[string]*bucket{}
	order := []string{}
	for _, account := range accounts {
		for _, w := range account.Windows {
			key := windowKeyFromView(w)
			b, ok := buckets[key]
			if !ok {
				b = &bucket{agg: QuotaWindowAggregate{
					WindowSeconds: w.WindowSeconds, WindowKind: w.WindowKind, PeriodLabel: w.PeriodLabel,
					AccountsTotal: len(accounts), EstimatedReferenceCostNanoUSD: "0",
				}, cost: big.NewInt(0)}
				buckets[key] = b
				order = append(order, key)
			}
			if w.UsedPercent != nil {
				b.agg.AccountsWithUsed++
				if b.agg.UsedPercentagePointsSum == nil {
					b.agg.UsedPercentagePointsSum = new(float64)
				}
				*b.agg.UsedPercentagePointsSum += *w.UsedPercent
			}
			if w.State == "exhausted" {
				b.agg.AccountsExhausted++
			}
			if w.LabelConflictsWithSeconds {
				b.agg.LabelMismatchAccounts++
			}
			if w.ResetAtMS != nil && *w.ResetAtMS > 0 {
				if b.agg.EarliestResetAtMS == nil || *w.ResetAtMS < *b.agg.EarliestResetAtMS {
					b.agg.EarliestResetAtMS = w.ResetAtMS
				}
			}
			if w.EstimatedReferenceCostNanoUSD != nil {
				if value, err := analytics.NanoFromString(*w.EstimatedReferenceCostNanoUSD); err == nil {
					b.agg.AccountsWithCost++
					b.agg.PricingCompleteAccounts++
					b.cost.Add(b.cost, value)
					if w.Usage != nil && !w.Usage.PricingComplete {
						b.agg.PricingCompleteAccounts--
						b.lower = true
					}
				} else {
					b.lower = true
				}
			}
		}
	}
	out := make([]QuotaWindowAggregate, 0, len(order))
	for _, key := range order {
		b := buckets[key]
		if b.agg.AccountsTotal > 0 {
			b.agg.Coverage = float64(b.agg.AccountsWithUsed) / float64(b.agg.AccountsTotal)
			b.agg.CostCoverage = float64(b.agg.AccountsWithCost) / float64(b.agg.AccountsTotal)
		}
		b.agg.EstimatedReferenceCostNanoUSD = b.cost.String()
		// A window that has a known usage but no cost is a cost gap; an account
		// that simply has no such window is not.
		b.agg.CostIsLowerBound = b.lower || b.agg.AccountsWithCost < b.agg.AccountsWithUsed
		b.agg.Note = "sum of used percentage points over accounts with a known value; each account's window is an independent percentage scale, not tokens and not an equal-capacity claim. Cost sums distinct accounts only; do not add different window durations together"
		out = append(out, b.agg)
	}
	sort.Slice(out, func(i, j int) bool {
		left, right := int64(math.MaxInt64), int64(math.MaxInt64)
		if out[i].WindowSeconds != nil {
			left = *out[i].WindowSeconds
		}
		if out[j].WindowSeconds != nil {
			right = *out[j].WindowSeconds
		}
		if left != right {
			return left < right
		}
		return out[i].WindowKind < out[j].WindowKind
	})
	return out
}

func windowKeyFromView(w QuotaWindowView) string {
	return strings.Join([]string{
		w.Scope, w.SourceID, w.WindowKind, w.PeriodLabel, w.Unit, strings.Join(w.ModelIDs, ","),
	}, "|")
}

// costEstimate separates the native estimate from any billed API cost.
func costEstimate(accounts []QuotaAccount, requested bool) SubscriptionCostEstimate {
	out := SubscriptionCostEstimate{
		Requested: requested, Unit: "nano_usd", Currency: "USD",
		Basis:         "estimated_reference_cost",
		Provenance:    "GPT Load quota observation: observed_usage.estimated_reference_cost_nano_usd, priced from the configured model price table over the window's full-hour usage aggregate",
		BilledAPICost: "not_derived: GPT Load does not bill subscription quota. /api/usage estimates use the same price table and are not a provider invoice",
		Note:          "one row per window duration; 5h and 7d rows cover the same traffic, so never add them together. A row with lower_bound=true has at least one account whose pricing is incomplete",
	}
	if !requested {
		out.Note = "cost reads were skipped (include_cost=false); quota percentages are still complete"
		return out
	}
	type bucket struct {
		row QuotaWindowCost
		sum *big.Int
	}
	buckets := map[string]*bucket{}
	order := []string{}
	for _, account := range accounts {
		for _, w := range account.Windows {
			key := windowKeyFromView(w)
			b, ok := buckets[key]
			if !ok {
				b = &bucket{row: QuotaWindowCost{WindowSeconds: w.WindowSeconds, WindowKind: w.WindowKind,
					EstimatedReferenceCostNanoUSD: "0"}, sum: big.NewInt(0)}
				buckets[key] = b
				order = append(order, key)
			}
			if w.UsedPercent != nil {
				b.row.AccountsWithUsed++
			}
			if w.EstimatedReferenceCostNanoUSD == nil {
				continue
			}
			value, err := analytics.NanoFromString(*w.EstimatedReferenceCostNanoUSD)
			if err != nil {
				b.row.LowerBound = true
				continue
			}
			b.sum.Add(b.sum, value)
			b.row.AccountsWithCost++
			if w.Usage != nil && w.Usage.PricingComplete {
				b.row.PricingCompleteAccounts++
			} else {
				b.row.LowerBound = true
			}
		}
	}
	for _, key := range order {
		b := buckets[key]
		b.row.EstimatedReferenceCostNanoUSD = b.sum.String()
		if b.row.AccountsWithCost < b.row.AccountsWithUsed {
			b.row.LowerBound = true
		}
		out.ByWindow = append(out.ByWindow, b.row)
	}
	sort.Slice(out.ByWindow, func(i, j int) bool {
		left, right := int64(math.MaxInt64), int64(math.MaxInt64)
		if out.ByWindow[i].WindowSeconds != nil {
			left = *out.ByWindow[i].WindowSeconds
		}
		if out.ByWindow[j].WindowSeconds != nil {
			right = *out.ByWindow[j].WindowSeconds
		}
		return left < right
	})
	return out
}

// --- home widget -------------------------------------------------------------

type homeCredentialView struct {
	CredentialID          uint64            `json:"credential_id"`
	Mask                  string            `json:"mask"`
	ConnectionType        string            `json:"connection_type,omitempty"`
	ConfiguredStatus      string            `json:"configured_status,omitempty"`
	EffectiveStatus       string            `json:"effective_status,omitempty"`
	AuthState             string            `json:"auth_state,omitempty"`
	PlanName              string            `json:"plan_name,omitempty"`
	PlanLevel             string            `json:"plan_level,omitempty"`
	EmailMask             string            `json:"email_mask,omitempty"`
	ResetCreditsAvailable *int64            `json:"reset_credits_available"`
	ObservationState      string            `json:"observation_state,omitempty"`
	ObservedAtMS          *int64            `json:"observed_at_ms"`
	ObservedAgeSeconds    *int64            `json:"observed_age_seconds,omitempty"`
	Windows               []QuotaWindowView `json:"windows"`
}

type homeSubscriptionItem struct {
	ChannelID           string             `json:"channel_id"`
	GroupID             *uint64            `json:"group_id"`
	GroupCount          int                `json:"group_count"`
	AvailableGroupCount int                `json:"available_group_count"`
	Credential          homeCredentialView `json:"credential"`
}

type homeSubscriptionView struct {
	ObservedAtMS           int64                  `json:"observed_at_ms"`
	HomeViewLimit          int                    `json:"home_view_limit"`
	SelectionWindowSeconds int64                  `json:"selection_window_seconds"`
	ItemCount              int                    `json:"item_count"`
	Items                  []homeSubscriptionItem `json:"items"`
	Note                   string                 `json:"note"`
}

// subscriptionAccounts returns the home widget as a sanitized subset with an
// explicit completeness statement. It is never the inventory.
func (a *API) subscriptionAccounts(ctx context.Context, in InstanceIn) (Envelope, error) {
	env, err := a.read(ctx, in.InstanceID, "control.home.subscription-accounts", nil, nil)
	if err != nil {
		return Envelope{}, err
	}
	var raw struct {
		ObservedAtMS int64 `json:"observed_at_ms"`
		Items        []struct {
			ChannelID           string  `json:"channel_id"`
			GroupID             *uint64 `json:"group_id"`
			GroupCount          int     `json:"group_count"`
			AvailableGroupCount int     `json:"available_group_count"`
			Credential          struct {
				CredentialID     uint64 `json:"credential_id"`
				Mask             string `json:"mask"`
				ConnectionType   string `json:"connection_type"`
				ConfiguredStatus string `json:"configured_status"`
				EffectiveStatus  string `json:"effective_status"`
				AuthState        string `json:"auth_state"`
				Account          struct {
					EmailMask string `json:"email_mask"`
				} `json:"account"`
				Observation *quotaObservation `json:"observation"`
			} `json:"credential"`
		} `json:"items"`
	}
	if derr := json.Unmarshal(env.RawData(), &raw); derr != nil {
		return Envelope{}, toolErr("RESPONSE_SHAPE", "home subscription-accounts does not match rc.67: %s", derr.Error())
	}
	now := time.Now().UTC()
	view := homeSubscriptionView{
		ObservedAtMS: raw.ObservedAtMS, HomeViewLimit: homeSubscriptionViewLimit,
		SelectionWindowSeconds: homeSubscriptionWindowMS / 1000, ItemCount: len(raw.Items),
		Items: []homeSubscriptionItem{},
		Note:  "the GPT Load home widget: at most 4 subscription accounts with at least one successful attempt in the last 24h, deduplicated by credential identity. This is not the account inventory; use gptload_subscription_quota",
	}
	for _, item := range raw.Items {
		cred := homeCredentialView{
			CredentialID: item.Credential.CredentialID, Mask: item.Credential.Mask,
			ConnectionType: item.Credential.ConnectionType, ConfiguredStatus: item.Credential.ConfiguredStatus,
			EffectiveStatus: item.Credential.EffectiveStatus, AuthState: item.Credential.AuthState,
			EmailMask: item.Credential.Account.EmailMask, Windows: []QuotaWindowView{},
		}
		if item.Credential.Observation != nil {
			obs := *item.Credential.Observation
			cred.ObservationState = obs.State
			cred.PlanName, cred.PlanLevel = obs.plan()
			cred.ObservedAtMS = obs.ObservedAtMS
			cred.ResetCreditsAvailable = obs.resetCredits()
			if obs.ObservedAtMS != nil {
				cred.ObservedAgeSeconds = i64Ptr(maxInt64(0, (now.UnixMilli()-*obs.ObservedAtMS)/1000))
			}
			for _, w := range obs.windows() {
				cred.Windows = append(cred.Windows, quotaWindowView(w, obs.ObservedAtMS, now))
			}
		}
		view.Items = append(view.Items, homeSubscriptionItem{
			ChannelID: item.ChannelID, GroupID: item.GroupID, GroupCount: item.GroupCount,
			AvailableGroupCount: item.AvailableGroupCount, Credential: cred,
		})
	}
	env.SetData(mustJSON(view))
	truncated := len(raw.Items) >= homeSubscriptionViewLimit
	env.Completeness = &Completeness{
		Scope: "home_subscription_accounts", Records: int64(len(raw.Items)),
		Partial: true, Truncated: truncated,
		DataQuality: []string{
			"home widget selection: at most 4 accounts, at least one success in the last 24h, so an empty or short list does not mean there are no subscription credentials",
			"the payload is sanitized: account e-mail, proxy configuration and other account payload are not returned",
		},
	}
	env.Warnings = append(env.Warnings,
		"this is the capped home widget, not the subscription inventory; call gptload_subscription_quota for every paginated account, its 5h/7d windows and its estimated reference cost")
	return *env, nil
}

// RegisterSubscriptionQuota adds the complete read-only quota inventory.
func RegisterSubscriptionQuota(s *mcp.Server, a *API) []string {
	add(s, &mcp.Tool{
		Name: "gptload_subscription_quota", Title: "Subscription quota inventory",
		Description: "Complete read-only subscription inventory: every paginated subscription group and credential, deduplicated by channel+mask, with quota windows named by window_seconds (5h/7d, unknown when absent), coverage, staleness, reset credits, availability, and the estimated reference cost per window from GPT Load's price table. Missing values stay null; a failed or mismatched page is reported as partial, never complete.",
		Annotations: readOnly(),
	}, a.subscriptionQuota)
	return []string{"gptload_subscription_quota"}
}

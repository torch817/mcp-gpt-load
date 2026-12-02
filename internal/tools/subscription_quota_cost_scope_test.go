package tools

// Regression tests for cost completeness versus exactness.
//
// Cost has two independent axes and the payload must not merge them:
//   - coverage: the whole requested inventory was read and every needed detail
//     read succeeded (cost_complete / complete / scope_complete / detail_complete);
//   - exactness: the published number is an exact distinct-account figure for
//     that whole scope (row exact). The record-basis sum can be arithmetically
//     exact (record_sum_exact) while distinct-account exactness is unknown.
//
// A truncated inventory, a failed page, a count mismatch or a failed detail read
// must never leave a standalone cost_complete=true / exact=true. An id-less
// record leaves the record sum exact but breaks distinct-account exactness and
// must not publish a numeric distinct-account bound it cannot justify.

import (
	"encoding/json"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
)

func costRow(t *testing.T, doc map[string]any, kind string) map[string]any {
	t.Helper()
	return windowRow(t, doc, kind)
}

func requireKeyAbsent(t *testing.T, row map[string]any, key string) {
	t.Helper()
	if _, ok := row[key]; ok {
		t.Fatalf("%s must be absent when it is not justified: %#v", key, row)
	}
}

// A cap-truncated inventory reads only part of the accounts: the record sum is
// a lower bound on the whole inventory, so cost completeness and exactness must
// both be false while the arithmetic over the records read stays exact.
func TestSubscriptionQuotaTruncatedInventoryCostIsNotComplete(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	g4 := quotaGroup{ID: 4, Name: "g4", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(1401); id < 1461; id++ {
		g4.Credentials = append(g4.Credentials, quotaCredential{ID: id, Mask: "m-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(0),
			Windows: weeklyCostWindow("20")})
	}
	g5 := quotaGroup{ID: 5, Name: "g5", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(1501); id < 1541; id++ {
		g5.Credentials = append(g5.Credentials, quotaCredential{ID: id, Mask: "m-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(0),
			Windows: weeklyCostWindow("20")})
	}
	f := newQuotaFixture(t, g4, g5)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{MaxCredentials: 45})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)

	if fieldBool(t, doc, "inventory", "complete") {
		t.Fatalf("the cap was reached, the inventory is not complete: %#v", mapField(t, doc, "inventory"))
	}
	if fieldBool(t, doc, "inventory", "cost_complete") {
		t.Fatalf("45 of 100 records were read, cost coverage is not complete: %#v", mapField(t, doc, "inventory"))
	}
	if fieldBool(t, doc, "estimated_cost", "complete") {
		t.Fatalf("a truncated inventory must not report a complete cost block: %#v", mapField(t, doc, "estimated_cost"))
	}
	if fieldBool(t, doc, "estimated_cost", "scope_complete") {
		t.Fatalf("scope_complete must be false when records were not read: %#v", mapField(t, doc, "estimated_cost"))
	}
	if !fieldBool(t, doc, "estimated_cost", "detail_complete") {
		t.Fatalf("every read record's detail succeeded, detail coverage is complete: %#v", mapField(t, doc, "estimated_cost"))
	}
	if fieldBool(t, doc, "estimated_cost", "requested") != true {
		t.Fatalf("cost was requested: %#v", mapField(t, doc, "estimated_cost"))
	}

	row := costRow(t, doc, "7d")
	if got := row["estimated_reference_cost_nano_usd"]; got != "900" {
		t.Fatalf("7d cost = %v, want 900 (the sum over the 45 records read)", got)
	}
	if row["lower_bound"] != false {
		t.Fatalf("no read record lacks a cost value; lower_bound means a pricing gap: %#v", row)
	}
	if row["record_sum_exact"] != true {
		t.Fatalf("the sum over the records read is arithmetically exact: %#v", row)
	}
	if row["scope_complete"] != false {
		t.Fatalf("the row covers only 45 of 100 records: %#v", row)
	}
	if row["exact"] != false {
		t.Fatalf("a truncated row must not claim whole-inventory exactness: %#v", row)
	}
	if got := row["accounts_with_used"]; got != float64(45) {
		t.Fatalf("7d accounts_with_used = %v, want 45", got)
	}
	requireKeyAbsent(t, row, "distinct_account_lower_bound_nano_usd")

	reasons := anyStrings(mapField(t, doc, "estimated_cost").(map[string]any)["partial_reasons"])
	if len(reasons) == 0 {
		t.Fatalf("the cost block does not name why it is incomplete: %#v", mapField(t, doc, "estimated_cost"))
	}

	for _, raw := range mapField(t, doc, "windows").([]any) {
		win := raw.(map[string]any)
		if win["window_kind"] == "7d" && win["cost_scope_complete"] != false {
			t.Fatalf("the window rollup also covers only the records read: %#v", win)
		}
	}
}

// A failed page of a multi-page collection leaves the cost block incomplete even
// when every record that was read has a cost.
func TestSubscriptionQuotaFailedPageCostIsNotComplete(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	group := quotaGroup{ID: 7, Name: "big", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(100); id < 220; id++ {
		group.Credentials = append(group.Credentials, quotaCredential{ID: id, Mask: "fail-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(0),
			Windows: weeklyCostWindow("10")})
	}
	f := newQuotaFixture(t, group)
	f.failCredPage["7:2"] = 503
	f.use(t, h)
	h.api.Config.Limits.MaxPageSize = 50

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)

	if fieldBool(t, doc, "inventory", "complete") {
		t.Fatalf("a failed page is not complete: %#v", mapField(t, doc, "inventory"))
	}
	if fieldBool(t, doc, "inventory", "cost_complete") {
		t.Fatalf("a failed page leaves the cost scope incomplete: %#v", mapField(t, doc, "inventory"))
	}
	if fieldBool(t, doc, "estimated_cost", "complete") || fieldBool(t, doc, "estimated_cost", "scope_complete") {
		t.Fatalf("the cost block cannot be complete over 50 of 120 records: %#v", mapField(t, doc, "estimated_cost"))
	}
	if !fieldBool(t, doc, "estimated_cost", "detail_complete") {
		t.Fatalf("every record read had a successful detail read: %#v", mapField(t, doc, "estimated_cost"))
	}
	row := costRow(t, doc, "7d")
	if row["exact"] != false || row["scope_complete"] != false || row["record_sum_exact"] != true {
		t.Fatalf("7d row axes = %#v, want exact=false scope=false record_sum_exact=true", row)
	}
	if got := row["estimated_reference_cost_nano_usd"]; got != "500" {
		t.Fatalf("7d cost = %v, want 500 over the 50 records read", got)
	}
}

// A failed detail read makes the record sum incomplete: lower_bound=true,
// record_sum_exact=false and exact=false, with the inventory itself still
// complete.
func TestSubscriptionQuotaDetailFailureBreaksRecordSumExactness(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.failDetail[7] = 500
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)

	if !fieldBool(t, doc, "inventory", "complete") {
		t.Fatalf("the collection inventory is complete: %#v", mapField(t, doc, "inventory"))
	}
	if fieldBool(t, doc, "inventory", "cost_complete") {
		t.Fatalf("one detail read failed; cost coverage is incomplete: %#v", mapField(t, doc, "inventory"))
	}
	if fieldBool(t, doc, "estimated_cost", "complete") || !fieldBool(t, doc, "estimated_cost", "scope_complete") {
		t.Fatalf("cost block = %#v, want complete=false scope_complete=true", mapField(t, doc, "estimated_cost"))
	}
	if fieldBool(t, doc, "estimated_cost", "detail_complete") {
		t.Fatalf("a detail read failed: %#v", mapField(t, doc, "estimated_cost"))
	}
	row := costRow(t, doc, "7d")
	if row["lower_bound"] != true || row["record_sum_exact"] != false || row["exact"] != false {
		t.Fatalf("7d row = %#v, want lower_bound=true record_sum_exact=false exact=false", row)
	}
	if row["scope_complete"] != true {
		t.Fatalf("the row's scope is the complete collection: %#v", row)
	}
}

// A record without credential_id keeps the record sum exact but makes the
// distinct-account figure unknown. No numeric distinct-account bound may be
// published for it.
func TestSubscriptionQuotaUnverifiedIdentityCostNotExact(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	group := quotaGroup{ID: 4, Name: "codex", ChannelID: "codex", ConnectionType: "subscription", Enabled: true,
		Credentials: []quotaCredential{
			{ID: 7, Mask: "m-7", Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000,
				ResetCredits: i64(0), Windows: weeklyCostWindow("1000")},
			{ID: 0, Mask: "unknown-placeholder", Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000,
				ResetCredits: i64(0), Windows: weeklyCostWindow("500")},
		}}
	f := newQuotaFixture(t, group)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)

	if got := fieldInt(t, doc, "inventory", "unverified_identity_records"); got != 1 {
		t.Fatalf("unverified_identity_records = %d, want 1", got)
	}
	if !fieldBool(t, doc, "inventory", "cost_complete") {
		t.Fatalf("every record was read and every detail succeeded: %#v", mapField(t, doc, "inventory"))
	}
	if !fieldBool(t, doc, "estimated_cost", "complete") {
		t.Fatalf("cost coverage is complete; only the account interpretation is unproven: %#v", mapField(t, doc, "estimated_cost"))
	}
	if got := fieldString(t, doc, "estimated_cost", "identity_basis"); got != "unverified_records" {
		t.Fatalf("identity_basis = %q, want unverified_records", got)
	}
	if got := fieldInt(t, doc, "estimated_cost", "unverified_identity_records"); got != 1 {
		t.Fatalf("cost block unverified_identity_records = %d, want 1", got)
	}
	row := costRow(t, doc, "7d")
	if got := row["estimated_reference_cost_nano_usd"]; got != "1500" {
		t.Fatalf("7d cost = %v, want 1500 (the exact record sum)", got)
	}
	if row["record_sum_exact"] != true {
		t.Fatalf("the record sum is arithmetically exact: %#v", row)
	}
	if row["identity_unverified"] != true {
		t.Fatalf("the unverified record must be visible on the row: %#v", row)
	}
	if row["identity_ambiguity"] != false {
		t.Fatalf("an id-less record is not a mask collision: %#v", row)
	}
	if row["exact"] != false {
		t.Fatalf("distinct-account exactness is unproven: %#v", row)
	}
	requireKeyAbsent(t, row, "distinct_account_lower_bound_nano_usd")
}

// A mask collision keeps the existing bound semantics: the record sum and its
// lower bound stay, record_sum_exact is true, exact is false.
func TestSubscriptionQuotaCollisionCostKeepsBoundNotExact(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	g4 := quotaGroup{ID: 4, Name: "codex", ChannelID: "codex", ConnectionType: "subscription", Enabled: true,
		Credentials: []quotaCredential{{ID: 611, Mask: "a***@example.test", Status: "active",
			AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(1), Windows: weeklyCostWindow("100")}}}
	g5 := quotaGroup{ID: 5, Name: "codex-2", ChannelID: "codex", ConnectionType: "subscription", Enabled: true,
		Credentials: []quotaCredential{{ID: 612, Mask: "a***@example.test", Status: "active",
			AuthState: "ready", ObservedAtMS: 1796250000000, ResetCredits: i64(1), Windows: weeklyCostWindow("200")}}}
	f := newQuotaFixture(t, g4, g5)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)

	row := costRow(t, doc, "7d")
	if got := row["estimated_reference_cost_nano_usd"]; got != "300" {
		t.Fatalf("7d cost = %v, want 300 (both records)", got)
	}
	if row["record_sum_exact"] != true || row["identity_ambiguity"] != true || row["exact"] != false {
		t.Fatalf("7d row = %#v, want record_sum_exact=true identity_ambiguity=true exact=false", row)
	}
	if got := row["distinct_account_lower_bound_nano_usd"]; got != "200" {
		t.Fatalf("distinct-account lower bound = %v, want 200 (max of the collision cluster)", got)
	}
	if row["scope_complete"] != true {
		t.Fatalf("the inventory was fully read: %#v", row)
	}
}

// The full, unambiguous inventory is the one case that may claim both complete
// cost coverage and exactness.
func TestSubscriptionQuotaCompleteInventoryCostIsExact(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	group := quotaGroup{ID: 4, Name: "codex", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for i, cost := range []string{"10", "20", "30"} {
		group.Credentials = append(group.Credentials, quotaCredential{ID: uint64(101 + i), Mask: "m-" + itoa(101+i),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(0),
			Windows: weeklyCostWindow(cost)})
	}
	f := newQuotaFixture(t, group)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)

	if !fieldBool(t, doc, "inventory", "complete") || !fieldBool(t, doc, "inventory", "cost_complete") {
		t.Fatalf("inventory = %#v, want complete and cost_complete", mapField(t, doc, "inventory"))
	}
	if !fieldBool(t, doc, "estimated_cost", "complete") || !fieldBool(t, doc, "estimated_cost", "scope_complete") ||
		!fieldBool(t, doc, "estimated_cost", "detail_complete") {
		t.Fatalf("cost block = %#v, want complete", mapField(t, doc, "estimated_cost"))
	}
	if got := fieldString(t, doc, "estimated_cost", "identity_basis"); got != "record_exact" {
		t.Fatalf("identity_basis = %q, want record_exact", got)
	}
	row := costRow(t, doc, "7d")
	if got := row["estimated_reference_cost_nano_usd"]; got != "60" {
		t.Fatalf("7d cost = %v, want 60", got)
	}
	if row["exact"] != true || row["record_sum_exact"] != true || row["scope_complete"] != true {
		t.Fatalf("7d row = %#v, want exact=true record_sum_exact=true scope_complete=true", row)
	}
	if env.Completeness == nil || env.Completeness.Partial {
		t.Fatalf("a full, unambiguous inventory is not partial: %+v", env.Completeness)
	}
}

// A real zero is an exact cost; a used window without a cost value is a gap.
// The row must keep both facts: lower_bound from the gap, and the zero in the
// account's window, never null.
func TestSubscriptionQuotaZeroCostVersusMissingCost(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	noCost := []quotaWindow{{
		ID: "primary", Label: "Session", LabelKey: "primary", Scope: "account", Unit: "percent",
		Seconds: i64(sevenDaySeconds), Used: f64(5), Limit: f64(100), Remaining: f64(95),
		ResetAtMS: i64(1796801061000), State: "available", SourceID: "codex",
	}}
	group := quotaGroup{ID: 4, Name: "codex", ChannelID: "codex", ConnectionType: "subscription", Enabled: true,
		Credentials: []quotaCredential{
			{ID: 201, Mask: "zero", Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000,
				ResetCredits: i64(0), Windows: weeklyCostWindow("0")},
			{ID: 202, Mask: "missing", Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000,
				ResetCredits: i64(0), Windows: noCost},
		}}
	f := newQuotaFixture(t, group)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)

	row := costRow(t, doc, "7d")
	if got := row["estimated_reference_cost_nano_usd"]; got != "0" {
		t.Fatalf("7d cost = %v, want 0 (the real zero is retained)", got)
	}
	if row["lower_bound"] != true || row["record_sum_exact"] != false || row["exact"] != false {
		t.Fatalf("7d row = %#v, want lower_bound=true record_sum_exact=false exact=false", row)
	}
	if got := row["accounts_with_cost"]; got != float64(1) {
		t.Fatalf("accounts_with_cost = %v, want 1 (only the real zero)", got)
	}

	var decoded SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var zeroCost *string
	for _, account := range decoded.Accounts {
		if len(account.CredentialIDs) == 1 && account.CredentialIDs[0] == 201 {
			for _, win := range account.Windows {
				if win.WindowKind == "7d" {
					zeroCost = win.EstimatedReferenceCostNanoUSD
				}
			}
		}
	}
	if zeroCost == nil || *zeroCost != "0" {
		t.Fatalf("the real zero cost was not retained on the account window: %v", zeroCost)
	}
}

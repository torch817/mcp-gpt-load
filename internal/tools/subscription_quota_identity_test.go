package tools

// Regression tests for the quota identity contract and the truncation count.
//
// The read routes expose a credential record id (`credential_id`, the global
// primary key of the credentials table) and a display mask. The mask is not an
// identity: two records with different ids can display the same mask. These
// tests pin the repair:
//   - never merge records by mask; dedupe only by credential_id;
//   - expose the identity basis, the ambiguity and the aggregate bounds;
//   - never present a known lower bound as the total omitted count at the cap;
//   - never read a page past max_credentials just to size the omitted set.
//
// They decode through map[string]any on purpose: the pre-fix payload has none
// of the identity fields, so each test fails on behaviour, not on compilation.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
)

func quotaMap(t *testing.T, env Envelope) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode quota payload: %v", err)
	}
	return doc
}

func mapField(t *testing.T, m map[string]any, path ...string) any {
	t.Helper()
	var cur any = m
	for _, key := range path {
		obj, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("%v: %q is not an object", path, key)
		}
		cur = obj[key]
	}
	return cur
}

func fieldInt(t *testing.T, m map[string]any, path ...string) int {
	t.Helper()
	v := mapField(t, m, path...)
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("%v = %#v, want a number", path, v)
	}
	return int(f)
}

func fieldString(t *testing.T, m map[string]any, path ...string) string {
	t.Helper()
	v := mapField(t, m, path...)
	s, ok := v.(string)
	if !ok {
		t.Fatalf("%v = %#v, want a string", path, v)
	}
	return s
}

func fieldBool(t *testing.T, m map[string]any, path ...string) bool {
	t.Helper()
	v := mapField(t, m, path...)
	b, ok := v.(bool)
	if !ok {
		t.Fatalf("%v = %#v, want a bool", path, v)
	}
	return b
}

func weeklyCostWindow(cost string) []quotaWindow {
	return []quotaWindow{{
		ID: "secondary", Label: "Weekly · 7d", LabelKey: "weekly", Scope: "account", Unit: "percent",
		Seconds: i64(sevenDaySeconds), Used: f64(1), Limit: f64(100), Remaining: f64(99), Utilization: f64(0.01),
		ResetAtMS: i64(1796801061000), State: "available", IsPrimary: true, SourceID: "codex",
		Usage: &quotaUsage{RequestCount: 10, TotalTokens: 1000, CostNano: cost,
			DataComplete: true, UsageComplete: true, PricingComplete: true,
			Source: "usage_stats", WindowStartMS: 1796196261000, WindowEndMS: 1796801061000},
	}}
}

// Two distinct credential records that share a display mask must stay two
// records. The pre-fix tool merged them into one account (12 -> 11), dropped
// the newer window's cost (10300 -> 10200) and still claimed complete with no
// warning. The account count and the cost are not a proven upstream-account
// total, so the payload must say so and bound it.
func TestSubscriptionQuotaMaskCollisionKeepsDistinctRecords(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	g4 := quotaGroup{ID: 4, Name: "codex", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(601); id <= 610; id++ {
		g4.Credentials = append(g4.Credentials, quotaCredential{ID: id, Mask: "m-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(1),
			Windows: weeklyCostWindow("1000")})
	}
	g4.Credentials = append(g4.Credentials, quotaCredential{ID: 611, Mask: "a***@example.test",
		Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(1),
		Windows: weeklyCostWindow("100")})
	g5 := quotaGroup{ID: 5, Name: "codex-2", ChannelID: "codex", ConnectionType: "subscription", Enabled: true,
		Credentials: []quotaCredential{{ID: 612, Mask: "a***@example.test", Status: "active", AuthState: "ready",
			ObservedAtMS: 1796250000000, ResetCredits: i64(1), Windows: weeklyCostWindow("200")}}}
	f := newQuotaFixture(t, g4, g5)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)

	if got := fieldInt(t, doc, "inventory", "observed_memberships"); got != 12 {
		t.Fatalf("observed_memberships = %d, want 12 credential rows", got)
	}
	if got := fieldInt(t, doc, "inventory", "credential_records"); got != 12 {
		t.Fatalf("credential_records = %d, want 12 distinct credential ids", got)
	}
	if got := fieldInt(t, doc, "inventory", "accounts_deduplicated"); got != 12 {
		t.Fatalf("accounts_deduplicated = %d, want 12 (one per proven record, never mask-merged)", got)
	}
	if got := fieldString(t, doc, "inventory", "identity_source"); got != "credential_id" {
		t.Fatalf("identity_source = %q, want credential_id", got)
	}
	if !fieldBool(t, doc, "inventory", "identity_ambiguity") {
		t.Fatalf("a shared display mask was not reported as identity ambiguity: %#v", mapField(t, doc, "inventory"))
	}
	if got := fieldInt(t, doc, "inventory", "identity_ambiguity_clusters"); got != 1 {
		t.Fatalf("identity_ambiguity_clusters = %d, want 1", got)
	}
	if got := fieldInt(t, doc, "inventory", "identity_ambiguity_records"); got != 2 {
		t.Fatalf("identity_ambiguity_records = %d, want 2", got)
	}
	if !fieldBool(t, doc, "inventory", "distinct_record_count_exact") {
		t.Fatalf("all 12 records have a credential_id, so the record count is exact: %#v", mapField(t, doc, "inventory"))
	}
	if got := fieldInt(t, doc, "inventory", "distinct_accounts_lower_bound"); got != 11 {
		t.Fatalf("distinct_accounts_lower_bound = %d, want 11", got)
	}
	if got := fieldInt(t, doc, "inventory", "distinct_accounts_upper_bound"); got != 12 {
		t.Fatalf("distinct_accounts_upper_bound = %d, want 12", got)
	}
	if !fieldBool(t, doc, "inventory", "complete") {
		t.Fatalf("the read itself was complete; only identity is ambiguous: %#v", mapField(t, doc, "inventory"))
	}
	if env.Completeness == nil || !env.Completeness.Partial {
		t.Fatalf("the envelope must say partial when the account aggregate is bounded, not exact: %+v", env.Completeness)
	}

	// The accounts list keeps both records and points at the collision without
	// emitting the mask itself.
	var collided []map[string]any
	for _, raw := range mapField(t, doc, "accounts").([]any) {
		account := raw.(map[string]any)
		ids := account["credential_ids"].([]any)
		for _, id := range ids {
			if id.(float64) == 611 || id.(float64) == 612 {
				collided = append(collided, account)
			}
		}
	}
	if len(collided) != 2 {
		t.Fatalf("colliding records = %d accounts, want 2: %#v", len(collided), mapField(t, doc, "accounts"))
	}
	for _, account := range collided {
		if !account["identity_verified"].(bool) {
			t.Fatalf("credential id is a proven record identity: %#v", account)
		}
		if !account["identity_ambiguous"].(bool) {
			t.Fatalf("colliding account not marked ambiguous: %#v", account)
		}
		others := account["same_display_as_credential_ids"].([]any)
		if len(others) != 1 {
			t.Fatalf("same_display_as_credential_ids = %v, want the other id", others)
		}
	}

	seven := windowRow(t, doc, "7d")
	if got := seven["estimated_reference_cost_nano_usd"]; got != "10300" {
		t.Fatalf("7d cost = %v, want 10300 (the sum over 12 records)", got)
	}
	if seven["lower_bound"] != false {
		t.Fatalf("no record is missing a cost value, so lower_bound must stay false: %#v", seven)
	}
	if seven["exact"] != false || seven["identity_ambiguity"] != true {
		t.Fatalf("7d cost must not claim exactness across an unproven identity: %#v", seven)
	}
	if got := seven["distinct_account_lower_bound_nano_usd"]; got != "10200" {
		t.Fatalf("distinct-account cost lower bound = %v, want 10200 (10x1000 + max(100,200) if the collision is one account)", got)
	}
	if got := seven["accounts_with_used"]; got != float64(12) {
		t.Fatalf("7d accounts_with_used = %v, want 12 records", got)
	}

	raw := string(env.RawData())
	if strings.Contains(raw, "a***@example.test") {
		t.Fatal("payload leaked the display mask; expose only ids and flags")
	}
	for _, account := range collided {
		warnings := strings.ToLower(strings.Join(anyStrings(account["warnings"]), " "))
		if !strings.Contains(warnings, "identity") && !strings.Contains(warnings, "mask") {
			t.Fatalf("collision produced no identity warning: %v", account["warnings"])
		}
	}
}

// A shared credential_id is a proven identity: one record listed in two groups
// stays one account, with both memberships retained. This is the only merge the
// documented routes justify.
func TestSubscriptionQuotaSharedCredentialIDAcrossGroupsIsOneRecord(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	g4 := quotaGroup{ID: 4, Name: "codex", ChannelID: "codex", ConnectionType: "subscription", Enabled: true,
		Credentials: []quotaCredential{{ID: 15, Mask: "mask-15", Status: "active", AuthState: "ready",
			ObservedAtMS: 1796240000000, ResetCredits: i64(1), Windows: weeklyCostWindow("1000")}}}
	g5 := quotaGroup{ID: 5, Name: "codex-2", ChannelID: "codex", ConnectionType: "subscription", Enabled: true,
		Credentials: []quotaCredential{{ID: 15, Mask: "mask-15", Status: "active", AuthState: "ready",
			ObservedAtMS: 1796240000000, ResetCredits: i64(1), Windows: weeklyCostWindow("1000")}}}
	f := newQuotaFixture(t, g4, g5)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)
	if got := fieldInt(t, doc, "inventory", "observed_memberships"); got != 2 {
		t.Fatalf("observed_memberships = %d, want both group memberships", got)
	}
	if got := fieldInt(t, doc, "inventory", "credential_records"); got != 1 {
		t.Fatalf("credential_records = %d, want 1 shared record", got)
	}
	accounts := mapField(t, doc, "accounts").([]any)
	if len(accounts) != 1 {
		t.Fatalf("accounts = %d, want 1 merged by proven credential id", len(accounts))
	}
	account := accounts[0].(map[string]any)
	if groups := account["group_ids"].([]any); len(groups) != 2 {
		t.Fatalf("group_ids = %v, want both memberships retained", groups)
	}
	if ambiguous, _ := account["identity_ambiguous"].(bool); ambiguous {
		t.Fatalf("an identical credential id is not ambiguous: %#v", account)
	}
	if !account["identity_verified"].(bool) {
		t.Fatalf("shared credential id not marked verified: %#v", account)
	}
}

// A missing credential id is not an identity. The record stays separate, and
// the count must not claim to be exact.
func TestSubscriptionQuotaUnverifiedCredentialIDBreaksExactness(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	group := quotaGroup{ID: 4, Name: "codex", ChannelID: "codex", ConnectionType: "subscription", Enabled: true,
		Credentials: []quotaCredential{
			{ID: 7, Mask: "m-7", Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000,
				ResetCredits: i64(0), Windows: weeklyCostWindow("1000")},
			{ID: 0, Mask: "unknown-placeholder", Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000,
				ResetCredits: i64(0), Windows: weeklyCostWindow("1000")},
		}}
	f := newQuotaFixture(t, group)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)
	if got := fieldInt(t, doc, "inventory", "unverified_identity_records"); got != 1 {
		t.Fatalf("unverified_identity_records = %d, want 1", got)
	}
	if fieldBool(t, doc, "inventory", "distinct_record_count_exact") {
		t.Fatalf("a record without a credential id cannot support an exact record count: %#v", mapField(t, doc, "inventory"))
	}
	accounts := mapField(t, doc, "accounts").([]any)
	if len(accounts) != 2 {
		t.Fatalf("accounts = %d, want the two records kept apart", len(accounts))
	}
	var unverified int
	for _, raw := range accounts {
		if !raw.(map[string]any)["identity_verified"].(bool) {
			unverified++
		}
	}
	if unverified != 1 {
		t.Fatalf("unverified accounts = %d, want 1", unverified)
	}
}

// At max_credentials the tool knows how many records it did not read inside the
// group where it stopped, and that later groups were not read at all. It does
// not know their size, so the total is null with a lower bound: never the
// partial 15 dressed up as the omitted total, and never a read past the cap.
func TestSubscriptionQuotaCapOmittedTotalIsUnknownWithLowerBound(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	g4 := quotaGroup{ID: 4, Name: "g4", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(1401); id < 1461; id++ {
		g4.Credentials = append(g4.Credentials, quotaCredential{ID: id, Mask: "m-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(0),
			Windows: weeklyCostWindow("1000")})
	}
	g5 := quotaGroup{ID: 5, Name: "g5", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(1501); id < 1541; id++ {
		g5.Credentials = append(g5.Credentials, quotaCredential{ID: id, Mask: "m-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(0),
			Windows: weeklyCostWindow("1000")})
	}
	f := newQuotaFixture(t, g4, g5)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{MaxCredentials: 45, IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)
	inv := mapField(t, doc, "inventory").(map[string]any)
	if got := fieldInt(t, doc, "inventory", "credentials_observed"); got != 45 {
		t.Fatalf("credentials_observed = %d, want the cap 45", got)
	}
	omitted, present := inv["omitted_credentials"]
	if !present {
		t.Fatal("omitted_credentials key is missing; an unknown total must be an explicit null")
	}
	if omitted != nil {
		t.Fatalf("omitted_credentials = %v, want null: 15 is only the unread remainder of group 4, not the total", omitted)
	}
	if got := fieldInt(t, doc, "inventory", "omitted_credentials_lower_bound"); got != 15 {
		t.Fatalf("omitted_credentials_lower_bound = %d, want 15", got)
	}
	if fieldBool(t, doc, "inventory", "omitted_credentials_complete") {
		t.Fatal("an unknown omitted total cannot be complete")
	}
	if got := fieldInt(t, doc, "inventory", "unread_groups"); got != 1 {
		t.Fatalf("unread_groups = %d, want 1 (group 5)", got)
	}
	if !fieldBool(t, doc, "inventory", "credentials_truncated") {
		t.Fatalf("credentials_truncated = %#v, want true", mapField(t, doc, "inventory", "credentials_truncated"))
	}
	reasons := strings.ToLower(strings.Join(anyStrings(inv["partial_reasons"]), " "))
	if !strings.Contains(reasons, "unknown") {
		t.Fatalf("partial reason does not state that the total is unknown: %v", inv["partial_reasons"])
	}
}

// Reaching the cap exactly at a page boundary must not fetch the next group's
// page: the cap is a read budget, not a suggestion.
func TestSubscriptionQuotaCapDoesNotReadPastTheCap(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	g4 := quotaGroup{ID: 4, Name: "g4", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(2001); id < 2041; id++ {
		g4.Credentials = append(g4.Credentials, quotaCredential{ID: id, Mask: "m-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(0),
			Windows: weeklyCostWindow("1000")})
	}
	g5 := quotaGroup{ID: 5, Name: "g5", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(2101); id < 2141; id++ {
		g5.Credentials = append(g5.Credentials, quotaCredential{ID: id, Mask: "m-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(0),
			Windows: weeklyCostWindow("1000")})
	}
	f := newQuotaFixture(t, g4, g5)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{MaxCredentials: 40, IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	doc := quotaMap(t, env)
	if got := fieldInt(t, doc, "inventory", "credentials_observed"); got != 40 {
		t.Fatalf("credentials_observed = %d, want 40", got)
	}
	for _, page := range f.pages() {
		if strings.HasPrefix(page, "5:") {
			t.Fatalf("read past max_credentials: fixture saw %v", f.pages())
		}
	}
	inv := mapField(t, doc, "inventory").(map[string]any)
	if inv["omitted_credentials"] != nil {
		t.Fatalf("omitted_credentials = %v, want null", inv["omitted_credentials"])
	}
	if got := fieldInt(t, doc, "inventory", "omitted_credentials_lower_bound"); got != 0 {
		t.Fatalf("omitted_credentials_lower_bound = %d, want 0 (group 4 was fully read)", got)
	}
	if got := fieldInt(t, doc, "inventory", "unread_groups"); got != 1 {
		t.Fatalf("unread_groups = %d, want 1", got)
	}
}

func windowRow(t *testing.T, doc map[string]any, kind string) map[string]any {
	t.Helper()
	for _, raw := range mapField(t, doc, "estimated_cost", "by_window").([]any) {
		row := raw.(map[string]any)
		if row["window_kind"] == kind {
			return row
		}
	}
	t.Fatalf("no %s row in estimated_cost.by_window", kind)
	return nil
}

func anyStrings(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

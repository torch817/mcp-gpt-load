package tools

// Regression tests for the subscription quota read path. Each test names the
// documented invariant and fails on the pre-fix tree.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/torch817/mcp-gpt-load/internal/config"
	"github.com/torch817/mcp-gpt-load/internal/fakeapi"
)

const (
	fiveHourSeconds = int64(18000)
	sevenDaySeconds = int64(604800)
)

func f64(v float64) *float64 { return &v }
func i64(v int64) *int64     { return &v }

// quotaScenario is the live shape that produced the report: one subscription
// group with 11 credentials, while the home widget shows only four accounts.
// Credential 12 has a single window whose upstream id is "primary" and whose
// label_key is "session" but whose window_seconds is 604800 (seven days).
func quotaScenario(t *testing.T) *quotaFixture {
	windows7d := func(cost string) []quotaWindow {
		return []quotaWindow{{
			ID: "secondary", Label: "Weekly · 7d", LabelKey: "weekly", Scope: "account", Unit: "percent",
			Seconds: i64(sevenDaySeconds), Used: f64(3), Limit: f64(100), Remaining: f64(97), Utilization: f64(0.03),
			ResetAtMS: i64(1796801061000), State: "available", IsPrimary: true, SourceID: "codex",
			Usage: &quotaUsage{RequestCount: 70, TotalTokens: 7_000_000, CostNano: cost,
				DataComplete: true, UsageComplete: true, PricingComplete: true,
				Source: "usage_stats", WindowStartMS: 1796196261000, WindowEndMS: 1796801061000},
		}}
	}
	group := quotaGroup{ID: 4, Name: "codex", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(5); id <= 15; id++ {
		c := quotaCredential{
			ID: id, Mask: "mask-" + itoa(int(id)), Status: "active", AuthState: "ready",
			PlanType: "pro", Email: quotaEmail, ObservedAtMS: 1796240000000,
			ResetCredits: i64(1), Windows: windows7d("1000000000"),
		}
		if id == 12 {
			c.Windows = []quotaWindow{{
				ID: "primary", Label: "Session · 7d", LabelKey: "session", Scope: "account", Unit: "percent",
				Seconds: i64(sevenDaySeconds), Used: f64(2), Limit: f64(100), Remaining: f64(98), Utilization: f64(0.02),
				ResetAtMS: i64(1796799925000), State: "available", IsPrimary: true, SourceID: "codex",
				Usage: &quotaUsage{RequestCount: 73, TotalTokens: 6_974_351, CostNano: "1448418800",
					DataComplete: true, UsageComplete: true, PricingComplete: true,
					Source: "usage_stats", WindowStartMS: 1796195125000, WindowEndMS: 1796799925000},
			}}
		}
		group.Credentials = append(group.Credentials, c)
	}
	// A subscription credential with a five-hour window, and an api_key group
	// that must never enter the subscription inventory.
	group.Credentials[0].Windows = append(group.Credentials[0].Windows, quotaWindow{
		ID: "primary", Label: "Session · 5h", LabelKey: "session", Scope: "account", Unit: "percent",
		Seconds: i64(fiveHourSeconds), Used: f64(6), Limit: f64(100), Remaining: f64(94), Utilization: f64(0.06),
		ResetAtMS: i64(1796257086000), State: "available", SourceID: "codex",
		Usage: &quotaUsage{RequestCount: 33, TotalTokens: 3_264_119, CostNano: "472434800",
			DataComplete: true, UsageComplete: true, PricingComplete: true,
			Source: "usage_stats", WindowStartMS: 1796239086000, WindowEndMS: 1796257086000},
	})
	apiKeyGroup := quotaGroup{ID: 1, Name: "legacy", ChannelID: "openai", ConnectionType: "api_key", Enabled: true,
		Credentials: []quotaCredential{{ID: 1, Mask: "sk-key-1", Status: "active", Email: quotaEmail}}}
	return newQuotaFixture(t, group, apiKeyGroup)
}

// The home tool must not present a four-account widget as the subscription
// inventory, and must not pass account e-mail or proxy payload through.
func TestSubscriptionAccountsMarksHomeSubsetAndRedacts(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.use(t, h)

	env, err := h.api.subscriptionAccounts(h.ctx(), InstanceIn{})
	if err != nil {
		t.Fatalf("subscription_accounts: %v", err)
	}
	var doc struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(doc.Items) != 4 {
		t.Fatalf("fixture precondition: home items = %d, want 4", len(doc.Items))
	}
	if env.Completeness == nil {
		t.Fatal("subscription_accounts returned no completeness: a capped home widget is presented as the full account list")
	}
	if !env.Completeness.Partial || !env.Completeness.Truncated {
		t.Fatalf("completeness = %+v, want partial and truncated for a top-4 home widget", *env.Completeness)
	}
	if !strings.Contains(strings.Join(env.Warnings, " "), "gptload_subscription_quota") {
		t.Fatalf("warnings do not point at the complete inventory tool: %v", env.Warnings)
	}
	raw := string(env.RawData())
	if strings.Contains(raw, quotaEmail) || strings.Contains(raw, `"email"`) {
		t.Fatalf("home payload still carries an account e-mail: %s", raw)
	}
	if strings.Contains(raw, `"proxy"`) {
		t.Fatalf("home payload still carries a proxy view: %s", raw)
	}
}

// The complete tool must return the whole paginated inventory, not the home
// subset, and deduplicate one account that appears in two groups.
func TestSubscriptionQuotaReturnsCompleteInventory(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	// The same credential secret (mask) in a second subscription group is one
	// account, not two.
	f.groups = append(f.groups, quotaGroup{ID: 5, Name: "codex-2", ChannelID: "codex", ConnectionType: "subscription", Enabled: true,
		Credentials: []quotaCredential{{ID: 15, Mask: "mask-15", Status: "active", AuthState: "ready",
			PlanType: "pro", Email: quotaEmail, ObservedAtMS: 1796240000000, ResetCredits: i64(1),
			Windows: quotaScenarioCred15Windows()}}})
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Inventory.CredentialsObserved != 12 {
		t.Fatalf("credentials observed = %d, want 12 (11 + duplicate in group 5)", doc.Inventory.CredentialsObserved)
	}
	if doc.Inventory.AccountsDeduplicated != 11 {
		t.Fatalf("accounts = %d, want 11 distinct accounts", doc.Inventory.AccountsDeduplicated)
	}
	for _, account := range doc.Accounts {
		if account.AvailableCredentials < len(account.CredentialIDs) {
			t.Fatalf("available credentials = %d for %v, want at least one per membership", account.AvailableCredentials, account.CredentialIDs)
		}
	}
	if !doc.Inventory.Complete || env.Completeness == nil || env.Completeness.Partial {
		t.Fatalf("inventory=%+v completeness=%+v, want a complete claim", doc.Inventory, env.Completeness)
	}
	for _, account := range doc.Accounts {
		if account.ChannelID != "codex" {
			t.Fatalf("api_key group leaked into the subscription inventory: %+v", account)
		}
		if len(account.CredentialIDs) == 2 {
			if len(account.GroupIDs) != 2 {
				t.Fatalf("duplicate account must list both groups: %+v", account)
			}
			if len(account.Windows) == 0 {
				t.Fatalf("duplicate account lost its windows: %+v", account)
			}
		}
	}
	if len(doc.Windows) == 0 {
		t.Fatal("no window aggregates returned")
	}
}

func quotaScenarioCred15Windows() []quotaWindow {
	return []quotaWindow{{
		ID: "secondary", Label: "Weekly · 7d", LabelKey: "weekly", Scope: "account", Unit: "percent",
		Seconds: i64(sevenDaySeconds), Used: f64(3), Limit: f64(100), Remaining: f64(97), Utilization: f64(0.03),
		ResetAtMS: i64(1796801061000), State: "available", IsPrimary: true, SourceID: "codex",
		Usage: &quotaUsage{RequestCount: 70, TotalTokens: 7_000_000, CostNano: "1000000000",
			DataComplete: true, UsageComplete: true, PricingComplete: true,
			Source: "usage_stats", WindowStartMS: 1796196261000, WindowEndMS: 1796801061000},
	}}
}

// A 100-request is only a wish: the configured page limit (50 in the reported
// install) wins, so the complete read must follow total_pages instead of
// assuming one page. The cap must be explicit, never a silent truncation.
func TestSubscriptionQuotaPaginatesUnderConfiguredPageLimit(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	group := quotaGroup{ID: 7, Name: "big", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(100); id < 220; id++ {
		group.Credentials = append(group.Credentials, quotaCredential{ID: id, Mask: "big-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000,
			ResetCredits: i64(0), Windows: quotaScenarioCred15Windows()})
	}
	f := newQuotaFixture(t, group)
	f.use(t, h)
	h.api.Config.Limits.MaxPageSize = 50

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Inventory.CredentialsObserved != 120 {
		t.Fatalf("observed %d credentials, want 120 across pages", doc.Inventory.CredentialsObserved)
	}
	if !doc.Inventory.Complete {
		t.Fatalf("inventory incomplete: %+v", doc.Inventory)
	}
	if doc.Inventory.CredentialPagesRead != 3 {
		t.Fatalf("pages read = %d, want 3 at page_size 50", doc.Inventory.CredentialPagesRead)
	}
	if doc.Inventory.EffectiveCredentialPageSize != 50 {
		t.Fatalf("effective page size = %d, want the configured 50", doc.Inventory.EffectiveCredentialPageSize)
	}
	pages := f.pages()
	if len(pages) != 3 || pages[0] != "7:1:50" || pages[2] != "7:3:50" {
		t.Fatalf("fixture saw pages %v, want 7:1:50, 7:2:50, 7:3:50", pages)
	}
}

// max_credentials is a hard, explicit cap: the tool refuses to call itself
// complete and reports how many credentials it did not read.
func TestSubscriptionQuotaCapIsExplicit(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	group := quotaGroup{ID: 7, Name: "big", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(100); id < 160; id++ {
		group.Credentials = append(group.Credentials, quotaCredential{ID: id, Mask: "cap-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000,
			ResetCredits: i64(0), Windows: quotaScenarioCred15Windows()})
	}
	f := newQuotaFixture(t, group)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{MaxCredentials: 45, IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Inventory.CredentialsObserved != 45 {
		t.Fatalf("observed %d, want the cap 45", doc.Inventory.CredentialsObserved)
	}
	if doc.Inventory.Complete || !doc.Inventory.CredentialsTruncated {
		t.Fatalf("inventory=%+v, want truncated and not complete", doc.Inventory)
	}
	if doc.Inventory.OmittedCredentials != nil {
		t.Fatalf("omitted = %v, want null at the cap: the unread remainder is a lower bound, not a total", *doc.Inventory.OmittedCredentials)
	}
	if doc.Inventory.OmittedCredentialsComplete {
		t.Fatal("an unknown omitted total cannot be complete")
	}
	if doc.Inventory.OmittedCredentialsLowerBound != 15 {
		t.Fatalf("omitted lower bound = %d, want 15", doc.Inventory.OmittedCredentialsLowerBound)
	}
	if len(doc.Inventory.PartialReasons) == 0 {
		t.Fatal("truncation has no partial reason")
	}
}

func boolPtr(v bool) *bool { return &v }

// Window kind comes from window_seconds. rc.67 derives label_key from the wire
// field name, so a seven-day window can arrive as id=primary, label_key=session.
// is_primary is "most utilized window", not "the five-hour window".
func TestSubscriptionQuotaNamesWindowsBySeconds(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var twelve *QuotaAccount
	for i := range doc.Accounts {
		if len(doc.Accounts[i].CredentialIDs) == 1 && doc.Accounts[i].CredentialIDs[0] == 12 {
			twelve = &doc.Accounts[i]
		}
	}
	if twelve == nil {
		t.Fatal("credential 12 missing from the inventory")
	}
	if len(twelve.Windows) != 1 {
		t.Fatalf("credential 12 windows = %d, want 1", len(twelve.Windows))
	}
	w := twelve.Windows[0]
	if w.WindowKind != "7d" || w.WindowSeconds == nil || *w.WindowSeconds != sevenDaySeconds {
		t.Fatalf("credential 12 window = %+v, want 7d by window_seconds", w)
	}
	if w.UpstreamID != "primary" || w.UpstreamLabelKey != "session" {
		t.Fatalf("upstream ids were not preserved: %+v", w)
	}
	if !w.LabelConflictsWithSeconds {
		t.Fatalf("a session label on a 604800s window was not flagged: %+v", w)
	}
	if strings.Contains(strings.ToLower(w.WindowKind), "session") {
		t.Fatalf("window kind derived from the label instead of the duration: %q", w.WindowKind)
	}
	if len(twelve.Warnings) == 0 {
		t.Fatal("the label/duration contradiction is silent")
	}
}

// An absent window, used value or cost stays null. A real zero stays zero.
func TestSubscriptionQuotaKeepsMissingValuesNull(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	group := quotaGroup{ID: 9, Name: "mixed", ChannelID: "codex", ConnectionType: "subscription", Enabled: true,
		Credentials: []quotaCredential{
			{ID: 1, Mask: "m-1", Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(0),
				Windows: []quotaWindow{
					{ID: "primary", Label: "Session", LabelKey: "session", Scope: "account", Unit: "percent",
						Seconds: nil, Used: nil, Remaining: nil, Utilization: nil, State: "unknown"},
					{ID: "secondary", Label: "Weekly", LabelKey: "weekly", Scope: "account", Unit: "percent",
						Seconds: i64(sevenDaySeconds), Used: f64(0), Limit: f64(100), Remaining: f64(100), Utilization: f64(0),
						ResetAtMS: i64(1796801061000), State: "available"},
				}},
			{ID: 2, Mask: "m-2", Status: "disabled", AuthState: "ready", ObservedAtMS: 1796240000000, NoObservation: true},
		}}
	f := newQuotaFixture(t, group)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(doc.Accounts) != 2 {
		t.Fatalf("accounts = %d, want 2", len(doc.Accounts))
	}
	var unknown, zero *QuotaWindowView
	var noWindows *QuotaAccount
	for i := range doc.Accounts {
		for j := range doc.Accounts[i].Windows {
			switch doc.Accounts[i].Windows[j].WindowKind {
			case "unknown":
				unknown = &doc.Accounts[i].Windows[j]
			case "7d":
				zero = &doc.Accounts[i].Windows[j]
			}
		}
		if len(doc.Accounts[i].Windows) == 0 {
			noWindows = &doc.Accounts[i]
		}
	}
	if unknown == nil || zero == nil {
		t.Fatalf("expected an unknown and a 7d window, got %+v", doc.Accounts)
	}
	if unknown.WindowSeconds != nil || unknown.UsedPercent != nil || unknown.RemainingPercent != nil {
		t.Fatalf("unknown window invented values: %+v", unknown)
	}
	if !strings.Contains(string(env.RawData()), `"window_seconds":null`) {
		t.Fatalf("an unknown window omitted window_seconds instead of sending null: %s", env.RawData())
	}
	if zero.UsedPercent == nil || *zero.UsedPercent != 0 {
		t.Fatalf("a real zero was turned into missing: %+v", zero)
	}
	if noWindows == nil {
		t.Fatal("an account without an observation disappeared from the inventory")
	}
	if noWindows.ResetCreditsAvailable != nil {
		t.Fatalf("absent reset credits became %v", *noWindows.ResetCreditsAvailable)
	}
	// The absent-window account still counts in the denominator.
	for _, row := range doc.Windows {
		if row.AccountsTotal != 2 {
			t.Fatalf("window %q accounts_total=%d, want 2 including the account with no data", row.WindowKind, row.AccountsTotal)
		}
		if row.AccountsWithUsed == row.AccountsTotal {
			t.Fatalf("window %q claims full coverage for a missing window", row.WindowKind)
		}
	}
}

// Estimated reference cost is reported per window, in native nano-USD, with
// its coverage; 5h and 7d overlap and must never be added together.
func TestSubscriptionQuotaCostIsPerWindowAndNotBilled(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Cost.Unit != "nano_usd" || doc.Cost.Currency != "USD" || doc.Cost.Basis != "estimated_reference_cost" {
		t.Fatalf("cost units not preserved: %+v", doc.Cost)
	}
	if !strings.Contains(doc.Cost.BilledAPICost, "not_derived") {
		t.Fatalf("billed API cost is not separated: %q", doc.Cost.BilledAPICost)
	}
	rows := map[string]QuotaWindowCost{}
	for _, row := range doc.Cost.ByWindow {
		rows[row.WindowKind] = row
	}
	five, seven := rows["5h"], rows["7d"]
	if five.WindowSeconds == nil || *five.WindowSeconds != fiveHourSeconds {
		t.Fatalf("5h cost row missing: %+v", doc.Cost.ByWindow)
	}
	if five.EstimatedReferenceCostNanoUSD != "472434800" {
		t.Fatalf("5h cost = %s, want 472434800", five.EstimatedReferenceCostNanoUSD)
	}
	if seven.EstimatedReferenceCostNanoUSD != "11448418800" {
		t.Fatalf("7d cost = %s, want 11448418800", seven.EstimatedReferenceCostNanoUSD)
	}
	if five.AccountsWithCost != 1 || seven.AccountsWithCost != 11 {
		t.Fatalf("cost coverage = 5h:%d 7d:%d, want 1 and 11", five.AccountsWithCost, seven.AccountsWithCost)
	}
	for _, row := range doc.Windows {
		if row.EstimatedReferenceCostNanoUSD != rows[row.WindowKind].EstimatedReferenceCostNanoUSD {
			t.Fatalf("window rollup cost and cost row disagree: %+v vs %+v", row, rows[row.WindowKind])
		}
	}
	raw := string(env.RawData())
	for _, forbidden := range []string{"total_estimated_cost", "grand_total", "billed_api_cost_nano_usd"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("payload invents a combined cost field %q: %s", forbidden, raw)
		}
	}
}

// A failed page is a gap: the tool keeps what it read and refuses to claim a
// complete inventory.
func TestSubscriptionQuotaFailedPageIsPartial(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	group := quotaGroup{ID: 7, Name: "big", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(100); id < 220; id++ {
		group.Credentials = append(group.Credentials, quotaCredential{ID: id, Mask: "fail-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000,
			ResetCredits: i64(0), Windows: quotaScenarioCred15Windows()})
	}
	f := newQuotaFixture(t, group)
	f.failCredPage["7:2"] = 503
	f.use(t, h)
	h.api.Config.Limits.MaxPageSize = 50

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Inventory.Complete {
		t.Fatalf("a failed page was reported as complete: %+v", doc.Inventory)
	}
	if doc.Inventory.CredentialsObserved != 50 {
		t.Fatalf("observed %d after the page-1 only read, want 50", doc.Inventory.CredentialsObserved)
	}
	if len(doc.Inventory.FailedReads) == 0 || !strings.Contains(strings.Join(doc.Inventory.FailedReads, " "), "page 2") {
		t.Fatalf("failed read not reported: %+v", doc.Inventory.FailedReads)
	}
	if env.Completeness == nil || !env.Completeness.Partial {
		t.Fatalf("envelope completeness = %+v, want partial", env.Completeness)
	}
}

// Upstream metadata is validated: a total that does not match the collected
// items is a count mismatch, never a quiet success.
func TestSubscriptionQuotaCountMismatchIsPartial(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.totalOverride[4] = 13 // upstream claims 13, returns 11
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Inventory.Complete {
		t.Fatalf("count mismatch reported as complete: %+v", doc.Inventory)
	}
	if len(doc.Inventory.CountMismatches) == 0 {
		t.Fatalf("no count mismatch recorded: %+v", doc.Inventory)
	}
}

// A server-side page-size clamp is detected from the returned pagination and
// followed, not assumed away.
func TestSubscriptionQuotaDetectsEffectivePageSize(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	group := quotaGroup{ID: 7, Name: "big", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(100); id < 220; id++ {
		group.Credentials = append(group.Credentials, quotaCredential{ID: id, Mask: "clamp-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000,
			ResetCredits: i64(0), Windows: quotaScenarioCred15Windows()})
	}
	f := newQuotaFixture(t, group)
	f.credPageCap = 50 // upstream honours 100 but reports 50; the loop must follow total_pages
	f.use(t, h)
	h.api.Config.Limits.MaxPageSize = 100

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Inventory.CredentialsObserved != 120 {
		t.Fatalf("observed %d, want 120 following the clamped pages", doc.Inventory.CredentialsObserved)
	}
	if len(doc.Inventory.PageSizeMismatches) == 0 {
		t.Fatalf("a reported page_size of 50 against a requested 100 was not noticed: %+v", doc.Inventory)
	}
	if !doc.Inventory.Complete {
		t.Fatalf("the inventory was fully read, yet reported partial: %+v", doc.Inventory)
	}
}

// A failed detail read means the estimated cost for that account is unknown;
// the percentage inventory is intact, but the envelope cannot claim a complete
// answer.
func TestSubscriptionQuotaDetailFailureLowersCostCoverage(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.failDetail[7] = 500
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !doc.Inventory.Complete {
		t.Fatalf("the list inventory is complete; only cost is missing: %+v", doc.Inventory)
	}
	if env.Completeness == nil || !env.Completeness.Partial {
		t.Fatalf("completeness = %+v, want partial because one cost read failed", env.Completeness)
	}
	for _, row := range doc.Cost.ByWindow {
		if row.WindowKind == "7d" && row.AccountsWithCost != 10 {
			t.Fatalf("7d cost accounts = %d, want 10 after one failed detail read", row.AccountsWithCost)
		}
	}
}

// Explicitly naming an api_key group must not smuggle it into the subscription
// inventory.
func TestSubscriptionQuotaMixedChannelsAreExcluded(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{GroupIDs: []uint64{1, 4}, IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Inventory.CredentialsObserved != 11 {
		t.Fatalf("observed %d, want only the 11 subscription credentials", doc.Inventory.CredentialsObserved)
	}
	if len(doc.Inventory.ExcludedGroupIDs) != 1 || doc.Inventory.ExcludedGroupIDs[0] != 1 {
		t.Fatalf("excluded groups = %v, want [1]", doc.Inventory.ExcludedGroupIDs)
	}
	for _, account := range doc.Accounts {
		if account.ChannelID != "codex" {
			t.Fatalf("api_key account leaked: %+v", account)
		}
	}
}

// A credential collection page must not be reported as complete data.
func TestCredentialsListMarksPageTruncation(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	group := quotaGroup{ID: 7, Name: "big", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(100); id < 220; id++ {
		group.Credentials = append(group.Credentials, quotaCredential{ID: id, Mask: "page-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(0)})
	}
	f := newQuotaFixture(t, group)
	f.use(t, h)
	h.api.Config.Limits.MaxPageSize = 50

	first, err := h.api.credentialsList(h.ctx(), CredentialsListIn{GroupID: 7, Page: 1, PageSize: 50})
	if err != nil {
		t.Fatalf("credentials_list: %v", err)
	}
	if first.Completeness == nil || !first.Completeness.Truncated || !first.Completeness.Partial {
		t.Fatalf("page 1 of 3 completeness = %+v, want truncated and partial", first.Completeness)
	}
	if first.Completeness.Records != 50 {
		t.Fatalf("records = %d, want 50", first.Completeness.Records)
	}
	if !strings.Contains(strings.Join(first.Completeness.DataQuality, " "), "page 1") {
		t.Fatalf("page position is not stated: %+v", first.Completeness.DataQuality)
	}

	last, err := h.api.credentialsList(h.ctx(), CredentialsListIn{GroupID: 7, Page: 3, PageSize: 50})
	if err != nil {
		t.Fatalf("credentials_list page 3: %v", err)
	}
	if last.Completeness == nil || last.Completeness.Truncated {
		t.Fatalf("the last page was reported as truncated: %+v", last.Completeness)
	}
}

// A reported page size that differs from the request is a fact the caller must
// see; it is not silently accepted.
func TestCredentialsListReportsEffectivePageSize(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	group := quotaGroup{ID: 7, Name: "big", ChannelID: "codex", ConnectionType: "subscription", Enabled: true}
	for id := uint64(100); id < 220; id++ {
		group.Credentials = append(group.Credentials, quotaCredential{ID: id, Mask: "eff-" + itoa(int(id)),
			Status: "active", AuthState: "ready", ObservedAtMS: 1796240000000, ResetCredits: i64(0)})
	}
	f := newQuotaFixture(t, group)
	f.credPageCap = 50
	f.use(t, h)
	h.api.Config.Limits.MaxPageSize = 100

	env, err := h.api.credentialsList(h.ctx(), CredentialsListIn{GroupID: 7, Page: 1, PageSize: 100})
	if err != nil {
		t.Fatalf("credentials_list: %v", err)
	}
	if env.Pagination == nil || env.Pagination.PageSize != 50 {
		t.Fatalf("pagination = %+v, want the reported page_size 50", env.Pagination)
	}
	if !strings.Contains(strings.Join(env.Completeness.DataQuality, " "), "page_size") {
		t.Fatalf("the effective page size is not reported: %+v", env.Completeness)
	}
}

// A configured page limit between two accepted values is lowered to an
// accepted one; below the smallest accepted value it is refused locally instead
// of sending an invalid page_size upstream.
func TestCredentialsListFitsPageLimitToAcceptedValues(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.use(t, h)
	h.api.Config.Limits.MaxPageSize = 30

	env, err := h.api.credentialsList(h.ctx(), CredentialsListIn{GroupID: 4, Page: 1, PageSize: 30})
	if err != nil {
		t.Fatalf("credentials_list: %v", err)
	}
	pages := f.pages()
	if len(pages) != 1 || pages[0] != "4:1:20" {
		t.Fatalf("sent pages %v, want a single accepted page_size of 20", pages)
	}
	if env.Pagination == nil || env.Pagination.PageSize != 20 {
		t.Fatalf("pagination = %+v, want page_size 20", env.Pagination)
	}

	h.api.Config.Limits.MaxPageSize = 10
	_, err = h.api.credentialsList(h.ctx(), CredentialsListIn{GroupID: 4, Page: 1, PageSize: 10})
	mustCode(t, err, "LIMIT_EXCEEDED")
	if len(f.pages()) != 1 {
		t.Fatalf("an invalid page_size was sent upstream: %v", f.pages())
	}
}

// The group collection has the same page-versus-complete distinction.
func TestGroupsListMarksPageTruncation(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.groups = append(f.groups,
		quotaGroup{ID: 20, Name: "g20", ChannelID: "codex", ConnectionType: "subscription", Enabled: true},
		quotaGroup{ID: 21, Name: "g21", ChannelID: "codex", ConnectionType: "subscription", Enabled: true})
	f.use(t, h)

	page, err := h.api.groupsList(h.ctx(), GroupsListIn{Page: 1, PageSize: 2})
	if err != nil {
		t.Fatalf("groups_list: %v", err)
	}
	if page.Completeness == nil || !page.Completeness.Truncated {
		t.Fatalf("page 1 of 3 groups completeness = %+v, want truncated", page.Completeness)
	}
	last, err := h.api.groupsList(h.ctx(), GroupsListIn{Page: 3, PageSize: 2})
	if err != nil {
		t.Fatalf("groups_list page 3: %v", err)
	}
	if last.Completeness == nil || last.Completeness.Truncated {
		t.Fatalf("last group page reported truncated: %+v", last.Completeness)
	}
}

// The inventory is a safe DTO: ids, masks and status only. The fixture does
// return an e-mail, a proxy and a display name, so a leak would be visible.
func TestSubscriptionQuotaPayloadCarriesNoAccountIdentity(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	raw := string(env.RawData())
	for _, forbidden := range []string{quotaEmail, `"email"`, `"email_mask"`, `"proxy"`, `"display_name"`, `"account":`} {
		if i := strings.Index(raw, forbidden); i >= 0 {
			start := i - 60
			if start < 0 {
				start = 0
			}
			end := i + 120
			if end > len(raw) {
				end = len(raw)
			}
			t.Fatalf("payload leaks %q near: %s", forbidden, raw[start:end])
		}
	}
}

// Cost reads are optional; skipping them must not weaken the percentage
// inventory or invent a zero cost.
func TestSubscriptionQuotaCostCanBeSkipped(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{IncludeCost: boolPtr(false)})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Cost.Requested || doc.Cost.Complete || len(doc.Cost.ByWindow) != 0 {
		t.Fatalf("cost was skipped but reported as covered: %+v", doc.Cost)
	}
	if len(doc.Cost.PartialReasons) == 0 || !strings.Contains(strings.Join(doc.Cost.PartialReasons, " "), "not requested") {
		t.Fatalf("a skipped cost read must say why the cost block is not complete: %+v", doc.Cost)
	}
	if !doc.Inventory.Complete || doc.Inventory.CostComplete {
		t.Fatalf("inventory = %+v, want the percentage inventory complete and cost explicitly not read", doc.Inventory)
	}
	for _, account := range doc.Accounts {
		for _, w := range account.Windows {
			if w.EstimatedReferenceCostNanoUSD != nil {
				t.Fatalf("a skipped cost read produced a value: %+v", w)
			}
		}
	}
}

// The tool must be advertised as read-only next to the existing 115 names.
func TestSubscriptionQuotaToolIsRegisteredReadOnly(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	tools := listToolsInProcess(t, h)
	tool := findTool(t, tools, "gptload_subscription_quota")
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
		t.Fatalf("gptload_subscription_quota is not marked read-only: %+v", tool.Annotations)
	}
	if tool.OutputSchema == nil {
		t.Fatal("gptload_subscription_quota has no output schema")
	}
	if len(tools) != 116 {
		t.Fatalf("tools/list = %d, want the 115 existing names plus the additive quota tool", len(tools))
	}
}

// Quota history uses basis points; the tool must keep the native unit and say
// what it means, and name the window by duration.
func TestCredentialQuotaHistoryNamesWindowsAndBasisPoints(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	history := []quotaHistoryWindow{{
		Key: "codex|account|604800", ID: "primary", SourceID: "codex", Label: "Session", LabelKey: "session",
		Scope: "account", Seconds: i64(sevenDaySeconds),
		Points: []quotaHistoryPoint{{ObservedAtMS: 1796240000000, UsedBasisPoints: 250},
			{ObservedAtMS: 1796250000000, UsedBasisPoints: 0}},
	}}
	cred := quotaCredential{ID: 12, Mask: "m-12", Status: "active", AuthState: "ready",
		ObservedAtMS: 1796240000000, History: history}
	group := quotaGroup{ID: 4, Name: "codex", ChannelID: "codex", ConnectionType: "subscription",
		Enabled: true, Credentials: []quotaCredential{cred}}
	f := newQuotaFixture(t, group)
	f.use(t, h)

	env, err := h.api.credentialQuotaHistory(h.ctx(), QuotaHistoryIn{
		GroupID: 4, CredentialID: 12, FromMS: 1796000000000, ToMS: 1796300000000})
	if err != nil {
		t.Fatalf("quota history: %v", err)
	}
	var doc struct {
		Windows []struct {
			WindowSeconds *int64 `json:"window_seconds"`
			WindowKind    string `json:"window_kind"`
			Points        []struct {
				UsedBasisPoints int64    `json:"used_basis_points"`
				UsedPercent     *float64 `json:"used_percent"`
			} `json:"points"`
		} `json:"windows"`
	}
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(doc.Windows) != 1 {
		t.Fatalf("windows = %d, want 1", len(doc.Windows))
	}
	if doc.Windows[0].WindowKind != "7d" {
		t.Fatalf("window_kind = %q, want 7d from window_seconds", doc.Windows[0].WindowKind)
	}
	if len(doc.Windows[0].Points) != 2 || doc.Windows[0].Points[0].UsedBasisPoints != 250 {
		t.Fatalf("native basis points were lost: %+v", doc.Windows[0].Points)
	}
	if doc.Windows[0].Points[0].UsedPercent == nil || *doc.Windows[0].Points[0].UsedPercent != 2.5 {
		t.Fatalf("used_percent = %v, want 2.5 from 250 basis points", doc.Windows[0].Points[0].UsedPercent)
	}
	if !strings.Contains(strings.Join(env.Warnings, " "), "hundredths of a percent") {
		t.Fatalf("the unit is not explained: %v", env.Warnings)
	}
}

// Usage cost notes must not let a subscription reference estimate read as a
// billed API charge.
func TestUsageSummarySeparatesSubscriptionReferenceCost(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	out, err := h.api.usageSummary(h.ctx(), UsageFilters{FromMS: 1, ToMS: 2})
	if err != nil {
		t.Fatalf("usage_summary: %v", err)
	}
	joined := strings.Join(out.Notes, " ")
	if !strings.Contains(joined, "subscription") || !strings.Contains(joined, "not money charged") {
		t.Fatalf("usage notes do not separate subscription reference cost: %v", out.Notes)
	}
}

// End-to-end against the general fake API (not the quota fixture): the
// documented rc.67 shape of 11 credentials and a four-item home widget.
func TestSubscriptionQuotaAgainstFakeAPI(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	observation := func(cost string) *fakeapi.Observation {
		return &fakeapi.Observation{State: "fresh", ObservedAtMS: 1796240000000, PlanName: "Pro", PlanLevel: "pro",
			ResetCredits: i64(1), Windows: []fakeapi.ObservationWindow{{
				SourceID: "codex", ID: "secondary", Label: "Weekly · 7d", LabelKey: "weekly", Scope: "account",
				Unit: "percent", Seconds: i64(sevenDaySeconds), Used: f64(3), Limit: f64(100), Remaining: f64(97),
				Utilization: f64(0.03), ResetAtMS: i64(1796801061000), State: "available", IsPrimary: true,
				Usage: &fakeapi.WindowUsage{RequestCount: 70, TotalTokens: 7_000_000, CostNano: cost,
					DataComplete: true, UsageComplete: true, PricingComplete: true, Source: "usage_stats",
					WindowStartMS: 1796196261000, WindowEndMS: 1796801061000},
			}}}
	}
	group := &fakeapi.Group{ID: 4, Name: "codex", ChannelID: "codex", ConnectionType: "subscription",
		Enabled: true, Params: json.RawMessage(`{}`), Credentials: map[uint64]*fakeapi.Credential{}}
	for id := uint64(5); id <= 15; id++ {
		group.Credentials[id] = &fakeapi.Credential{ID: id, Name: "cred", Mask: "mask-" + itoa(int(id)),
			Status: "active", Weight: 1, Observation: observation("1000000000")}
	}
	h.fake.Groups[4] = group
	h.fake.HomeSubscriptionItems = []uint64{5, 6, 7, 8}

	home, err := h.api.subscriptionAccounts(h.ctx(), InstanceIn{})
	if err != nil {
		t.Fatalf("subscription_accounts: %v", err)
	}
	var homeDoc struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal(home.RawData(), &homeDoc); err != nil {
		t.Fatalf("decode home: %v", err)
	}
	if len(homeDoc.Items) != 4 || home.Completeness == nil || !home.Completeness.Partial {
		t.Fatalf("home widget = %d items, completeness %+v; want 4 and partial", len(homeDoc.Items), home.Completeness)
	}

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Inventory.CredentialsObserved != 11 || doc.Inventory.AccountsDeduplicated != 11 {
		t.Fatalf("inventory = %+v, want the 11 credentials behind the 4-item home widget", doc.Inventory)
	}
	if !doc.Inventory.Complete || !doc.Inventory.CostComplete {
		t.Fatalf("inventory = %+v, want a complete read against the fake API", doc.Inventory)
	}
	if doc.Accounts[0].PlanName != "Pro" {
		t.Fatalf("plan summary was not read: %+v", doc.Accounts[0])
	}
	if doc.Cost.ByWindow[0].EstimatedReferenceCostNanoUSD != "11000000000" {
		t.Fatalf("7d reference cost = %s, want 11000000000", doc.Cost.ByWindow[0].EstimatedReferenceCostNanoUSD)
	}
}

// The guarded destructive credential routes confirm against the mask in the
// nested rc.67 detail document; reading a flat data.mask always mismatched.
func TestCredentialDeleteConfirmsNestedDetailMask(t *testing.T) {
	h := newHarness(t, config.RoleAdmin, false)
	env, err := h.api.credentialDelete(h.ctx(), CredentialDeleteIn{GroupID: 1, CredentialID: 1, ConfirmMask: "sk-a****1"})
	if err != nil {
		t.Fatalf("delete with the live mask: %v", err)
	}
	if env.Effect != "upstream_destructive" {
		t.Fatalf("effect = %q", env.Effect)
	}
	if _, ok := h.fake.Groups[1].Credentials[1]; ok {
		t.Fatal("credential 1 still exists after a confirmed delete")
	}
	_, err = h.api.credentialDelete(h.ctx(), CredentialDeleteIn{GroupID: 1, CredentialID: 2, ConfirmMask: "wrong"})
	mustCode(t, err, "CONFIRMATION_MISMATCH")
}

// An account that has no five-hour window is not a cost gap for the five-hour
// row: the row reports coverage 10/11 and no lower bound.
func TestSubscriptionQuotaCostLowerBoundOnlyForRealGaps(t *testing.T) {
	h := newHarness(t, config.RoleObserver, false)
	f := quotaScenario(t)
	f.use(t, h)

	env, err := h.api.subscriptionQuota(h.ctx(), SubscriptionQuotaIn{})
	if err != nil {
		t.Fatalf("subscription_quota: %v", err)
	}
	var doc SubscriptionQuotaOut
	if err := json.Unmarshal(env.RawData(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, row := range doc.Cost.ByWindow {
		if row.WindowKind == "5h" {
			if row.AccountsWithUsed != 1 || row.AccountsWithCost != 1 {
				t.Fatalf("5h row = %+v, want 1 used and 1 cost", row)
			}
			if row.LowerBound {
				t.Fatalf("a missing window was reported as a cost gap: %+v", row)
			}
		}
	}
}

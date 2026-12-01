package analytics

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"
)

const usageFixture = `{
  "granularity":"hour","bucket_width_ms":3600000,"from_ms":1700000000000,"to_ms":1700003600000,
  "observed_at_ms":1700003600000,
  "summary":{"request_count":120,"success_count":114,"failure_count":6,
    "uncached_input_tokens":5000,"cache_read_tokens":100,"cache_write_5m_tokens":10,
    "cache_write_1h_tokens":2,"cache_write_unknown_tokens":0,"output_tokens":12345678,
    "total_tokens":987654321,"estimated_cost_nano_usd":"123456789012345678901",
    "usage_missing_count":3,"partial_count":2,"unpriced_request_count":4,"pricing_partial_count":1},
  "series":[{"bucket_start_ms":1700000000000,"bucket_end_ms":1700003600000,"request_count":120,
    "success_count":114,"failure_count":6,"total_tokens":987654321,"estimated_cost_nano_usd":"1"}],
  "distributions":{"group":{"tokens":{"dimension":"group","metric":"tokens","items":[
      {"group_id":1,"request_count":60,"total_tokens":100,"estimated_cost_nano_usd":"9"}],
      "other":{"request_count":10,"total_tokens":20,"estimated_cost_nano_usd":"3"}}}},
  "collection_health":{"scope":"global","dropped_total":7,"write_failure_total":1}
}`

func TestParseAndCostMath(t *testing.T) {
	u, err := Parse([]byte(usageFixture))
	if err != nil {
		t.Fatal(err)
	}
	if u.Summary.EstimatedCostNanoUSD != "123456789012345678901" {
		t.Fatalf("cost string was altered: %q", u.Summary.EstimatedCostNanoUSD)
	}
	nano, err := NanoFromString(u.Summary.EstimatedCostNanoUSD)
	if err != nil {
		t.Fatal(err)
	}
	want := new(big.Int)
	want.SetString("123456789012345678901", 10)
	if nano.Cmp(want) != 0 {
		t.Fatalf("big-int parse mismatch: %s", nano)
	}
	if got := USD(nano); got != "123456789012.345678901" {
		t.Fatalf("USD rendering = %q", got)
	}
	if got := CostUSDString("0"); got != "0.0" {
		t.Fatalf("zero rendering = %q", got)
	}
	if _, err := NanoFromString("1.5e3"); err == nil {
		t.Fatal("exponent notation must be rejected, never silently floated")
	}
}

func TestSuccessRate(t *testing.T) {
	u, _ := Parse([]byte(usageFixture))
	if got := SuccessRate(u.Summary); got != "95.00" {
		t.Fatalf("success rate = %q", got)
	}
	if got := SuccessRate(Aggregate{}); got != "n/a" {
		t.Fatalf("empty success rate = %q", got)
	}
}

func TestHealthNotesSurfaceIncompleteness(t *testing.T) {
	u, _ := Parse([]byte(usageFixture))
	notes := strings.Join(HealthNotes(u), "\n")
	for _, want := range []string{"no usage data", "partial usage", "unpriced", "partial pricing", "dropped 7 records", "write failures"} {
		if !strings.Contains(notes, want) {
			t.Errorf("health notes missing %q: %s", want, notes)
		}
	}
}

func TestCompareKeepsPrecision(t *testing.T) {
	prev := Aggregate{RequestCount: 100, SuccessCount: 90, FailureCount: 10, TotalTokens: 1000, EstimatedCostNanoUSD: "100000000000000000000"}
	cur := Aggregate{RequestCount: 150, SuccessCount: 140, FailureCount: 10, TotalTokens: 2000, EstimatedCostNanoUSD: "150000000000000000000"}
	cmp := Compare(prev, cur)
	if cmp.Requests.Percent != "50.00" {
		t.Fatalf("requests percent = %q", cmp.Requests.Percent)
	}
	if cmp.Cost.Absolute != "50000000000000000000" {
		t.Fatalf("cost delta = %q", cmp.Cost.Absolute)
	}
	if cmp.Cost.Percent != "50.00" {
		t.Fatalf("cost percent = %q", cmp.Cost.Percent)
	}
	if cmp.Failures.Percent != "0.00" {
		t.Fatalf("failures percent = %q", cmp.Failures.Percent)
	}
	zero := Compare(Aggregate{}, Aggregate{RequestCount: 5})
	if zero.Requests.Percent != "n/a" {
		t.Fatalf("division by zero must be n/a, got %q", zero.Requests.Percent)
	}
}

func TestDistributionTruthIsHonest(t *testing.T) {
	u, _ := Parse([]byte(usageFixture))
	truths := DescribeDistributions(u.Distributions)
	if len(truths) != 1 {
		t.Fatalf("expected one distribution, got %d", len(truths))
	}
	if !truths[0].OtherPresent {
		t.Fatal("other aggregate must be reported as present")
	}
	if !strings.Contains(truths[0].Interpretation, "aggregate") {
		t.Fatalf("interpretation must call Other an aggregate: %q", truths[0].Interpretation)
	}
}

func TestReportRendering(t *testing.T) {
	u, _ := Parse([]byte(usageFixture))
	report := Report{
		Instance: "prod", GeneratedAt: time.Unix(0, 0).UTC(),
		Interval: Interval{FromMS: u.FromMS, ToMS: u.ToMS},
		Usage:    u, Warnings: HealthNotes(u), Distributions: DescribeDistributions(u.Distributions),
		Comparison: &Comparison{Requests: Delta{Current: "150", Previous: "100", Absolute: "50", Percent: "50.00"}},
	}
	md := report.Markdown()
	for _, want := range []string{"# GPT Load usage report", "123456789012345678901", "123456789012.345678901", "Period over period", "Cost is an estimate"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown missing %q", want)
		}
	}
	csv, err := report.CSV()
	if err != nil {
		t.Fatal(err)
	}
	text := string(csv)
	if !strings.Contains(text, "estimated_cost_nano_usd") {
		t.Error("csv missing cost row")
	}
	js, err := report.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var round map[string]any
	if err := json.Unmarshal(js, &round); err != nil {
		t.Fatalf("report JSON invalid: %v", err)
	}
}

func TestCSVFormulaInjectionGuard(t *testing.T) {
	if got := csvGuard("=SUM(A1)"); !strings.HasPrefix(got, "'=") {
		t.Fatalf("formula not neutralized: %q", got)
	}
	for _, bad := range []string{"+cmd", "-2+3", "@import", "\t=1"} {
		if !strings.HasPrefix(csvGuard(bad), "'") {
			t.Errorf("%q was not guarded", bad)
		}
	}
	if got := csvGuard("normal"); got != "normal" {
		t.Fatalf("plain text must be untouched: %q", got)
	}
}

func TestUnknownFieldsFallBackWithoutFailing(t *testing.T) {
	raw := strings.Replace(usageFixture, `"observed_at_ms"`, `"new_field":1,"observed_at_ms"`, 1)
	if _, err := Parse([]byte(raw)); err != nil {
		t.Fatalf("a new upstream field must not break reads: %v", err)
	}
}

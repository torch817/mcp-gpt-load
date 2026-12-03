package analytics

import (
	"strings"
	"testing"
)

// --- H1: an unparsable cost string must never panic the comparison ---------

func TestReadContractCompareUnparsableCostDoesNotPanic(t *testing.T) {
	prev := Aggregate{RequestCount: 1, EstimatedCostNanoUSD: "1,5"}
	cur := Aggregate{RequestCount: 2, EstimatedCostNanoUSD: "1500.75"}

	var cmp Comparison
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("Compare panicked on an unparsable cost: %v", r)
			}
		}()
		cmp = Compare(prev, cur)
	}()

	if cmp.Cost.Note == "" {
		t.Fatalf("nano cost delta carries no parse note: %+v", cmp.Cost)
	}
	if cmp.CostUSD.Note == "" {
		t.Fatalf("USD cost delta carries no parse note: %+v", cmp.CostUSD)
	}
	if cmp.CostUSD.Absolute != "" || cmp.CostUSD.Percent != "" {
		t.Fatalf("unparsable USD delta invented a number: %+v", cmp.CostUSD)
	}
}

// --- M7: an absent cost is unknown, not zero -------------------------------

func TestReadContractAbsentCostIsNotRenderedAsZero(t *testing.T) {
	if got := CostUSDString(""); got != "" {
		t.Fatalf("CostUSDString(\"\") = %q, want empty (unknown, not zero)", got)
	}
	d := costDelta("", "")
	if d.Note == "" {
		t.Fatalf("an absent cost delta has no note: %+v", d)
	}
	if d.Absolute != "" || d.Percent != "" {
		t.Fatalf("an absent cost delta invented a number: %+v", d)
	}

	report := Report{Usage: &Usage{Summary: Aggregate{RequestCount: 1, EstimatedCostNanoUSD: ""}}}
	text := report.Markdown()
	if strings.Contains(text, "| Estimated cost (USD, estimated) | 0.0 |") ||
		strings.Contains(text, "| Estimated cost (USD, estimated) | 0.000000000 |") {
		t.Fatalf("absent cost is rendered as zero:\n%s", text)
	}
	if !strings.Contains(text, "unknown") {
		t.Fatalf("absent cost is not labelled unknown:\n%s", text)
	}
}

// --- M6: an absent summary is missing data, not observed zero traffic ------

func TestReadContractAbsentSummaryIsMissingNotZero(t *testing.T) {
	u, err := Parse([]byte(`{"from_ms":1,"to_ms":2,"series":[],"distributions":{},"collection_health":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !u.SummaryAbsent {
		t.Fatal("Parse did not record that the summary object was absent")
	}
	notes := strings.Join(HealthNotes(u), " ")
	if strings.Contains(notes, "no requests in the interval") {
		t.Fatalf("absent summary reads as observed zero traffic: %v", HealthNotes(u))
	}
	if !strings.Contains(notes, "summary") || !strings.Contains(notes, "absent") {
		t.Fatalf("absent summary is not explained: %v", HealthNotes(u))
	}
}

// --- L5: tolerant decoding must surface schema drift ------------------------

func TestReadContractParseSurfacesUnknownFieldDrift(t *testing.T) {
	u, err := Parse([]byte(`{"from_ms":1,"to_ms":2,"summary":{"request_count":1},"new_metric":7}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Drift) == 0 || !strings.Contains(strings.Join(u.Drift, " "), "new_metric") {
		t.Fatalf("unknown field drift was swallowed: %+v", u.Drift)
	}
	notes := strings.Join(HealthNotes(u), " ")
	if !strings.Contains(notes, "new_metric") || !strings.Contains(notes, "drift") {
		t.Fatalf("health notes do not mention the drift: %v", HealthNotes(u))
	}
}

// --- L4: CSV must not silently drop data-quality and distribution truth ----

func TestReadContractCSVKeepsQualityAndDistributionTruth(t *testing.T) {
	report := Report{
		Instance: "test",
		Usage:    &Usage{Summary: Aggregate{RequestCount: 1}},
		Warnings: []string{"5 requests have no usage data"},
		Notes:    []string{"cost is an estimate"},
		Distributions: []DistributionTruth{{
			Dimension: "group", Metric: "tokens", ItemCount: 5, TopLimit: 5,
			Truncated: true, OtherPresent: true, Interpretation: "not a complete list",
		}},
	}
	payload, err := report.CSV()
	if err != nil {
		t.Fatal(err)
	}
	text := string(payload)
	for _, want := range []string{"5 requests have no usage data", "distribution:group", "truncated=true", "cost is an estimate"} {
		if !strings.Contains(text, want) {
			t.Fatalf("CSV dropped %q:\n%s", want, text)
		}
	}
}

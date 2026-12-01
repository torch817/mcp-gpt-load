package analytics

// Regression test for the distribution truncation flag: a top-5 list plus the
// Other aggregate is not a complete list, so Truncated must say so.

import "testing"

func TestDistributionTruncatedWhenOtherPresent(t *testing.T) {
	items := make([]DistributionItem, 0, DistributionLimit)
	for i := 0; i < DistributionLimit; i++ {
		items = append(items, DistributionItem{})
	}
	v := DistributionViews{
		Group: map[string]Distribution{
			"tokens": {
				Dimension: "group", Metric: "tokens", Items: items,
				Other: &DistributionOther{},
			},
		},
	}
	truths := DescribeDistributions(v)
	if len(truths) != 1 {
		t.Fatalf("expected one distribution, got %d", len(truths))
	}
	if !truths[0].Truncated {
		t.Fatalf("top-%d + Other reported as a complete list", DistributionLimit)
	}
	if !truths[0].OtherPresent {
		t.Fatal("Other aggregate must be reported as present")
	}
}

package analytics

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"
)

// Interval is the UTC reporting window.
type Interval struct {
	FromMS int64 `json:"from_ms"`
	ToMS   int64 `json:"to_ms"`
}

func (i Interval) String() string {
	return time.UnixMilli(i.FromMS).UTC().Format(time.RFC3339) + " .. " +
		time.UnixMilli(i.ToMS).UTC().Format(time.RFC3339)
}

// Report is a deterministic, self-describing usage report.
type Report struct {
	Instance    string            `json:"instance"`
	GeneratedAt time.Time         `json:"generated_at"`
	Interval    Interval          `json:"interval_utc"`
	DisplayTZ   string            `json:"display_timezone"`
	Filters     map[string]string `json:"filters,omitempty"`
	// RequestedInterval is the window this server asked for. Interval is the
	// upstream echo, so a reader can see when the two disagree.
	RequestedInterval *Interval           `json:"requested_interval_utc,omitempty"`
	UpstreamVer       string              `json:"upstream_version,omitempty"`
	Usage             *Usage              `json:"usage"`
	Comparison        *Comparison         `json:"comparison,omitempty"`
	Warnings          []string            `json:"warnings,omitempty"`
	Distributions     []DistributionTruth `json:"distributions,omitempty"`
	Notes             []string            `json:"notes,omitempty"`
}

// JSON renders the report as the canonical machine form.
func (r Report) JSON() ([]byte, error) { return json.MarshalIndent(r, "", "  ") }

// Markdown renders a compact human report. Numbers are exact as received;
// rounding happens only in the percentage column.
func (r Report) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# GPT Load usage report — %s\n\n", r.Instance)
	fmt.Fprintf(&b, "- Generated: %s\n", r.GeneratedAt.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "- Interval (UTC): %s\n", r.Interval.String())
	if r.RequestedInterval != nil && *r.RequestedInterval != r.Interval {
		fmt.Fprintf(&b, "- Requested interval (UTC): %s\n", r.RequestedInterval.String())
	}
	if r.DisplayTZ != "" {
		fmt.Fprintf(&b, "- Display timezone label: %s (informational only; all timestamps are UTC)\n", r.DisplayTZ)
	}
	if r.UpstreamVer != "" {
		fmt.Fprintf(&b, "- Upstream version: %s\n", r.UpstreamVer)
	}
	if len(r.Filters) > 0 {
		keys := make([]string, 0, len(r.Filters))
		for k := range r.Filters {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, k+"="+r.Filters[k])
		}
		fmt.Fprintf(&b, "- Filters: %s\n", strings.Join(parts, ", "))
	}
	b.WriteString("\n## Summary\n\n| Metric | Value |\n|---|---|\n")
	s := r.Usage.Summary
	rows := [][2]string{
		{"Requests", fmt.Sprintf("%d", s.RequestCount)},
		{"Successes", fmt.Sprintf("%d", s.SuccessCount)},
		{"Failures", fmt.Sprintf("%d", s.FailureCount)},
		{"Success rate %", SuccessRate(s)},
		{"Uncached input tokens", fmt.Sprintf("%d", s.UncachedInputTokens)},
		{"Cache read tokens", fmt.Sprintf("%d", s.CacheReadTokens)},
		{"Cache write 5m tokens", fmt.Sprintf("%d", s.CacheWrite5MTokens)},
		{"Cache write 1h tokens", fmt.Sprintf("%d", s.CacheWrite1HTokens)},
		{"Cache write unknown tokens", fmt.Sprintf("%d", s.CacheWriteUnknownTokens)},
		{"Output tokens", fmt.Sprintf("%d", s.OutputTokens)},
		{"Total tokens", fmt.Sprintf("%d", s.TotalTokens)},
		{"Estimated cost (nano-USD)", s.EstimatedCostNanoUSD},
		{"Estimated cost (USD, estimated)", costUSDDisplay(s.EstimatedCostNanoUSD)},
		{"Usage missing", fmt.Sprintf("%d", s.UsageMissingCount)},
		{"Partial usage", fmt.Sprintf("%d", s.PartialCount)},
		{"Unpriced requests", fmt.Sprintf("%d", s.UnpricedRequestCount)},
		{"Partial pricing", fmt.Sprintf("%d", s.PricingPartialCount)},
	}
	for _, row := range rows {
		fmt.Fprintf(&b, "| %s | %s |\n", row[0], row[1])
	}
	if c := r.Comparison; c != nil {
		b.WriteString("\n## Period over period\n\n| Metric | Previous | Current | Delta | Delta % |\n|---|---|---|---|---|\n")
		rows := []struct {
			label string
			delta Delta
		}{
			{"Requests", c.Requests},
			{"Successes", c.Successes},
			{"Failures", c.Failures},
			{"Total tokens", c.Tokens},
			{"Estimated cost nano-USD", c.Cost},
			{"Estimated cost USD", c.CostUSD},
		}
		for _, row := range rows {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", row.label, row.delta.Previous, row.delta.Current, row.delta.Absolute, row.delta.Percent)
		}
	}
	if len(r.Distributions) > 0 {
		b.WriteString("\n## Distributions\n\n")
		for _, d := range r.Distributions {
			fmt.Fprintf(&b, "- %s / %s: %d items (limit %d, truncated=%t, other aggregate present=%t). %s\n",
				d.Dimension, d.Metric, d.ItemCount, d.TopLimit, d.Truncated, d.OtherPresent, d.Interpretation)
		}
	}
	if len(r.Warnings) > 0 {
		b.WriteString("\n## Data quality\n\n")
		for _, w := range r.Warnings {
			fmt.Fprintf(&b, "- %s\n", w)
		}
	}
	if len(r.Notes) > 0 {
		b.WriteString("\n## Notes\n\n")
		for _, n := range r.Notes {
			fmt.Fprintf(&b, "- %s\n", n)
		}
	}
	b.WriteString("\nCost is an estimate computed by GPT Load from its price table; it is not a provider invoice.\n")
	return b.String()
}

func mustNano(s string) *big.Int {
	v, err := NanoFromString(s)
	if err != nil {
		return nil
	}
	return v
}

// CostUSDString renders nano-USD as USD and never hides a parse failure or an
// absent field behind a zero.
func CostUSDString(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	n, err := NanoFromString(raw)
	if err != nil {
		return "unparsed(" + raw + ")"
	}
	return USD(n)
}

// costUSDDisplay is the human-facing cost cell: an absent upstream cost is
// unknown, not zero, and a malformed one is shown verbatim.
func costUSDDisplay(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return "unknown (cost field absent)"
	}
	return CostUSDString(raw)
}

// CSV renders a header-plus-metric table. Every cell is guarded against
// spreadsheet formula injection.
func (r Report) CSV() ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	s := r.Usage.Summary
	records := [][]string{
		{"instance", "generated_at", "from_ms", "to_ms", "metric", "value"},
	}
	meta := []string{r.Instance, r.GeneratedAt.UTC().Format(time.RFC3339), fmt.Sprintf("%d", r.Interval.FromMS), fmt.Sprintf("%d", r.Interval.ToMS)}
	add := func(metric, value string) {
		row := append(append([]string{}, meta...), metric, value)
		for i := range row {
			row[i] = csvGuard(row[i])
		}
		records = append(records, row)
	}
	add("request_count", fmt.Sprintf("%d", s.RequestCount))
	add("success_count", fmt.Sprintf("%d", s.SuccessCount))
	add("failure_count", fmt.Sprintf("%d", s.FailureCount))
	add("success_rate_percent", SuccessRate(s))
	add("total_tokens", fmt.Sprintf("%d", s.TotalTokens))
	add("estimated_cost_nano_usd", s.EstimatedCostNanoUSD)
	add("estimated_cost_usd", CostUSDString(s.EstimatedCostNanoUSD))
	add("usage_missing_count", fmt.Sprintf("%d", s.UsageMissingCount))
	add("partial_count", fmt.Sprintf("%d", s.PartialCount))
	add("unpriced_request_count", fmt.Sprintf("%d", s.UnpricedRequestCount))
	add("pricing_partial_count", fmt.Sprintf("%d", s.PricingPartialCount))
	for i, warning := range r.Warnings {
		add(fmt.Sprintf("data_quality_%d", i+1), warning)
	}
	for i, note := range r.Notes {
		add(fmt.Sprintf("note_%d", i+1), note)
	}
	for _, d := range r.Distributions {
		add("distribution:"+d.Dimension+"/"+d.Metric, fmt.Sprintf(
			"items=%d top_limit=%d truncated=%t other_present=%t; %s",
			d.ItemCount, d.TopLimit, d.Truncated, d.OtherPresent, d.Interpretation))
	}
	for _, rec := range records {
		if err := w.Write(rec); err != nil {
			return nil, err
		}
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

// csvGuard neutralizes leading characters that spreadsheet tools treat as
// formulas.
func csvGuard(v string) string {
	if v == "" {
		return v
	}
	switch v[0] {
	case '=', '+', '-', '@', '	', '\r':
		return "'" + v
	}
	return v
}

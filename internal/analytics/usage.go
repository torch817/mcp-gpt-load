// Package analytics turns the upstream /api/usage response into typed,
// deterministic aggregates and reports.
//
// Money is handled as integer nano-USD strings. Nothing here uses float64 for
// cost: estimated_cost_nano_usd is an arbitrary-precision integer in the
// upstream contract.
package analytics

import (
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strings"
)

const (
	DistributionLimit = 5
	NanoPerUSD        = 1_000_000_000
)

type Aggregate struct {
	RequestCount            int64  `json:"request_count"`
	SuccessCount            int64  `json:"success_count"`
	FailureCount            int64  `json:"failure_count"`
	UncachedInputTokens     int64  `json:"uncached_input_tokens"`
	CacheReadTokens         int64  `json:"cache_read_tokens"`
	CacheWrite5MTokens      int64  `json:"cache_write_5m_tokens"`
	CacheWrite1HTokens      int64  `json:"cache_write_1h_tokens"`
	CacheWriteUnknownTokens int64  `json:"cache_write_unknown_tokens"`
	OutputTokens            int64  `json:"output_tokens"`
	TotalTokens             int64  `json:"total_tokens"`
	EstimatedCostNanoUSD    string `json:"estimated_cost_nano_usd"`
	UsageMissingCount       int64  `json:"usage_missing_count"`
	PartialCount            int64  `json:"partial_count"`
	UnpricedRequestCount    int64  `json:"unpriced_request_count"`
	PricingPartialCount     int64  `json:"pricing_partial_count"`
}

type Bucket struct {
	BucketStartMS int64 `json:"bucket_start_ms"`
	BucketEndMS   int64 `json:"bucket_end_ms"`
	Aggregate
}

type DistributionItem struct {
	GroupID              *uint   `json:"group_id,omitempty"`
	AccessKeyID          *uint   `json:"access_key_id,omitempty"`
	Model                *string `json:"model,omitempty"`
	RequestCount         int64   `json:"request_count"`
	TotalTokens          int64   `json:"total_tokens"`
	EstimatedCostNanoUSD string  `json:"estimated_cost_nano_usd"`
}

type DistributionOther struct {
	RequestCount         int64  `json:"request_count"`
	TotalTokens          int64  `json:"total_tokens"`
	EstimatedCostNanoUSD string `json:"estimated_cost_nano_usd"`
}

type Distribution struct {
	Dimension string             `json:"dimension"`
	Metric    string             `json:"metric"`
	Items     []DistributionItem `json:"items"`
	Other     *DistributionOther `json:"other"`
}

type DistributionViews struct {
	Group     map[string]Distribution `json:"group,omitempty"`
	Model     map[string]Distribution `json:"model"`
	AccessKey map[string]Distribution `json:"access_key,omitempty"`
}

type CollectionHealth struct {
	Scope                string `json:"scope"`
	DroppedTotal         uint64 `json:"dropped_total"`
	WriteFailureTotal    uint64 `json:"write_failure_total"`
	LastWriteFailureAtMS *int64 `json:"last_write_failure_at_ms"`
}

type Usage struct {
	Granularity      string            `json:"granularity"`
	BucketWidthMS    int64             `json:"bucket_width_ms"`
	FromMS           int64             `json:"from_ms"`
	ToMS             int64             `json:"to_ms"`
	ObservedAtMS     int64             `json:"observed_at_ms"`
	Summary          Aggregate         `json:"summary"`
	Series           []Bucket          `json:"series"`
	Distributions    DistributionViews `json:"distributions"`
	CollectionHealth CollectionHealth  `json:"collection_health"`

	// SummaryAbsent records that the response carried no summary member at
	// all, so the zero-valued Aggregate is missing data, not observed zero
	// traffic. Drift lists members this reader did not recognise.
	SummaryAbsent bool     `json:"summary_absent,omitempty"`
	Drift         []string `json:"drift,omitempty"`
}

func Parse(raw []byte) (*Usage, error) {
	var u Usage
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil {
		// Unknown fields are a version-drift signal, not fatal for reading:
		// fall back to a tolerant decode and record the drift so callers can
		// surface it instead of silently pretending the shape is documented.
		var tolerant Usage
		if err2 := json.Unmarshal(raw, &tolerant); err2 != nil {
			return nil, fmt.Errorf("usage response is not the documented shape: %w", err2)
		}
		if field := unknownField(err); field != "" {
			tolerant.Drift = append(tolerant.Drift, "undocumented field "+field+" was ignored")
		}
		u = tolerant
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) == nil {
		if _, ok := members["summary"]; !ok {
			u.SummaryAbsent = true
		}
	}
	return &u, nil
}

// unknownField extracts the member name from encoding/json's
// DisallowUnknownFields error, so drift can be reported rather than guessed.
func unknownField(err error) string {
	const marker = `json: unknown field "`
	msg := err.Error()
	i := strings.Index(msg, marker)
	if i < 0 {
		return ""
	}
	rest := msg[i+len(marker):]
	if j := strings.Index(rest, `"`); j >= 0 {
		return rest[:j]
	}
	return ""
}

// NanoFromString parses the cost string. It rejects exponent notation and
// non-integers so a malformed value never silently becomes a float.
func NanoFromString(s string) (*big.Int, error) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return big.NewInt(0), nil
	}
	if strings.ContainsAny(trimmed, ".eE,") {
		return nil, fmt.Errorf("cost %q is not an integer nano-USD value", s)
	}
	v, ok := new(big.Int).SetString(trimmed, 10)
	if !ok {
		return nil, fmt.Errorf("cost %q is not a valid integer nano-USD value", s)
	}
	return v, nil
}

// USD renders nano-USD as an exact decimal USD string with 9 fractional digits.
func USD(nano *big.Int) string {
	if nano == nil {
		return "0.000000000"
	}
	sign := ""
	v := new(big.Int).Set(nano)
	if v.Sign() < 0 {
		sign = "-"
		v.Abs(v)
	}
	q, r := new(big.Int).QuoRem(v, big.NewInt(NanoPerUSD), new(big.Int))
	frac := fmt.Sprintf("%09d", r.Int64())
	frac = strings.TrimRight(frac, "0")
	if frac == "" {
		frac = "0"
	}
	return sign + q.String() + "." + frac
}

// AddNano sums cost strings without losing precision.
func AddNano(values ...string) (string, error) {
	total := big.NewInt(0)
	for _, v := range values {
		n, err := NanoFromString(v)
		if err != nil {
			return "", err
		}
		total.Add(total, n)
	}
	return total.String(), nil
}

// Delta is a period-over-period comparison of one metric.
type Delta struct {
	Current  string `json:"current"`
	Previous string `json:"previous"`
	Absolute string `json:"absolute"`
	Percent  string `json:"percent"`
	Note     string `json:"note,omitempty"`
}

func intDelta(cur, prev int64) Delta {
	return Delta{
		Current:  fmt.Sprintf("%d", cur),
		Previous: fmt.Sprintf("%d", prev),
		Absolute: fmt.Sprintf("%d", cur-prev),
		Percent:  percent(cur, prev),
	}
}

func costDelta(cur, prev string) Delta {
	d := Delta{Current: cur, Previous: prev}
	if strings.TrimSpace(cur) == "" || strings.TrimSpace(prev) == "" {
		d.Note = "cost field is absent in one or both windows; delta not computed"
		return d
	}
	c, err1 := NanoFromString(cur)
	p, err2 := NanoFromString(prev)
	if err1 != nil || err2 != nil {
		d.Note = "cost value could not be parsed as integer nano-USD"
		return d
	}
	d.Absolute = new(big.Int).Sub(c, p).String()
	d.Percent = percentBig(c, p)
	return d
}

func percent(cur, prev int64) string {
	return percentBig(big.NewInt(cur), big.NewInt(prev))
}

func percentBig(cur, prev *big.Int) string {
	if prev.Sign() == 0 {
		if cur.Sign() == 0 {
			return "0.00"
		}
		return "n/a"
	}
	diff := new(big.Int).Sub(cur, prev)
	// percent = diff * 10000 / |prev|, then render with two decimals.
	scaled := new(big.Int).Mul(diff, big.NewInt(10000))
	den := new(big.Int).Abs(prev)
	q := new(big.Int).Quo(scaled, den)
	neg := q.Sign() < 0
	q.Abs(q)
	intPart := new(big.Int).Quo(q, big.NewInt(100))
	frac := new(big.Int).Mod(q, big.NewInt(100))
	sign := ""
	if neg {
		sign = "-"
	}
	return fmt.Sprintf("%s%s.%02d", sign, intPart.String(), frac.Int64())
}

// Comparison holds metric deltas between two usage windows.
type Comparison struct {
	Requests  Delta `json:"requests"`
	Successes Delta `json:"successes"`
	Failures  Delta `json:"failures"`
	Tokens    Delta `json:"total_tokens"`
	Cost      Delta `json:"estimated_cost_nano_usd"`
	CostUSD   Delta `json:"estimated_cost_usd"`
}

// Compare computes a deterministic period-over-period comparison.
func Compare(prev, cur Aggregate) Comparison {
	usd := Delta{Current: CostUSDString(cur.EstimatedCostNanoUSD), Previous: CostUSDString(prev.EstimatedCostNanoUSD)}
	switch {
	case strings.TrimSpace(cur.EstimatedCostNanoUSD) == "" || strings.TrimSpace(prev.EstimatedCostNanoUSD) == "":
		usd.Note = "cost field is absent in one or both windows; delta not computed"
	default:
		curCost, err1 := NanoFromString(cur.EstimatedCostNanoUSD)
		prevCost, err2 := NanoFromString(prev.EstimatedCostNanoUSD)
		if err1 != nil || err2 != nil {
			usd.Note = "cost value could not be parsed as integer nano-USD"
		} else {
			usd.Absolute = USD(new(big.Int).Sub(curCost, prevCost))
			usd.Percent = percentBig(curCost, prevCost)
		}
	}
	return Comparison{
		Requests:  intDelta(cur.RequestCount, prev.RequestCount),
		Successes: intDelta(cur.SuccessCount, prev.SuccessCount),
		Failures:  intDelta(cur.FailureCount, prev.FailureCount),
		Tokens:    intDelta(cur.TotalTokens, prev.TotalTokens),
		Cost:      costDelta(cur.EstimatedCostNanoUSD, prev.EstimatedCostNanoUSD),
		CostUSD:   usd,
	}
}

// HealthNotes describes data quality in plain terms. The zero value means
// "no signal observed"; absence of a warning is not a guarantee of complete
// data.
func HealthNotes(u *Usage) []string {
	var notes []string
	s := u.Summary
	if len(u.Drift) > 0 {
		notes = append(notes, "response contained undocumented field(s) this reader ignored: "+strings.Join(u.Drift, "; ")+
			"; this is a schema drift signal, so verify the upstream release before trusting the shape")
	}
	if u.SummaryAbsent {
		notes = append(notes, "the response carried no summary object; zero counts below are absent data, not observed zero traffic")
	} else if s.RequestCount == 0 {
		notes = append(notes, "no requests in the interval")
	} else if strings.TrimSpace(s.EstimatedCostNanoUSD) == "" {
		notes = append(notes, "the summary carried no estimated cost; cost is unknown, not zero")
	}
	if s.UsageMissingCount > 0 {
		notes = append(notes, fmt.Sprintf("%d requests have no usage data and are excluded from token and cost totals", s.UsageMissingCount))
	}
	if s.PartialCount > 0 {
		notes = append(notes, fmt.Sprintf("%d requests have partial usage; token counts are lower bounds", s.PartialCount))
	}
	if s.UnpricedRequestCount > 0 {
		notes = append(notes, fmt.Sprintf("%d requests are unpriced and contribute 0 to estimated cost", s.UnpricedRequestCount))
	}
	if s.PricingPartialCount > 0 {
		notes = append(notes, fmt.Sprintf("%d requests have partial pricing; estimated cost is a lower bound", s.PricingPartialCount))
	}
	if u.CollectionHealth.DroppedTotal > 0 {
		notes = append(notes, fmt.Sprintf("telemetry dropped %d records for scope %s", u.CollectionHealth.DroppedTotal, u.CollectionHealth.Scope))
	}
	if u.CollectionHealth.WriteFailureTotal > 0 {
		notes = append(notes, fmt.Sprintf("telemetry write failures: %d", u.CollectionHealth.WriteFailureTotal))
	}
	return notes
}

// SuccessRate returns "n/a" when there were no requests.
func SuccessRate(a Aggregate) string {
	if a.RequestCount == 0 {
		return "n/a"
	}
	scaled := new(big.Int).Mul(big.NewInt(a.SuccessCount), big.NewInt(10000))
	q := new(big.Int).Quo(scaled, big.NewInt(a.RequestCount))
	intPart := new(big.Int).Quo(q, big.NewInt(100))
	frac := new(big.Int).Mod(q, big.NewInt(100))
	return fmt.Sprintf("%s.%02d", intPart.String(), frac.Int64())
}

// DistributionTruth states the honest interpretation of a distribution:
// items are the upstream top-5 and Other is an aggregate, not a full list.
type DistributionTruth struct {
	Dimension      string `json:"dimension"`
	Metric         string `json:"metric"`
	ItemCount      int    `json:"item_count"`
	TopLimit       int    `json:"top_limit"`
	Truncated      bool   `json:"truncated"`
	OtherPresent   bool   `json:"other_present"`
	Interpretation string `json:"interpretation"`
}

func DescribeDistributions(v DistributionViews) []DistributionTruth {
	var out []DistributionTruth
	add := func(dimension string, m map[string]Distribution) {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			d := m[k]
			t := DistributionTruth{
				Dimension:    firstNonEmpty(d.Dimension, dimension),
				Metric:       d.Metric,
				ItemCount:    len(d.Items),
				TopLimit:     DistributionLimit,
				OtherPresent: d.Other != nil,
				Interpretation: fmt.Sprintf(
					"top %d entities by %s; %q is an aggregate of the remaining entities, not an empty or complete list",
					DistributionLimit, d.Metric, "other"),
			}
			// rc.67 returns at most DistributionLimit items plus an Other
			// aggregate. Either shape means the visible list is not complete,
			// so Truncated is true whenever items were folded into Other.
			if len(d.Items) > DistributionLimit || d.Other != nil {
				t.Truncated = true
			}
			out = append(out, t)
		}
	}
	add("group", v.Group)
	add("model", v.Model)
	add("access_key", v.AccessKey)
	return out
}

func firstNonEmpty(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}

package pricing

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return ts
}

func TestDefault_KnownModels(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{
		"claude-opus-4-7",
		"claude-opus-4-7[1m]",
		"claude-sonnet-4-6",
		"claude-haiku-4-5-20251001",
	} {
		if _, ok := tab.Models[m]; !ok {
			t.Errorf("default missing %q", m)
		}
	}
}

func TestDefault_Fable5AndMythos5(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	// Fable 5 and Mythos 5 launched at $10 input / $50 output, with cache
	// rates following the standard ratios off the $10 input rate.
	for _, m := range []string{
		"claude-fable-5",
		"claude-fable-5[1m]",
		"claude-mythos-5",
		"claude-mythos-5[1m]",
	} {
		p, ok := tab.Models[m]
		if !ok {
			t.Errorf("default missing %q", m)
			continue
		}
		if p.Input != 10.00 || p.Output != 50.00 {
			t.Errorf("%s base rates wrong: %+v", m, p)
		}
		if p.CacheRead != 1.00 || p.CacheWrite5m != 12.50 || p.CacheWrite1h != 20.00 {
			t.Errorf("%s cache rates wrong: %+v", m, p)
		}
	}
}

func TestDefault_Fable51AndMythos51(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	// Fable 5.1 and Mythos 5.1 share Fable 5's $10 / $50 base and write
	// rates, but cache hits are priced at 0.025x input ($0.25) rather than
	// the 0.1x every other model uses.
	for _, m := range []string{
		"claude-fable-5-1",
		"claude-fable-5-1[1m]",
		"claude-mythos-5-1",
		"claude-mythos-5-1[1m]",
	} {
		p, ok := tab.Models[m]
		if !ok {
			t.Errorf("default missing %q", m)
			continue
		}
		if p.Input != 10.00 || p.Output != 50.00 {
			t.Errorf("%s base rates wrong: %+v", m, p.Rate)
		}
		if p.CacheRead != 0.25 || p.CacheWrite5m != 12.50 || p.CacheWrite1h != 20.00 {
			t.Errorf("%s cache rates wrong: %+v", m, p.Rate)
		}
	}
}

func TestDefault_Fable52AndMythos52(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	// Fable 5.2 and Mythos 5.2 share an $8 / $40 card with standard write
	// ratios off the $8 input rate and cache hits at 0.025x input ($0.20).
	// Fast mode doubles input and output ($16 / $80).
	for _, m := range []string{
		"claude-fable-5-2",
		"claude-fable-5-2[1m]",
		"claude-mythos-5-2",
		"claude-mythos-5-2[1m]",
	} {
		p, ok := tab.Models[m]
		if !ok {
			t.Errorf("default missing %q", m)
			continue
		}
		if p.Input != 8.00 || p.Output != 40.00 {
			t.Errorf("%s base rates wrong: %+v", m, p.Rate)
		}
		if p.CacheRead != 0.20 || p.CacheWrite5m != 10.00 || p.CacheWrite1h != 16.00 {
			t.Errorf("%s cache rates wrong: %+v", m, p.Rate)
		}
		if got, known := tab.CostAt(ClaudeCode, m, time.Time{}, 0, 0, 0, 0, 1_000_000, ""); !known || math.Abs(got-0.20) > 1e-9 {
			t.Errorf("%s standard cache hit: cost=%v known=%v, want 0.20", m, got, known)
		}
		if got, known := tab.CostAt(ClaudeCode, m, time.Time{}, 1_000_000, 1_000_000, 0, 0, 0, "fast"); !known || math.Abs(got-96.00) > 1e-9 {
			t.Errorf("%s fast input+output: cost=%v known=%v, want 96.00", m, got, known)
		}
	}
}

func TestDefault_Opus55(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	// Opus 5.5 undercuts Opus 5 at $4 input / $20 output, with standard
	// write ratios but cache hits at 0.05x input ($0.20), not 0.1x.
	for _, m := range []string{
		"claude-opus-5-5",
		"claude-opus-5-5[1m]",
	} {
		p, ok := tab.Models[m]
		if !ok {
			t.Errorf("default missing %q", m)
			continue
		}
		if p.Input != 4.00 || p.Output != 20.00 {
			t.Errorf("%s base rates wrong: %+v", m, p.Rate)
		}
		if p.CacheRead != 0.20 || p.CacheWrite5m != 5.00 || p.CacheWrite1h != 8.00 {
			t.Errorf("%s cache rates wrong: %+v", m, p.Rate)
		}
	}
}

func TestDefault_Claude56(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	opusFast := Rate{Input: 8, Output: 40, CacheRead: 0.4, CacheWrite5m: 10, CacheWrite1h: 16}
	sonnet := Rate{Input: 2, Output: 10, CacheRead: 0.1, CacheWrite5m: 2.5, CacheWrite1h: 4}
	for _, c := range []struct {
		model, speed string
		want         Rate
	}{
		{"claude-opus-5-6", "", Rate{Input: 4, Output: 20, CacheRead: 0.2, CacheWrite5m: 5, CacheWrite1h: 8}},
		{"claude-opus-5-6", "fast", opusFast},
		{"claude-opus-5-6[1m]", "fast", opusFast},
		{"claude-sonnet-5-6", "", sonnet},
		{"claude-sonnet-5-6", "fast", sonnet},
	} {
		if got, ok := tab.EffectiveRate(ClaudeCode, c.model, time.Time{}, 500_000, c.speed); !ok || got != c.want {
			t.Errorf("%s speed %q = %+v (known %v), want %+v", c.model, c.speed, got, ok, c.want)
		}
	}
}

func TestDefault_Opus5(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	// Opus 5 is a drop-in at the Opus 4.8 rate card: $5 input / $25 output,
	// cache rates on the standard ratios off the $5 input rate.
	for _, m := range []string{
		"claude-opus-5",
		"claude-opus-5[1m]",
	} {
		p, ok := tab.Models[m]
		if !ok {
			t.Errorf("default missing %q", m)
			continue
		}
		if p.Input != 5.00 || p.Output != 25.00 {
			t.Errorf("%s base rates wrong: %+v", m, p)
		}
		if p.CacheRead != 0.50 || p.CacheWrite5m != 6.25 || p.CacheWrite1h != 10.00 {
			t.Errorf("%s cache rates wrong: %+v", m, p)
		}
	}
}

// Every model the bundled table claims gets 1M context at standard rates
// should carry a "[1m]"-suffixed entry priced identically to its base id.
func TestDefault_OneMillionContextVariantsMatchBase(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{
		"claude-fable-5-2",
		"claude-mythos-5-2",
		"claude-fable-5-1",
		"claude-mythos-5-1",
		"claude-fable-5",
		"claude-mythos-5",
		"claude-opus-5-6",
		"claude-opus-5-5",
		"claude-opus-5",
		"claude-opus-4-8",
		"claude-opus-4-7",
		"claude-opus-4-6",
		"claude-sonnet-5-6",
		"claude-sonnet-5-5",
		"claude-sonnet-5",
		"claude-sonnet-4-6",
	} {
		bp, ok := tab.Models[base]
		if !ok {
			t.Errorf("default missing base model %q", base)
			continue
		}
		vp, ok := tab.Models[base+"[1m]"]
		if !ok {
			t.Errorf("default missing 1M variant %q", base+"[1m]")
			continue
		}
		if bp.Rate != vp.Rate {
			t.Errorf("%s[1m] rates differ from base: %+v vs %+v", base, vp.Rate, bp.Rate)
		}
		// Rate history has to match too, or the variant drifts from its base
		// on historical turns even while today's rates agree.
		if len(bp.Rates) != len(vp.Rates) {
			t.Errorf("%s[1m] has %d rate periods, base has %d", base, len(vp.Rates), len(bp.Rates))
			continue
		}
		for i := range bp.Rates {
			if !bp.Rates[i].Until.Equal(vp.Rates[i].Until) || bp.Rates[i].Rate != vp.Rates[i].Rate {
				t.Errorf("%s[1m] rate period %d differs from base: %+v vs %+v", base, i, vp.Rates[i], bp.Rates[i])
			}
		}
	}
}

func TestDefault_Sonnet55(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	// Sonnet 5.5 is $2 input / $10 output with standard cache writes. Cache
	// hits were cut from 0.10x input ($0.20) to 0.05x ($0.10) on 2026-10-07;
	// the old card is kept as a period ending 2026-10-06.
	for _, m := range []string{
		"claude-sonnet-5-5",
		"claude-sonnet-5-5[1m]",
	} {
		p, ok := tab.Models[m]
		if !ok {
			t.Errorf("default missing %q", m)
			continue
		}
		if p.Input != 2.00 || p.Output != 10.00 {
			t.Errorf("%s base rates wrong: %+v", m, p.Rate)
		}
		if p.CacheRead != 0.10 || p.CacheWrite5m != 2.50 || p.CacheWrite1h != 4.00 {
			t.Errorf("%s cache rates wrong: %+v", m, p.Rate)
		}
		if len(p.Rates) != 1 {
			t.Errorf("%s: want 1 historical rate period, got %d", m, len(p.Rates))
			continue
		}
		old := p.Rates[0]
		if got := old.Until.Format("2006-01-02"); got != "2026-10-06" {
			t.Errorf("%s: period until = %s, want 2026-10-06", m, got)
		}
		want := Rate{Input: 2.00, Output: 10.00, CacheRead: 0.20, CacheWrite5m: 2.50, CacheWrite1h: 4.00}
		if old.Rate != want {
			t.Errorf("%s: pre-cut rate = %+v, want %+v", m, old.Rate, want)
		}
	}
}

// 1M Sonnet 5.5 cache reads cost $0.20 through 2026-10-06 and $0.10 from the
// 2026-10-07 cut on.
func TestCostAt_Sonnet55CacheReadCut(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ts   string
		want float64
	}{
		{"2026-10-06T23:59:59Z", 0.20},
		{"2026-10-07T00:00:00Z", 0.10},
	} {
		cost, known := tab.CostAt(ClaudeCode, "claude-sonnet-5-5", mustTime(t, tc.ts), 0, 0, 0, 0, 1_000_000, "")
		if !known || math.Abs(cost-tc.want) > 1e-9 {
			t.Errorf("sonnet-5-5 cache read at %s: cost=%v known=%v, want %v", tc.ts, cost, known, tc.want)
		}
	}
}

func TestCostAt_Sonnet55ZeroTimestampUsesCurrentCacheRead(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	cost, known := tab.CostAt(ClaudeCode, "claude-sonnet-5-5", time.Time{}, 0, 0, 0, 0, 1_000_000, "")
	if !known || math.Abs(cost-0.10) > 1e-9 {
		t.Errorf("sonnet-5-5 cache read at zero ts: cost=%v known=%v, want 0.10", cost, known)
	}
}

func TestDefault_Sonnet5(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	// Sonnet 5 is $2 input / $10 output, with cache rates on the standard
	// ratios off the $2 input rate. What launched as introductory pricing
	// through 2026-08-31 became the standard price — the scheduled increase
	// to $3 / $15 was cancelled — so there is no cliff and no rate history;
	// see TestDefault_Sonnet5HasNoRateHistory.
	for _, m := range []string{
		"claude-sonnet-5",
		"claude-sonnet-5[1m]",
	} {
		p, ok := tab.Models[m]
		if !ok {
			t.Errorf("default missing %q", m)
			continue
		}
		if p.Input != 2.00 || p.Output != 10.00 {
			t.Errorf("%s base rates wrong: %+v", m, p.Rate)
		}
		if p.CacheRead != 0.20 || p.CacheWrite5m != 2.50 || p.CacheWrite1h != 4.00 {
			t.Errorf("%s cache rates wrong: %+v", m, p.Rate)
		}
	}
}

// ── Date-effective rates ──────────────────────────────────────────────

func TestRateAt_NoHistory_FlatRateAtAnyTime(t *testing.T) {
	p := ModelPrice{Rate: Rate{Input: 5, Output: 25, CacheRead: 0.5, CacheWrite5m: 6.25, CacheWrite1h: 10}}
	for _, ts := range []time.Time{
		{},
		mustTime(t, "2020-01-01T00:00:00Z"),
		mustTime(t, "2099-12-31T23:59:59Z"),
	} {
		if got := p.RateAt(ts); got != p.Rate {
			t.Errorf("RateAt(%v) = %+v, want flat %+v", ts, got, p.Rate)
		}
	}
}

// The zero timestamp is the documented fallback: some older transcripts have
// no parseable timestamp, and those turns price at the current rate.
func TestRateAt_ZeroTimestamp_UsesCurrentRate(t *testing.T) {
	p := ModelPrice{
		Rate:  Rate{Input: 3, Output: 15},
		Rates: []RatePeriod{{Until: mustTime(t, "2026-08-31T00:00:00Z"), Rate: Rate{Input: 2, Output: 10}}},
	}
	got := p.RateAt(time.Time{})
	if got.Input != 3 || got.Output != 15 {
		t.Errorf("zero timestamp should use current rate, got %+v", got)
	}
}

// "until" is inclusive through the end of that UTC day.
func TestRateAt_UntilIsInclusiveThroughEndOfDay(t *testing.T) {
	p := ModelPrice{
		Rate:  Rate{Input: 3, Output: 15, CacheRead: 0.30, CacheWrite5m: 3.75, CacheWrite1h: 6.00},
		Rates: []RatePeriod{{Until: mustTime(t, "2026-08-31T00:00:00Z"), Rate: Rate{Input: 2, Output: 10, CacheRead: 0.20, CacheWrite5m: 2.50, CacheWrite1h: 4.00}}},
	}
	cases := []struct {
		ts        string
		wantInput float64
	}{
		{"2026-07-26T12:00:00Z", 2}, // well inside the intro period
		{"2026-08-31T00:00:00Z", 2}, // first instant of the final day
		{"2026-08-31T23:59:59Z", 2}, // last instant of the final day
		{"2026-09-01T00:00:00Z", 3}, // first instant after the cliff
		{"2027-01-01T00:00:00Z", 3},
	}
	for _, c := range cases {
		got := p.RateAt(mustTime(t, c.ts))
		if got.Input != c.wantInput {
			t.Errorf("RateAt(%s).Input = %v, want %v", c.ts, got.Input, c.wantInput)
		}
	}
}

// Rate periods may be listed in any order; the lookup sorts nothing and must
// still pick the narrowest period covering the timestamp.
func TestRateAt_OrderIndependent(t *testing.T) {
	oldest := RatePeriod{Until: mustTime(t, "2025-01-31T00:00:00Z"), Rate: Rate{Input: 1}}
	middle := RatePeriod{Until: mustTime(t, "2026-08-31T00:00:00Z"), Rate: Rate{Input: 2}}
	current := Rate{Input: 3}

	oldestFirst := ModelPrice{Rate: current, Rates: []RatePeriod{oldest, middle}}
	newestFirst := ModelPrice{Rate: current, Rates: []RatePeriod{middle, oldest}}

	cases := []struct {
		ts   string
		want float64
	}{
		{"2024-06-01T00:00:00Z", 1},
		{"2025-01-31T23:59:59Z", 1},
		{"2025-02-01T00:00:00Z", 2},
		{"2026-08-31T23:59:59Z", 2},
		{"2026-09-01T00:00:00Z", 3},
	}
	for _, c := range cases {
		a := oldestFirst.RateAt(mustTime(t, c.ts))
		b := newestFirst.RateAt(mustTime(t, c.ts))
		if a.Input != c.want || b.Input != c.want {
			t.Errorf("at %s: oldest-first=%v newest-first=%v, want %v", c.ts, a.Input, b.Input, c.want)
		}
	}
}

func TestCostAt_Sonnet5FlatAcrossTheCancelledCliff(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	// 1M input + 1M output at $2 / $10 = $12, on both sides of the
	// 2026-09-01 date the increase to $3 / $15 was once scheduled for.
	for _, ts := range []string{"2026-07-26T00:00:00Z", "2026-09-01T00:00:00Z"} {
		cost, known := tab.CostAt(ClaudeCode, "claude-sonnet-5", mustTime(t, ts), 1_000_000, 1_000_000, 0, 0, 0, "")
		if !known || math.Abs(cost-12.0) > 0.001 {
			t.Errorf("sonnet-5 at %s: cost=%v known=%v, want 12", ts, cost, known)
		}
		// 10M cache reads at $0.20/MTok = $2.
		cost, _ = tab.CostAt(ClaudeCode, "claude-sonnet-5", mustTime(t, ts), 0, 0, 0, 0, 10_000_000, "")
		if math.Abs(cost-2.0) > 0.001 {
			t.Errorf("sonnet-5 cache read at %s: %v, want 2", ts, cost)
		}
	}
}

func TestCostAt_UnknownModel(t *testing.T) {
	tab, _ := LoadDefault()
	cost, known := tab.CostAt(ClaudeCode, "not-a-real-model", mustTime(t, "2026-07-26T00:00:00Z"), 1_000_000, 0, 0, 0, 0, "")
	if known || cost != 0 {
		t.Errorf("expected unknown/0, got cost=%v known=%v", cost, known)
	}
}

// Cost is the current-rate wrapper over CostAt.
func TestCost_MatchesCostAtCurrentRate(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := tab.CostAt(ClaudeCode, "claude-sonnet-5", time.Time{}, 1_000_000, 1_000_000, 0, 0, 0, "")
	got, known := tab.Cost("claude-sonnet-5", 1_000_000, 1_000_000, 0, 0, 0)
	if !known || math.Abs(got-want) > 0.000001 {
		t.Errorf("Cost=%v, CostAt(zero)=%v", got, want)
	}
	if math.Abs(got-12.0) > 0.001 {
		t.Errorf("current sonnet-5 rate should be $2/$10 => 12, got %v", got)
	}
}

// Sonnet 5's introductory rate became the standard rate, so the entry carries
// no rate history: every turn, at any date, prices at $2 / $10.
func TestDefault_Sonnet5HasNoRateHistory(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"claude-sonnet-5", "claude-sonnet-5[1m]"} {
		p, ok := tab.Models[m]
		if !ok {
			t.Errorf("default missing %q", m)
			continue
		}
		if len(p.Rates) != 0 {
			t.Errorf("%s: want no historical rate periods, got %d", m, len(p.Rates))
		}
	}
}

// A user overlay written in the old flat form must keep working unchanged.
func TestLoad_FlatUserFileOverridesModelWithHistory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prices.yaml")
	userYAML := `models:
  claude-sonnet-5:
    input_per_mtok: 1
    output_per_mtok: 2
    cache_read_per_mtok: 0.1
    cache_write_5m_per_mtok: 1.25
    cache_write_1h_per_mtok: 2
`
	if err := os.WriteFile(path, []byte(userYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	tab, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := tab.Models["claude-sonnet-5"]
	if !ok {
		t.Fatal("claude-sonnet-5 missing")
	}
	if p.Input != 1 || p.Output != 2 {
		t.Errorf("flat override not applied: %+v", p.Rate)
	}
	// Per-model replacement is total: the bundled intro-rate history goes too,
	// so the user's flat rate applies at every timestamp.
	if len(p.Rates) != 0 {
		t.Errorf("bundled rate history should be replaced, got %+v", p.Rates)
	}
	got := p.RateAt(mustTime(t, "2026-07-26T00:00:00Z"))
	if got.Input != 1 {
		t.Errorf("historical lookup after flat override = %v, want 1", got.Input)
	}
}

func TestLoad_UserFileWithRateHistory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prices.yaml")
	userYAML := `models:
  my-private-model:
    input_per_mtok: 20
    output_per_mtok: 100
    rates:
      - until: 2026-03-31
        input_per_mtok: 10
        output_per_mtok: 50
`
	if err := os.WriteFile(path, []byte(userYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	tab, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cost, known := tab.CostAt(ClaudeCode, "my-private-model", mustTime(t, "2026-03-15T00:00:00Z"), 1_000_000, 0, 0, 0, 0, "")
	if !known || math.Abs(cost-10.0) > 0.001 {
		t.Errorf("in-period: cost=%v known=%v, want 10", cost, known)
	}
	cost, _ = tab.CostAt(ClaudeCode, "my-private-model", mustTime(t, "2026-04-01T00:00:00Z"), 1_000_000, 0, 0, 0, 0, "")
	if math.Abs(cost-20.0) > 0.001 {
		t.Errorf("post-period: cost=%v, want 20", cost)
	}
}

func TestCost(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	// 1M input on opus-4-7 at $5 = $5.00
	cost, known := tab.Cost("claude-opus-4-7", 1_000_000, 0, 0, 0, 0)
	if !known || math.Abs(cost-5.00) > 0.001 {
		t.Errorf("opus input: cost=%v known=%v", cost, known)
	}
	// 1M output on opus = $25
	cost, _ = tab.Cost("claude-opus-4-7", 0, 1_000_000, 0, 0, 0)
	if math.Abs(cost-25.0) > 0.001 {
		t.Errorf("opus output: %v", cost)
	}
	// Cache read pricing matters most — 10M cache reads on opus = $5
	cost, _ = tab.Cost("claude-opus-4-7", 0, 0, 0, 0, 10_000_000)
	if math.Abs(cost-5.0) > 0.001 {
		t.Errorf("opus cache read: %v", cost)
	}
	// Mixed
	cost, _ = tab.Cost("claude-haiku-4-5-20251001", 1_000_000, 1_000_000, 0, 0, 0)
	if math.Abs(cost-(1.0+5.0)) > 0.001 {
		t.Errorf("haiku mix: %v", cost)
	}
}

func TestCost_Unknown(t *testing.T) {
	tab, _ := LoadDefault()
	cost, known := tab.Cost("not-a-real-model", 1_000_000, 0, 0, 0, 0)
	if known {
		t.Errorf("expected unknown")
	}
	if cost != 0 {
		t.Errorf("expected 0, got %v", cost)
	}
}

func TestLoad_EmptyUserFile_ReturnsBundledDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prices.yaml")
	if err := os.WriteFile(path, []byte("models: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tab, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{
		"claude-opus-4-7",
		"claude-opus-4-7[1m]",
		"claude-sonnet-4-6",
		"claude-haiku-4-5-20251001",
	} {
		if _, ok := tab.Models[m]; !ok {
			t.Errorf("bundled default missing after empty overlay: %q", m)
		}
	}
}

func TestLoad_UserFileOverridesOneModel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prices.yaml")
	userYAML := `models:
  claude-opus-4-7:
    input_per_mtok: 99
    output_per_mtok: 199
    cache_read_per_mtok: 0
    cache_write_5m_per_mtok: 0
    cache_write_1h_per_mtok: 0
`
	if err := os.WriteFile(path, []byte(userYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	tab, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	opus, ok := tab.Models["claude-opus-4-7"]
	if !ok {
		t.Fatalf("claude-opus-4-7 missing")
	}
	if opus.Input != 99 || opus.Output != 199 {
		t.Errorf("opus override not applied: %+v", opus)
	}
	if opus.CacheRead != 0 || opus.CacheWrite5m != 0 || opus.CacheWrite1h != 0 {
		t.Errorf("opus override should fully replace, got cache fields: %+v", opus)
	}
	sonnet, ok := tab.Models["claude-sonnet-4-6"]
	if !ok {
		t.Fatalf("claude-sonnet-4-6 should still be present from bundled defaults")
	}
	// Bundled sonnet-4-6 rates: input 3, output 15.
	if sonnet.Input != 3.00 || sonnet.Output != 15.00 {
		t.Errorf("bundled sonnet rates clobbered: %+v", sonnet)
	}
}

func TestLoad_UserFileAddsNewModel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prices.yaml")
	userYAML := `models:
  my-private-model:
    input_per_mtok: 7
    output_per_mtok: 11
    cache_read_per_mtok: 0.7
    cache_write_5m_per_mtok: 8.75
    cache_write_1h_per_mtok: 14
`
	if err := os.WriteFile(path, []byte(userYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	tab, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	priv, ok := tab.Models["my-private-model"]
	if !ok {
		t.Fatalf("my-private-model not added")
	}
	if priv.Input != 7 || priv.Output != 11 {
		t.Errorf("my-private-model rates wrong: %+v", priv)
	}
	// Bundled models stay priced per the bundle.
	opus, ok := tab.Models["claude-opus-4-7"]
	if !ok {
		t.Fatalf("bundled claude-opus-4-7 missing")
	}
	if opus.Input != 5.00 || opus.Output != 25.00 {
		t.Errorf("bundled opus rates clobbered: %+v", opus)
	}
	haiku, ok := tab.Models["claude-haiku-4-5-20251001"]
	if !ok {
		t.Fatalf("bundled claude-haiku-4-5-20251001 missing")
	}
	if haiku.Input != 1.00 || haiku.Output != 5.00 {
		t.Errorf("bundled haiku rates clobbered: %+v", haiku)
	}
}

func TestLoad_MalformedUserFile_Errors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prices.yaml")
	if err := os.WriteFile(path, []byte("not: : yaml\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Errorf("expected error for malformed YAML, got nil")
	}
}

func TestLoad_MissingFile_ReturnsBundledDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prices.yaml")
	tab, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"claude-opus-4-7", "claude-haiku-4-5-20251001"} {
		if _, ok := tab.Models[m]; !ok {
			t.Errorf("bundled default missing %q", m)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("expected path to not exist, stat err = %v", err)
	}
}

func TestCostAt_FastRate(t *testing.T) {
	tab := &Table{Models: map[string]ModelPrice{
		"claude-opus-5-5": {Rate: Rate{Input: 4, Output: 20}, Fast: &Rate{Input: 8, Output: 40}},
	}}
	cost, known := tab.CostAt(ClaudeCode, "claude-opus-5-5", time.Time{}, 1_000_000, 1_000_000, 0, 0, 0, "fast")
	if !known || cost != 48 {
		t.Fatalf("cost=%v known=%v, want $48 known", cost, known)
	}
}

func TestCostAt_SpeedFallbacksAndHistory(t *testing.T) {
	past := mustTime(t, "2026-01-01T00:00:00Z")
	standard := ModelPrice{Rate: Rate{Input: 4, Output: 20}, Rates: []RatePeriod{{Until: past, Rate: Rate{Input: 2, Output: 10}}}}
	fast := standard
	fast.Fast = &Rate{Input: 8, Output: 40}
	tab := &Table{Models: map[string]ModelPrice{"with-fast": fast, "without-fast": standard}}
	for _, tc := range []struct {
		model, speed string
		ts           time.Time
		want         float64
	}{
		{"with-fast", "standard", time.Time{}, 24},
		{"with-fast", "", time.Time{}, 24},
		{"with-fast", "turbo", time.Time{}, 24},
		{"with-fast", "FAST", time.Time{}, 24},
		{"without-fast", "fast", time.Time{}, 24},
		{"without-fast", "fast", past, 12},
		{"with-fast", "standard", past, 12},
		{"with-fast", "", past, 12},
		{"with-fast", "turbo", past, 12},
		{"with-fast", "fast", past, 48},
	} {
		cost, known := tab.CostAt(ClaudeCode, tc.model, tc.ts, 1_000_000, 1_000_000, 0, 0, 0, tc.speed)
		if !known || cost != tc.want {
			t.Errorf("%+v: cost=%v known=%v", tc, cost, known)
		}
	}
}

func TestDefault_FastRates(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model string
		want  Rate
	}{
		{"claude-fable-5-2", Rate{Input: 16, Output: 80, CacheRead: .4, CacheWrite5m: 20, CacheWrite1h: 32}},
		{"claude-mythos-5-2", Rate{Input: 16, Output: 80, CacheRead: .4, CacheWrite5m: 20, CacheWrite1h: 32}},
		{"claude-opus-5-5", Rate{Input: 8, Output: 40, CacheRead: .4, CacheWrite5m: 10, CacheWrite1h: 16}},
		{"claude-opus-5", Rate{Input: 10, Output: 50, CacheRead: 1, CacheWrite5m: 12.5, CacheWrite1h: 20}},
		{"claude-opus-4-8", Rate{Input: 10, Output: 50, CacheRead: 1, CacheWrite5m: 12.5, CacheWrite1h: 20}},
	} {
		for _, suffix := range []string{"", "[1m]"} {
			model := tc.model + suffix
			p := tab.Models[model]
			if p.Fast == nil || *p.Fast != tc.want {
				t.Errorf("%s fast=%+v, want %+v", model, p.Fast, tc.want)
			}
			for i, want := range []float64{tc.want.Input, tc.want.Output, tc.want.CacheWrite5m, tc.want.CacheWrite1h, tc.want.CacheRead} {
				var tokens [5]int
				tokens[i] = 1_000_000
				got, known := tab.CostAt(ClaudeCode, model, time.Time{}, tokens[0], tokens[1], tokens[2], tokens[3], tokens[4], "fast")
				if !known || got != want {
					t.Errorf("%s token field %d: cost=%v known=%v, want %v", model, i, got, known, want)
				}
			}
		}
	}
}

func TestLoad_FastOverlayReplacesModel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prices.yaml")
	if err := os.WriteFile(path, []byte(`models:
  claude-opus-5-5:
    input_per_mtok: 3
    output_per_mtok: 15
    fast:
      input_per_mtok: 6
      output_per_mtok: 30
      cache_read_per_mtok: 0.3
      cache_write_5m_per_mtok: 7.5
      cache_write_1h_per_mtok: 12
  claude-opus-5:
    input_per_mtok: 1
    output_per_mtok: 2
`), 0600); err != nil {
		t.Fatal(err)
	}
	tab, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model, speed string
		want         float64
	}{
		{"claude-opus-5-5", "fast", 55.8},
		{"claude-opus-5-5", "standard", 18},
		{"claude-opus-5", "fast", 3},
		{"claude-opus-4-8", "fast", 93.5},
	} {
		cost, known := tab.CostAt(ClaudeCode, tc.model, time.Time{}, 1_000_000, 1_000_000, 1_000_000, 1_000_000, 1_000_000, tc.speed)
		if !known || math.Abs(cost-tc.want) > 1e-9 {
			t.Errorf("%+v: cost=%v known=%v", tc, cost, known)
		}
	}
}

func TestDefault_Haiku55(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	// Haiku 5.5 is priced by prompt length: prompts over 100,000 tokens pay
	// the long-prompt card on every token, output included.
	for _, m := range []string{
		"claude-haiku-5-5",
		"claude-haiku-5-5[1m]",
	} {
		p, ok := tab.Models[m]
		if !ok {
			t.Errorf("default missing %q", m)
			continue
		}
		if p.Input != 0.10 || p.Output != 0.50 {
			t.Errorf("%s base rates wrong: %+v", m, p.Rate)
		}
		if p.CacheRead != 0.01 || p.CacheWrite5m != 0.125 || p.CacheWrite1h != 0.20 {
			t.Errorf("%s cache rates wrong: %+v", m, p.Rate)
		}
		if p.LongPrompt == nil {
			t.Errorf("%s missing long_prompt tier", m)
			continue
		}
		lp := p.LongPrompt
		if lp.ThresholdTokens != 100_000 {
			t.Errorf("%s long_prompt threshold = %d, want 100000", m, lp.ThresholdTokens)
		}
		if lp.Input != 0.50 || lp.Output != 2.50 {
			t.Errorf("%s long_prompt base rates wrong: %+v", m, lp.Rate)
		}
		if lp.CacheRead != 0.05 || lp.CacheWrite5m != 0.625 || lp.CacheWrite1h != 1.00 {
			t.Errorf("%s long_prompt cache rates wrong: %+v", m, lp.Rate)
		}
	}
}

func TestCostAt_Haiku55PromptAtThresholdPricesStandard(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	cost, known := tab.CostAt(ClaudeCode, "claude-haiku-5-5", time.Time{}, 40_000, 10_000, 5_000, 5_000, 50_000, "")
	if !known || math.Abs(cost-0.011125) > 1e-9 {
		t.Errorf("cost=%v known=%v, want $0.011125", cost, known)
	}
}

func TestCostAt_Haiku55PromptOverThresholdPricesEveryTokenLong(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	// 10,001 input + 90,000 cache reads = 100,001 prompt tokens; the 1,000
	// output tokens pay the long-prompt output rate too.
	cost, known := tab.CostAt(ClaudeCode, "claude-haiku-5-5", time.Time{}, 10_001, 1_000, 0, 0, 90_000, "")
	want := (10_001*0.50 + 90_000*0.05 + 1_000*2.50) / 1_000_000
	if !known || math.Abs(cost-want) > 1e-9 {
		t.Errorf("cost=%v known=%v, want %v", cost, known, want)
	}
}

func TestCostAt_Haiku55CacheWritesCountTowardThreshold(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		cw5m, cw1h   int
		wantPerMToks float64
	}{
		{"5m writes cross", 50_001, 0, 50_000*0.50 + 1_000*2.50 + 50_001*0.625},
		{"1h writes cross", 0, 50_001, 50_000*0.50 + 1_000*2.50 + 50_001*1.00},
	} {
		cost, known := tab.CostAt(ClaudeCode, "claude-haiku-5-5", time.Time{}, 50_000, 1_000, tc.cw5m, tc.cw1h, 0, "")
		want := tc.wantPerMToks / 1_000_000
		if !known || math.Abs(cost-want) > 1e-9 {
			t.Errorf("%s: cost=%v known=%v, want %v", tc.name, cost, known, want)
		}
	}
}

func TestCostAt_Haiku55OutputDoesNotCountTowardThreshold(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	cost, known := tab.CostAt(ClaudeCode, "claude-haiku-5-5", time.Time{}, 1_000, 200_000, 0, 0, 0, "")
	want := (1_000*0.10 + 200_000*0.50) / 1_000_000
	if !known || math.Abs(cost-want) > 1e-9 {
		t.Errorf("cost=%v known=%v, want %v", cost, known, want)
	}
}

func TestCostAt_FastWinsOverLongPrompt(t *testing.T) {
	tab := &Table{Models: map[string]ModelPrice{
		"tiered": {
			Rate:       Rate{Input: 1, Output: 2},
			Fast:       &Rate{Input: 8, Output: 40},
			LongPrompt: &LongPromptRate{ThresholdTokens: 100, Rate: Rate{Input: 3, Output: 6}},
		},
	}}
	cost, known := tab.CostAt(ClaudeCode, "tiered", time.Time{}, 1_000_000, 1_000_000, 0, 0, 0, "fast")
	if !known || cost != 48 {
		t.Errorf("fast: cost=%v known=%v, want $48", cost, known)
	}
	cost, _ = tab.CostAt(ClaudeCode, "tiered", time.Time{}, 1_000_000, 1_000_000, 0, 0, 0, "")
	if cost != 9 {
		t.Errorf("standard over threshold: cost=%v, want $9", cost)
	}
}

func TestLoad_UserFileWithLongPromptTier(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prices.yaml")
	userYAML := `models:
  my-tiered-model:
    input_per_mtok: 1
    output_per_mtok: 5
    long_prompt:
      threshold_tokens: 200000
      input_per_mtok: 2
      output_per_mtok: 10
      cache_read_per_mtok: 0.2
      cache_write_5m_per_mtok: 2.5
      cache_write_1h_per_mtok: 4
`
	if err := os.WriteFile(path, []byte(userYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	tab, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := tab.Models["my-tiered-model"]
	if !ok {
		t.Fatal("my-tiered-model not added")
	}
	if p.LongPrompt == nil {
		t.Fatal("long_prompt tier not loaded")
	}
	want := LongPromptRate{ThresholdTokens: 200_000, Rate: Rate{Input: 2, Output: 10, CacheRead: 0.2, CacheWrite5m: 2.5, CacheWrite1h: 4}}
	if *p.LongPrompt != want {
		t.Errorf("long_prompt = %+v, want %+v", *p.LongPrompt, want)
	}
}

func TestTable_EffectiveRate(t *testing.T) {
	std := Rate{Input: 5, Output: 25, CacheRead: 2, CacheWrite5m: 6, CacheWrite1h: 10}
	old := Rate{Input: 5, Output: 25, CacheRead: 1, CacheWrite5m: 4, CacheWrite1h: 8}
	fast := Rate{Input: 10, Output: 50, CacheRead: 4, CacheWrite5m: 12, CacheWrite1h: 20}
	long := Rate{Input: 7, Output: 30, CacheRead: 3, CacheWrite5m: 9, CacheWrite1h: 14}
	tbl := &Table{Models: map[string]ModelPrice{
		"m": {
			Rate:       std,
			Rates:      []RatePeriod{{Until: mustTime(t, "2026-04-30T00:00:00Z"), Rate: old}},
			Fast:       &fast,
			LongPrompt: &LongPromptRate{ThresholdTokens: 1000, Rate: long},
		},
		"plain": {Rate: std},
	}}
	apr, may := mustTime(t, "2026-04-29T12:00:00Z"), mustTime(t, "2026-05-01T12:00:00Z")
	cases := []struct {
		name   string
		model  string
		ts     time.Time
		prompt int
		speed  string
		want   Rate
	}{
		{"standard, old period", "m", apr, 10, "", old},
		{"standard, current period", "m", may, 10, "standard", std},
		{"at threshold stays standard", "m", may, 1000, "", std},
		{"long prompt", "m", may, 1001, "", long},
		{"long prompt ignores period", "m", apr, 1001, "", long},
		{"fast", "m", may, 10, "fast", fast},
		{"fast wins over long prompt", "m", may, 5000, "fast", fast},
		{"fast without Fast rate is standard", "plain", may, 5000, "fast", std},
	}
	for _, c := range cases {
		r, ok := tbl.EffectiveRate(ClaudeCode, c.model, c.ts, c.prompt, c.speed)
		if !ok || r != c.want {
			t.Errorf("%s: EffectiveRate = %+v, %v; want %+v, true", c.name, r, ok, c.want)
		}
		// CostAt prices at exactly this rate: put the whole prompt in one
		// cache bucket at a time and compare.
		for _, tok := range []struct {
			cc5, cc1, cr int
			per          float64
		}{{c.prompt, 0, 0, c.want.CacheWrite5m}, {0, c.prompt, 0, c.want.CacheWrite1h}, {0, 0, c.prompt, c.want.CacheRead}} {
			got, _ := tbl.CostAt(ClaudeCode, c.model, c.ts, 0, 0, tok.cc5, tok.cc1, tok.cr, c.speed)
			if want := float64(c.prompt) * tok.per / 1e6; math.Abs(got-want) > 1e-12 {
				t.Errorf("%s: CostAt(%+v) = %v, want %v", c.name, tok, got, want)
			}
		}
	}
	if r, ok := tbl.EffectiveRate(ClaudeCode, "nope", time.Time{}, 0, ""); ok || r != (Rate{}) {
		t.Errorf("unknown model = %+v, %v; want zero, false", r, ok)
	}
}

func writePrices(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "prices.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The bundled table and a user file in today's bare form both read as
// provider claude-code: the bare models: map is Claude Code's.
func TestLoad_BareModelsIsClaudeCode(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tab.Providers[ClaudeCode].Models["claude-opus-4-7"]; !ok {
		t.Fatalf("bundled claude-opus-4-7 not under providers[%s]: %+v", ClaudeCode, tab.Providers)
	}
	if cost, known := tab.CostAt(ClaudeCode, "claude-sonnet-5", time.Time{}, 1_000_000, 0, 0, 0, 0, ""); !known || math.Abs(cost-2) > 0.001 {
		t.Errorf("claude-code/claude-sonnet-5 = %v, %v; want 2, true", cost, known)
	}
	if _, known := tab.CostAt("codex", "claude-sonnet-5", time.Time{}, 1_000_000, 0, 0, 0, 0, ""); known {
		t.Error("a Claude Code model priced under provider codex")
	}

	path := writePrices(t, `models:
  my-bare-model:
    input_per_mtok: 7
`)
	tab, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cost, known := tab.CostAt(ClaudeCode, "my-bare-model", time.Time{}, 1_000_000, 0, 0, 0, 0, ""); !known || math.Abs(cost-7) > 0.001 {
		t.Errorf("bare user model = %v, %v; want 7, true under claude-code", cost, known)
	}
}

func TestLoad_ProvidersMap(t *testing.T) {
	path := writePrices(t, `providers:
  codex:
    models:
      gpt-6:
        input_per_mtok: 3
        output_per_mtok: 12
  claude-code:
    models:
      my-claude-model:
        input_per_mtok: 4
`)
	tab, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cost, known := tab.CostAt("codex", "gpt-6", time.Time{}, 1_000_000, 1_000_000, 0, 0, 0, ""); !known || math.Abs(cost-15) > 0.001 {
		t.Errorf("codex/gpt-6 = %v, %v; want 15, true", cost, known)
	}
	if cost, known := tab.CostAt(ClaudeCode, "my-claude-model", time.Time{}, 1_000_000, 0, 0, 0, 0, ""); !known || math.Abs(cost-4) > 0.001 {
		t.Errorf("claude-code/my-claude-model = %v, %v; want 4, true", cost, known)
	}
	if _, known := tab.CostAt(ClaudeCode, "gpt-6", time.Time{}, 1_000_000, 0, 0, 0, 0, ""); known {
		t.Error("a codex model priced under provider claude-code")
	}
	if _, known := tab.CostAt(ClaudeCode, "claude-opus-4-7", time.Time{}, 1_000_000, 0, 0, 0, 0, ""); !known {
		t.Error("bundled Claude Code model lost after a providers: overlay")
	}
}

func TestCostAt_UnknownProviderModel(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	for _, pm := range [][2]string{{"codex", "codex-unlisted-model"}, {"nope", "claude-opus-4-7"}, {ClaudeCode, "gpt-6-astra"}} {
		cost, known := tab.CostAt(pm[0], pm[1], time.Time{}, 1_000_000, 1_000_000, 0, 0, 0, "")
		if known || cost != 0 {
			t.Errorf("%s/%s: cost=%v known=%v, want 0, false", pm[0], pm[1], cost, known)
		}
		if r, ok := tab.EffectiveRate(pm[0], pm[1], time.Time{}, 0, ""); ok || r != (Rate{}) {
			t.Errorf("%s/%s: EffectiveRate = %+v, %v; want zero, false", pm[0], pm[1], r, ok)
		}
	}
}

func TestLoad_OverlayProviderModel(t *testing.T) {
	path := writePrices(t, `providers:
  codex:
    models:
      gpt-6:
        input_per_mtok: 5
models:
  claude-sonnet-5:
    input_per_mtok: 1
`)
	tab, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cost, known := tab.CostAt("codex", "gpt-6", time.Time{}, 1_000_000, 0, 0, 0, 0, ""); !known || math.Abs(cost-5) > 0.001 {
		t.Errorf("added codex/gpt-6 = %v, %v; want 5, true", cost, known)
	}
	if cost, _ := tab.CostAt(ClaudeCode, "claude-sonnet-5", time.Time{}, 1_000_000, 0, 0, 0, 0, ""); math.Abs(cost-1) > 0.001 {
		t.Errorf("bare overlay of claude-sonnet-5 = %v, want 1", cost)
	}

	// A second user file replaces the codex model the first one added, per
	// (provider, model): overlay a table that already holds codex/gpt-6.
	base, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	user, err := parseTable([]byte(`providers:
  codex:
    models:
      gpt-6:
        input_per_mtok: 9
      gpt-6-mini:
        input_per_mtok: 0.5
`))
	if err != nil {
		t.Fatal(err)
	}
	base.overlay(user)
	if cost, _ := base.CostAt("codex", "gpt-6", time.Time{}, 1_000_000, 0, 0, 0, 0, ""); math.Abs(cost-9) > 0.001 {
		t.Errorf("replaced codex/gpt-6 = %v, want 9", cost)
	}
	if cost, known := base.CostAt("codex", "gpt-6-mini", time.Time{}, 1_000_000, 0, 0, 0, 0, ""); !known || math.Abs(cost-0.5) > 0.001 {
		t.Errorf("added codex/gpt-6-mini = %v, %v; want 0.5, true", cost, known)
	}
	if cost, _ := base.CostAt(ClaudeCode, "claude-sonnet-5", time.Time{}, 1_000_000, 0, 0, 0, 0, ""); math.Abs(cost-1) > 0.001 {
		t.Errorf("claude-sonnet-5 after codex-only overlay = %v, want 1", cost)
	}
}

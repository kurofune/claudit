package pricing

import (
	"testing"
	"time"
)

func TestDefault_AntigravityRates(t *testing.T) {
	tab, err := LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		model, day string
		want       Rate
	}{
		{"gemini-4-neon", "2026-12-28", Rate{Input: 3, Output: 15, CacheRead: 0.15}},
		{"gemini-4-hydrogen", "2026-12-28", Rate{Input: 1.5, Output: 7.5, CacheRead: 0.075}},
		{"gemini-4-neon-high", "2026-12-28", Rate{Input: 3, Output: 15, CacheRead: 0.15}},
		{"gemini-4-neon-b", "2026-12-28", Rate{Input: 3, Output: 15, CacheRead: 0.15}},
		{"gemini-4-hydrogen-tiered-high", "2026-12-28", Rate{Input: 1.5, Output: 7.5, CacheRead: 0.075}},
		{"gemini-4-hydrogen-tiered-xhigh", "2026-12-28", Rate{Input: 1.5, Output: 7.5, CacheRead: 0.075}},
		{"gemini-helium", "2026-12-28", Rate{Input: 1.5, Output: 7.5, CacheRead: 0.075}},
		{"gemini-4-carbon", "2026-11-30", Rate{Input: 2, Output: 10, CacheRead: 0.1}},
		{"gemini-4-carbon", "2026-12-01", Rate{Input: 4, Output: 20, CacheRead: 0.2}},
	}
	for _, c := range cases {
		ts, err := time.Parse(time.DateOnly, c.day)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := tab.EffectiveRate("antigravity", c.model, ts, 500_000, ""); !ok || got != c.want {
			t.Errorf("antigravity/%s on %s = %+v (known %v), want %+v", c.model, c.day, got, ok, c.want)
		}
	}
}

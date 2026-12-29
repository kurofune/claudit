package codex

import (
	"io"
	"strings"
	"testing"
)

// zeros yields n '0' bytes without holding them.
type zeros struct{ n int }

func (z *zeros) Read(p []byte) (int, error) {
	if z.n == 0 {
		return 0, io.EOF
	}
	n := min(len(p), z.n)
	for i := range p[:n] {
		p[i] = '0'
	}
	z.n -= n
	return n, nil
}

// Codex writes the whole replaced history into a compacted record: 85 MB on
// one line in a real 15 GB rollout.
func TestParseFile_TurnsAfterAHugeCompactedLineSurvive(t *testing.T) {
	const usage = `{"timestamp":"2026-12-18T00:00:0%T","type":"token_usage_record","payload":{"response_id":"%T","usage":{"input_tokens":10,"output_tokens":1}}}` + "\n"
	r := io.MultiReader(
		strings.NewReader(strings.NewReplacer("0%T", "01Z", "%T", "r1").Replace(usage)),
		strings.NewReader(`{"timestamp":"2026-12-18T00:00:02Z","type":"compacted","payload":{"message":"`),
		&zeros{n: 70 << 20},
		strings.NewReader("\"}}\n"),
		strings.NewReader(strings.NewReplacer("0%T", "03Z", "%T", "r2").Replace(usage)),
	)
	res, err := ParseFile(r, "rollout-2026-12-18T00-00-00-01a284a8-0853-7f52-beb7-1e0c0311c770.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Turns) != 2 || res.Malformed != 0 {
		t.Errorf("got %d turns, %d malformed; want both turns around the compaction", len(res.Turns), res.Malformed)
	}
	if len(res.CompactBoundaries) != 1 || res.CompactBoundaries[0].Timestamp.Second() != 2 {
		t.Errorf("CompactBoundaries = %+v, want the one at second 2", res.CompactBoundaries)
	}
}

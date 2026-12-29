package corpus

import (
	"bytes"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/kurofune/claudit/v2/internal/parse"
	"github.com/kurofune/claudit/v2/internal/provider"
)

func storedJob(t *testing.T, src provider.Source, path string) fileJob {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fileJob{src: src, path: path, size: info.Size(), mod: info.ModTime()}
}

func openStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func norm(r parse.Result) string { return fmt.Sprintf("%+v", r) }

// realLogs is every plain-line fixture of both parsers.
func realLogs(t *testing.T) map[string]provider.Source {
	t.Helper()
	out := map[string]provider.Source{}
	for pattern, src := range map[string]provider.Source{
		"../parse/testdata/*.jsonl":       provider.NewClaudeCode(""),
		"../parse/codex/testdata/*.jsonl": provider.NewCodex(""),
	} {
		paths, err := filepath.Glob(pattern)
		if err != nil || len(paths) == 0 {
			t.Fatalf("no fixtures for %s (%v)", pattern, err)
		}
		for _, p := range paths {
			out[p] = src
		}
	}
	return out
}

// A log read in pieces as it grows, cut at every line and in the middle of
// lines, yields at each step what reading it whole then yields, whether one
// Store follows it throughout or each step is a new process.
func TestStore_GrownLogEqualsFullParse(t *testing.T) {
	for fixture, src := range realLogs(t) {
		body, err := os.ReadFile(fixture)
		if err != nil {
			t.Fatal(err)
		}
		var cuts []int
		for i, b := range body {
			if b == '\n' {
				cuts = append(cuts, i+1)
				if i+40 < len(body) {
					cuts = append(cuts, i+40)
				}
			}
		}
		cuts = append(cuts, len(body))
		sort.Ints(cuts)
		for _, restart := range []bool{false, true} {
			log := filepath.Join(t.TempDir(), filepath.Base(fixture))
			storeDir := t.TempDir()
			store := openStore(t, storeDir)
			for _, n := range cuts {
				if err := os.WriteFile(log, body[:n], 0o600); err != nil {
					t.Fatal(err)
				}
				if restart {
					store = openStore(t, storeDir)
				}
				job := storedJob(t, src, log)
				want, werr := parseWhole(job)
				got, gerr := store.parse(job)
				if werr != nil || gerr != nil {
					t.Fatalf("%s at %d: errors %v, %v", fixture, n, werr, gerr)
				}
				if norm(got) != norm(want) {
					t.Fatalf("%s at %d bytes (restart %v):\n got %+v\nwant %+v", fixture, n, restart, got, want)
				}
			}
		}
	}
}

// countingSource counts the bytes its line parsers are handed.
type countingSource struct {
	*provider.ClaudeCode
	version string
	bytes   *int
}

func (c countingSource) ParserVersion() string { return c.version }

func (c countingSource) LineParser(path string) parse.LineParser {
	return &countingParser{Lines: c.ClaudeCode.LineParser(path), n: c.bytes}
}

type countingParser struct {
	Lines parse.LineParser
	n     *int
}

func (c *countingParser) Skim(h []byte) bool   { return c.Lines.Skim(h) }
func (c *countingParser) Result() parse.Result { return c.Lines.Result() }
func (c *countingParser) Line(b []byte, s bool) {
	*c.n += len(b)
	c.Lines.Line(b, s)
}
func (c *countingParser) GobEncode() ([]byte, error) {
	var b bytes.Buffer
	err := gob.NewEncoder(&b).Encode(c.Lines)
	return b.Bytes(), err
}
func (c *countingParser) GobDecode(b []byte) error {
	return gob.NewDecoder(bytes.NewReader(b)).Decode(c.Lines)
}

func TestStore_ReadsOnlyWhatIsNew(t *testing.T) {
	log := filepath.Join(t.TempDir(), "s.jsonl")
	line := func(i int) string {
		return mkAssistantLine(fmt.Sprint("u", i), "", time.Unix(int64(1e9+i), 0).UTC()) + "\n"
	}
	var body strings.Builder
	for i := range 50 {
		body.WriteString(line(i))
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(log, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := 0
	src := countingSource{provider.NewClaudeCode(""), "v1", &read}
	dir := t.TempDir()
	step := func(name string, store *Store, wantTurns, wantRead int) {
		t.Helper()
		read = 0
		res, err := store.parse(storedJob(t, src, log))
		if err != nil || len(res.Turns) != wantTurns {
			t.Errorf("%s: %d turns, err %v; want %d", name, len(res.Turns), err, wantTurns)
		}
		if read != wantRead {
			t.Errorf("%s: read %d bytes of lines, want %d", name, read, wantRead)
		}
	}
	size := func(from, to int) int {
		n := 0
		for i := from; i < to; i++ {
			n += len(line(i)) - 1
		}
		return n
	}

	write(body.String())
	step("first read", openStore(t, dir), 50, size(0, 50))
	step("unchanged after a restart", openStore(t, dir), 50, 0)

	body.WriteString(line(50))
	write(body.String())
	store := openStore(t, dir)
	step("one line more after a restart", store, 51, size(50, 51))
	body.WriteString(line(51))
	write(body.String())
	step("one line more while running", store, 52, size(51, 52))

	rewritten := strings.ReplaceAll(body.String(), `"u4`, `"w4`) + line(52)
	write(rewritten)
	step("rewritten and longer", store, 53, len(rewritten)-53)

	src.version = "v2"
	step("another parser version", openStore(t, dir), 53, len(rewritten)-53)

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(path, b[:len(b)/2], 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	step("damaged entry", openStore(t, dir), 53, len(rewritten)-53)
}

func TestStore_ResultsDoNotChangeUnderReaders(t *testing.T) {
	for fixture, src := range realLogs(t) {
		p := src.(provider.Appended).LineParser(fixture)
		body, err := os.ReadFile(fixture)
		if err != nil {
			t.Fatal(err)
		}
		var results []parse.Result
		var saw []string
		for _, line := range strings.Split(string(body), "\n") {
			p.Line([]byte(line), false)
			r := p.Result()
			results, saw = append(results, r), append(saw, norm(r))
		}
		for i, r := range results {
			if norm(r) != saw[i] {
				t.Fatalf("%s: the result after line %d changed as later lines came", fixture, i+1)
			}
		}
	}
}

// archiveSource is a Codex Source counting its whole-file parses.
type archiveSource struct {
	*provider.Codex
	parses *int
}

func (a archiveSource) ParseFile(r io.Reader, path string) (parse.Result, error) {
	*a.parses++
	return a.Codex.ParseFile(r, path)
}

func TestStore_ArchiveIsParsedOnce(t *testing.T) {
	fixtures, err := filepath.Glob("../parse/codex/testdata/*.jsonl")
	if err != nil || len(fixtures) == 0 {
		t.Fatalf("no fixtures (%v)", err)
	}
	body, err := os.ReadFile(fixtures[0])
	if err != nil {
		t.Fatal(err)
	}
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), filepath.Base(fixtures[0])+".zst")
	if err := os.WriteFile(log, enc.EncodeAll(body, nil), 0o600); err != nil {
		t.Fatal(err)
	}
	parses := 0
	job := storedJob(t, archiveSource{provider.NewCodex(""), &parses}, log)
	dir := t.TempDir()
	first, err := openStore(t, dir).parse(job)
	if err != nil {
		t.Fatal(err)
	}
	second, err := openStore(t, dir).parse(job)
	if err != nil {
		t.Fatal(err)
	}
	if parses != 1 || norm(first) != norm(second) {
		t.Errorf("archive parsed %d times, results equal: %v; want once and equal", parses, norm(first) == norm(second))
	}
}

func TestStore_PruneDropsOnlyDeletedLogs(t *testing.T) {
	dir, logs := t.TempDir(), t.TempDir()
	src := provider.NewClaudeCode("")
	store := openStore(t, dir)
	for _, name := range []string{"kept.jsonl", "gone.jsonl"} {
		path := filepath.Join(logs, name)
		writeJSONL(t, path, mkAssistantLine("u1", "", time.Now()))
		if _, err := store.parse(storedJob(t, src, path)); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(store.entryPath(path), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(logs, "gone.jsonl")); err != nil {
		t.Fatal(err)
	}
	store.Prune()
	if _, err := os.Stat(store.entryPath(filepath.Join(logs, "kept.jsonl"))); err != nil {
		t.Errorf("entry of a log that exists: %v", err)
	}
	if _, err := os.Stat(store.entryPath(filepath.Join(logs, "gone.jsonl"))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("entry of a deleted log: err %v, want it gone", err)
	}
}

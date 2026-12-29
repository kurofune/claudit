package corpus

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/kurofune/claudit/v2/internal/parse"
	"github.com/kurofune/claudit/v2/internal/provider"
)

func agedLog(t *testing.T, path, uuid string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	writeJSONL(t, path, mkAssistantLine(uuid, "", at))
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func heldTurns(c *Cache) []string {
	var out []string
	for _, t := range c.Snapshot().Turns {
		out = append(out, t.UUID)
	}
	slices.Sort(out)
	return out
}

func wantTurns(t *testing.T, c *Cache, when string, want ...string) {
	t.Helper()
	if got := heldTurns(c); !slices.Equal(got, want) {
		t.Errorf("%s: turns %v, want %v", when, got, want)
	}
}

const day = 24 * time.Hour

// Changing the date range loads what the wider range adds; narrowing it, or a
// poll in between, neither drops nor loads anything.
func TestCover_LoadsOnlyTheWindowAskedFor(t *testing.T) {
	dir := t.TempDir()
	agedLog(t, filepath.Join(dir, "p", "new.jsonl"), "new", day)
	agedLog(t, filepath.Join(dir, "p", "mid.jsonl"), "mid", 20*day)
	agedLog(t, filepath.Join(dir, "p", "old.jsonl"), "old", 90*day)
	c := New(provider.NewClaudeCode(dir))
	ctx := context.Background()
	cover := func(since time.Time) {
		t.Helper()
		if err := c.Cover(ctx, since); err != nil {
			t.Fatal(err)
		}
	}

	cover(time.Now().Add(-7 * day))
	wantTurns(t, c, "7 days", "new")
	if _, err := c.Refresh(); err != nil {
		t.Fatal(err)
	}
	wantTurns(t, c, "7 days, polled", "new")

	cover(time.Now().Add(-30 * day))
	wantTurns(t, c, "30 days", "mid", "new")
	gen := c.Snapshot().Generation
	cover(time.Now().Add(-7 * day))
	if got := c.Snapshot().Generation; got != gen {
		t.Errorf("narrowing republished: generation %d, want %d", got, gen)
	}
	wantTurns(t, c, "back to 7 days", "mid", "new")

	cover(time.Time{})
	wantTurns(t, c, "all time", "mid", "new", "old")
	if p := c.Progress(); p != (Progress{}) {
		t.Errorf("Progress with no load under way = %+v", p)
	}
}

// An old log that is written to again joins the window it left.
func TestCover_OldLogWrittenAgainIsLoaded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p", "old.jsonl")
	agedLog(t, path, "old", 90*day)
	c := New(provider.NewClaudeCode(dir))
	if err := c.Cover(context.Background(), time.Now().Add(-7*day)); err != nil {
		t.Fatal(err)
	}
	wantTurns(t, c, "before")
	if err := os.Chtimes(path, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Refresh(); err != nil {
		t.Fatal(err)
	}
	wantTurns(t, c, "after", "old")
}

// A sub-agent still running in the window brings the session that started it,
// however long ago that was last written.
func TestCover_LoadsTheSessionASubagentCameFrom(t *testing.T) {
	dir := t.TempDir()
	agedLog(t, filepath.Join(dir, "p", "parent.jsonl"), "parent", 60*day)
	agedLog(t, filepath.Join(dir, "p", "parent", "subagents", "agent-a1.jsonl"), "child", day)
	agedLog(t, filepath.Join(dir, "p", "other.jsonl"), "other", 60*day)
	c := New(provider.NewClaudeCode(dir))
	if err := c.Cover(context.Background(), time.Now().Add(-7*day)); err != nil {
		t.Fatal(err)
	}
	wantTurns(t, c, "7 days", "child", "parent")
}

// gatedSource parses nothing until gate is closed.
type gatedSource struct {
	provider.Source
	gate chan struct{}
}

func (g gatedSource) ParseFile(r io.Reader, path string) (parse.Result, error) {
	<-g.gate
	return g.Source.ParseFile(r, path)
}

// A caller that leaves is let go at once; the load it started carries on,
// reports how far it is, and serves the next caller.
func TestCover_CallerMayLeaveALoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p", "new.jsonl")
	agedLog(t, path, "new", day)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	c := New(gatedSource{provider.NewClaudeCode(dir), gate})
	since := time.Now().Add(-7 * day)

	ctx, cancel := context.WithCancel(context.Background())
	left := make(chan error, 1)
	go func() { left <- c.Cover(ctx, since) }()
	want := Progress{TotalFiles: 1, TotalBytes: info.Size()}
	for deadline := time.Now().Add(5 * time.Second); c.Progress() != want; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("Progress = %+v, want %+v", c.Progress(), want)
		}
	}
	cancel()
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Errorf("Cover after cancel = %v", err)
	}
	if c.Covers(since) {
		t.Error("Covers is true before the load finished")
	}
	close(gate)
	if err := c.Cover(context.Background(), since); err != nil {
		t.Fatal(err)
	}
	wantTurns(t, c, "after the load", "new")
}

// The order of a snapshot's turns decides which of two tied replays counts,
// so it is the same on every load.
func TestSnapshot_FilesAreInPathOrder(t *testing.T) {
	dir := t.TempDir()
	var want []string
	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		agedLog(t, filepath.Join(dir, "p", n+".jsonl"), n, day)
		want = append(want, n)
	}
	c := New(provider.NewClaudeCode(dir))
	if _, err := c.Refresh(); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, turn := range c.Snapshot().Turns {
		got = append(got, turn.UUID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("turns in order %v, want %v", got, want)
	}
}

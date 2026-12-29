package provider

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/kurofune/claudit/v2/internal/parse"
)

func TestAntigravity_WalkYieldsDatabases(t *testing.T) {
	home := t.TempDir()
	cli := filepath.Join(home, "cli")
	one, two := filepath.Join(home, "acp", "one", "conversations"), filepath.Join(home, "acp", "two", "conversations")
	want := []string{filepath.Join(cli, "a.db"), filepath.Join(one, "b.db"), filepath.Join(two, "c.db")}
	for _, p := range want {
		touch(t, p)
	}
	for _, p := range []string{filepath.Join(cli, "a.db-shm"), filepath.Join(cli, "notes.txt"), filepath.Join(cli, "sub", "d.db")} {
		touch(t, p)
	}
	a := NewAntigravity(cli, filepath.Join(home, "acp", "*", "conversations"), filepath.Join(home, "absent"))
	var got []string
	if err := a.Walk(time.Time{}, func(path string, _ time.Time, size int64) {
		got = append(got, path)
		if size != 3 {
			t.Errorf("%s size = %d, want 3", path, size)
		}
	}); err != nil {
		t.Fatalf("a missing root failed the walk: %v", err)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("walk = %v, want %v", got, want)
	}
}

// A conversation in progress grows only its write-ahead log, which must count
// as the conversation's own change.
func TestAntigravity_WalkCountsTheWriteAheadLog(t *testing.T) {
	root := t.TempDir()
	db := filepath.Join(root, "a.db")
	touch(t, db)
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(db, old, old); err != nil {
		t.Fatal(err)
	}
	sizes := func() (out []int64) {
		if err := NewAntigravity(root).Walk(time.Now().Add(-time.Hour), func(_ string, _ time.Time, size int64) { out = append(out, size) }); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := sizes(); got != nil {
		t.Errorf("an old database was walked: %v", got)
	}
	touch(t, db+"-wal")
	if got := sizes(); !reflect.DeepEqual(got, []int64{6}) {
		t.Errorf("sizes = %v, want the database and its log as one of 6 bytes", got)
	}
}

func TestAntigravity_Threads(t *testing.T) {
	a := NewAntigravity("")
	if a.Name() != "antigravity" || a.LogID("/x/abc.db") != "abc" {
		t.Errorf("Name/LogID = %q/%q", a.Name(), a.LogID("/x/abc.db"))
	}
	if got := a.ParentLogID("", parse.Result{ParentLinks: []parse.ParentLink{{UUID: "abc", ParentUUID: "root"}}}); got != "root" {
		t.Errorf("ParentLogID = %q, want root", got)
	}
	if got := a.ParentLogID("", parse.Result{}); got != "" {
		t.Errorf("ParentLogID of a root = %q", got)
	}
}

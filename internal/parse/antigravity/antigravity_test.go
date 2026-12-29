package antigravity

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kurofune/claudit/v2/internal/parse"
	"github.com/kurofune/claudit/v2/internal/parse/antigravity/agytest"
)

func second(n int) time.Time { return time.Unix(agytest.Epoch+int64(n), 0).UTC() }

func write(t *testing.T, id string, c agytest.Conversation) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), id+".db")
	agytest.Write(t, path, c)
	return path
}

func parsed(t *testing.T, path string) parse.Result {
	t.Helper()
	res, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestParseFile_TurnsCarryModelUsageAndTheirPrompt(t *testing.T) {
	first, second1 := agytest.Usage(1532, 100, 20, 0, "r1"), agytest.Usage(1532, 30, 40, 100, "r2")
	path := write(t, "conv", agytest.Conversation{
		CWD: "/p/app",
		Steps: []agytest.Step{
			agytest.Prompt(0, "<t3_code_instructions>be brief</t3_code_instructions>\n<user_request>\nfix it\n</user_request>"),
			agytest.Reply(1, first, "On it.", "hm"),
			agytest.Reply(5, second1, "Done.", ""),
		},
		// The second reply has no generation row: its model number names it.
		Generations: [][]byte{agytest.Generation("gemini-4-neon", first, "0")},
	})
	res := parsed(t, path)

	if len(res.UserMessages) != 1 || res.UserMessages[0].Text != "fix it" || res.UserMessages[0].CWD != filepath.FromSlash("/p/app") {
		t.Fatalf("prompts = %+v, want the person's own words", res.UserMessages)
	}
	if len(res.Turns) != 2 {
		t.Fatalf("turns = %d, want 2", len(res.Turns))
	}
	want := parse.Turn{
		Provider: "antigravity", SessionID: "conv", MessageID: "r1", UUID: "conv:1", ParentUUID: res.UserMessages[0].UUID,
		Timestamp: second(1), EndTimestamp: second(2), CWD: filepath.FromSlash("/p/app"), Model: "gemini-4-neon", SourceFile: path,
		Usage: parse.Usage{InputTokens: 100, OutputTokens: 20}, Text: "On it.", Thinking: "hm",
	}
	if !reflect.DeepEqual(res.Turns[0], want) {
		t.Errorf("turn = %+v\nwant   %+v", res.Turns[0], want)
	}
	if got := res.Turns[1]; got.Model != "gemini-4-neon" || got.Usage != (parse.Usage{InputTokens: 30, OutputTokens: 40, CacheReadTokens: 100}) {
		t.Errorf("second turn = %s %+v", got.Model, got.Usage)
	}
}

func TestParseFile_AddsGenerationsNoStepRecords(t *testing.T) {
	listed, lost := agytest.Usage(1532, 1, 1, 0, "r1"), agytest.Usage(1530, 7, 8, 9, "r-lost")
	res := parsed(t, write(t, "conv", agytest.Conversation{
		Steps: []agytest.Step{agytest.Prompt(0, "go"), agytest.Reply(1, listed, "", ""), agytest.Prompt(9, "more")},
		Generations: [][]byte{
			agytest.Generation("gemini-4-neon", listed, "0"),
			agytest.Generation("gemini-4-hydrogen-tiered-high", lost, "1"),
			agytest.Generation("", agytest.Msg(1, 1532), "1"), // never got a response
		},
	}))
	if len(res.Turns) != 2 {
		t.Fatalf("turns = %+v, want the listed and the lost one", res.Turns)
	}
	got := res.Turns[1]
	if got.MessageID != "r-lost" || got.Model != "gemini-4-hydrogen-tiered-high" || got.Usage.OutputTokens != 8 || !got.Timestamp.Equal(second(1)) {
		t.Errorf("lost generation = %+v", got)
	}
}

func TestParseFile_ToolCallsJoinTheReplyThatMadeThem(t *testing.T) {
	ran := func(cmd string, exit int, out string) []byte {
		return agytest.Msg(10, agytest.Msg(3, agytest.Msg(1, cmd, 3, exit, 4, out)))
	}
	res := parsed(t, write(t, "conv", agytest.Conversation{
		Steps: []agytest.Step{
			agytest.Prompt(0, "go"),
			agytest.Reply(1, agytest.Usage(1, 1, 1, 0, "r1"), "", ""),
			agytest.Tool(2, 3, "c-ok", "run_command", map[string]string{"CommandLine": "go test ./..."}, "ok", ran("go test ./...", 0, "ok")),
			agytest.Tool(4, 3, "c-exit", "run_command", map[string]string{"CommandLine": "false"}, "", ran("false", 1, "boom")),
			agytest.Tool(6, 5, "c-cleared", "run_command", nil, "", ran("ls -la", 0, "")),
			agytest.Tool(8, 5, "c-read", "read_file", nil, "", agytest.Msg(9, agytest.Msg(2, agytest.Msg(1, "file:///p/my%20app/main.go")))),
			agytest.Tool(10, 3, "c-edit", "edit_file", map[string]string{"Path": "/p/a.go"}, "", agytest.Msg(9, agytest.Msg(4, agytest.Msg(2, agytest.Msg(1, 3, 2, 2))))),
			agytest.Tool(12, 7, "c-error", "search_web", map[string]string{"query": "gemini"}, "", nil),
			agytest.Tool(14, 2, "c-running", "generate_image", map[string]string{"Name": "x"}, "", nil),
		},
	}))
	if len(res.Turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(res.Turns))
	}
	type use struct{ id, name, input string }
	var uses []use
	for _, u := range res.Turns[0].ToolUses {
		uses = append(uses, use{u.ID, u.Name, u.Input})
	}
	wantUses := []use{
		{"c-ok", "Bash", "go test ./..."}, {"c-exit", "Bash", "false"}, {"c-cleared", "Bash", "ls -la"},
		{"c-read", "Read", filepath.FromSlash("/p/my app/main.go")}, {"c-edit", "Edit", "/p/a.go"}, {"c-error", "WebSearch", `{"query":"gemini"}`},
		{"c-running", "generate_image", `{"Name":"x"}`},
	}
	if !reflect.DeepEqual(uses, wantUses) {
		t.Errorf("tool uses = %+v\nwant        %+v", uses, wantUses)
	}
	type outcome struct {
		id, content string
		failed      bool
		rows        int
	}
	var results []outcome
	for _, r := range res.ToolResults {
		results = append(results, outcome{r.ToolUseID, r.Content, r.IsError, r.Rows})
	}
	wantResults := []outcome{{"c-ok", "ok", false, 0}, {"c-exit", "boom", true, 0}, {"c-cleared", "", false, 0},
		{"c-read", "", false, 0}, {"c-edit", "", false, 5}, {"c-error", "", true, 0}}
	if !reflect.DeepEqual(results, wantResults) {
		t.Errorf("results = %+v\nwant      %+v", results, wantResults)
	}
}

func TestParseFile_SubagentNamesTheCallThatStartedIt(t *testing.T) {
	res := parsed(t, write(t, "child", agytest.Conversation{
		Parent: "root",
		Steps: []agytest.Step{
			agytest.Spawned(0, "root", "call-7", "Reviewer", "research", "look at it"),
			agytest.Reply(1, agytest.Usage(1, 1, 1, 0, "r1"), "ok", ""),
			agytest.Compaction(5),
		},
	}))
	if len(res.UserMessages) != 1 || res.UserMessages[0].Text != "look at it" {
		t.Errorf("prompts = %+v", res.UserMessages)
	}
	want := parse.SubagentMeta{AgentType: "research", Description: "Reviewer", ToolUseID: "call-7"}
	if len(res.Turns) != 1 || !res.Turns[0].Sidechain || res.Turns[0].Subagent == nil || *res.Turns[0].Subagent != want {
		t.Errorf("turns = %+v, want one sub-agent turn with %+v", res.Turns, want)
	}
	if !reflect.DeepEqual(res.ParentLinks, []parse.ParentLink{{UUID: "child", ParentUUID: "root"}}) {
		t.Errorf("links = %+v", res.ParentLinks)
	}
	if len(res.CompactBoundaries) != 1 || !res.CompactBoundaries[0].Timestamp.Equal(second(5)) {
		t.Errorf("compactions = %+v", res.CompactBoundaries)
	}
}

func TestReadBack_WholeTexts(t *testing.T) {
	long := func(end string) string { return strings.Repeat("x", 30_000) + end }
	path := write(t, "conv", agytest.Conversation{Steps: []agytest.Step{
		agytest.Prompt(0, long("PROMPT")),
		agytest.Reply(1, agytest.Usage(1, 1, 1, 0, "r1"), long("TEXT"), long("THINK")),
		agytest.Tool(2, 3, "c1", "run_command", map[string]string{"CommandLine": long("CMD")}, long("OUT"), nil),
	}})
	if res := parsed(t, path); len(res.UserMessages[0].Text) >= 30_000 || len(res.Turns[0].Text) >= 30_000 || len(res.Turns[0].ToolUses[0].Input) >= 30_000 {
		t.Error("the parse keeps whole texts, want snippets")
	}
	d, found, err := FindToolUseDetail(path, "c1")
	if err != nil || !found || d.Name != "Bash" || d.Status != "ok" || d.Input != long("CMD") || d.Output != long("OUT") {
		t.Errorf("detail found %v, err %v, %s/%s, input %d, output %d", found, err, d.Name, d.Status, len(d.Input), len(d.Output))
	}
	if _, found, err := FindToolUseDetail(path, "nope"); found || err != nil {
		t.Errorf("unknown call: found %v, err %v", found, err)
	}
	got, err := FindTexts(path, parse.TextRequest{
		Turns: map[string]bool{"conv:1": true}, Users: map[string]bool{"conv:0": true}, Tools: map[string]bool{"c1": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Turns["conv:1"] != (parse.TurnTextDetail{Thinking: long("THINK"), Text: long("TEXT")}) || got.Users["conv:0"] != long("PROMPT") || got.Inputs["c1"] != long("CMD") {
		t.Error("texts read back are not whole")
	}
}

// A conversation in progress has its newest steps only in the write-ahead
// log, and reading one that is not must leave no file beside it.
func TestParseFile_ReadsTheWriteAheadLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "live.db")
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(wal)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	agytest.Create(t, db, agytest.Conversation{Steps: []agytest.Step{agytest.Prompt(0, "go"), agytest.Reply(1, agytest.Usage(1, 1, 1, 0, "r1"), "hi", "")}})
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("no write-ahead log to test with: %v", err)
	}
	if res := parsed(t, path); len(res.Turns) != 1 || res.Turns[0].Text != "hi" {
		t.Errorf("turns = %+v, want the one in the log", res.Turns)
	}
}

func TestParseFile_IdleDatabaseIsLeftAlone(t *testing.T) {
	path := write(t, "idle", agytest.Conversation{Steps: []agytest.Step{agytest.Prompt(0, "go")}})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	parsed(t, path)
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Errorf("the database changed (err %v)", err)
	}
	if files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*")); len(files) != 1 {
		t.Errorf("files = %v, want the database alone", files)
	}
}

func TestParseFile_NotAConversation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	if err := os.WriteFile(path, []byte("not a database at all, just text"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res, err := ParseFile(path); err == nil || len(res.Turns) != 0 {
		t.Errorf("err = %v, turns = %d; want an error and no turns", err, len(res.Turns))
	}
	if _, err := ParseFile(path + "-missing"); err == nil {
		t.Error("a missing database parsed")
	}
}

func FuzzMessage(f *testing.F) {
	f.Add(agytest.Msg(1, 5, 2, "x", 3, agytest.Msg(1, agytest.Msg(1, 7))))
	f.Add([]byte{0x0a, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f, 1})
	f.Add([]byte{0x09, 1, 2})
	f.Fuzz(func(t *testing.T, b []byte) {
		m := message(b)
		m.each(func(uint64, []byte) bool { return true }, 1)
		_, _, _ = m.str(3, 1, 1), m.int(2), m.time(1, 2)
	})
}

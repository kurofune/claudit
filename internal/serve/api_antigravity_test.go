package serve

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kurofune/claudit/v2/internal/corpus"
	"github.com/kurofune/claudit/v2/internal/parse/antigravity/agytest"
	"github.com/kurofune/claudit/v2/internal/provider"
)

// TestAPI_AntigravityConversations: a conversation, the sub-agent it started
// and a fork that repeats its first response. The filter keeps them alone,
// the fork's copy costs nothing, the sub-agent nests under its call, and the
// whole texts are read back from the databases.
func TestAPI_AntigravityConversations(t *testing.T) {
	const rootID, childID = "10000000-0000-4000-8000-00000000000a", "10000000-0000-4000-8000-00000000000b"
	long := func(end string) string { return strings.Repeat("x", 30_000) + end }
	usage := func(id string) []byte { return agytest.Usage(1532, 1_000_000, 100_000, 0, id) }
	shared := usage("r1")
	named := [][]byte{agytest.Generation("gemini-4-neon", shared, "0")}
	dir := t.TempDir()
	agytest.Write(t, filepath.Join(dir, rootID+".db"), agytest.Conversation{CWD: "/p/gem", Generations: named, Steps: []agytest.Step{
		agytest.Prompt(0, "start"),
		agytest.Reply(1, shared, long("ROOT-END"), ""),
		agytest.Tool(2, 3, "call-spawn", "invoke_subagent", map[string]string{"Prompt": "look", "Role": "Reviewer", "TypeName": "research"}, "started", nil),
	}})
	agytest.Write(t, filepath.Join(dir, childID+".db"), agytest.Conversation{CWD: "/p/gem", Parent: rootID,
		Generations: [][]byte{agytest.Generation("gemini-4-neon", usage("r2"), "0")}, Steps: []agytest.Step{
			agytest.Spawned(3, rootID, "call-spawn", "Reviewer", "research", "look"),
			agytest.Reply(4, usage("r2"), "found it", ""),
			agytest.Tool(5, 3, "call-child", "run_command", map[string]string{"CommandLine": long("CMD-END")}, "ok", nil),
		}})
	agytest.Write(t, filepath.Join(dir, "10000000-0000-4000-8000-00000000000c.db"), agytest.Conversation{CWD: "/p/gem", Generations: named, Steps: []agytest.Step{
		agytest.Prompt(0, "start"),
		agytest.Reply(1, shared, "same reply", ""),
	}})
	cache := corpus.New(provider.NewClaudeCode(fixtureCorpus(t)), provider.NewAntigravity(dir))
	if _, err := cache.Refresh(); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(cache, Options{Prices: loadPricesForTest(t)})

	var totals struct {
		CostUSD float64
		Turns   int
	}
	decodeField(t, getSection(t, srv, "/_claudit/api/overview", "antigravity"), "totals", &totals)
	// Two responses of $3 input and $1.50 output each.
	if totals.Turns != 2 || totals.CostUSD < 8.999 || totals.CostUSD > 9.001 {
		t.Errorf("totals = %+v, want 2 turns and $9: the fork repeats one", totals)
	}

	p := getStoryPage(t, srv, "?scope=all&session="+rootID)
	if len(p.Prompts) != 1 || p.Prompts[0].Text != "start" {
		t.Errorf("prompts = %+v", p.Prompts)
	}
	if len(p.Steps) != 1 {
		t.Fatalf("steps = %d, want 1", len(p.Steps))
	}
	if len(p.Children) != 1 || len(p.Children[0].Steps) != 1 || p.Children[0].Steps[0].Text != "found it" {
		t.Fatalf("children = %+v, want the sub-agent's one step", p.Children)
	}
	if c := p.Children[0]; c.AgentType != "research" || c.ParentToolUseID != "call-spawn" {
		t.Errorf("child = %s under %q, want research under call-spawn", c.AgentType, c.ParentToolUseID)
	}
	for _, c := range []struct{ query, want string }{{"turn=" + p.Steps[0].UUID, "ROOT-END"}, {"tool=call-child", "CMD-END"}} {
		w := doAPI(t, srv, http.MethodGet, "/_claudit/api/agents/full?session="+rootID+"&"+c.query, nil)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("/agents/full %s: status %d body %.80s, want 200 carrying %s", c.query, w.Code, w.Body.String(), c.want)
		}
	}
}

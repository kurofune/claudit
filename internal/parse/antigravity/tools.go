package antigravity

import (
	"database/sql"
	"encoding/json"

	"github.com/kurofune/claudit/v2/internal/parse"
)

// call is one tool step. A compaction clears its arguments and output but
// keeps shown, the summary Antigravity's own pages draw it from.
type call struct {
	step
	id, name    string
	args, shown message
}

func readCall(s step) call {
	return call{step: s, id: s.meta.str(4, 1), name: s.meta.str(4, 2), args: s.meta.at(4, 3), shown: s.payload.at(140, 2, 3)}
}

// use is the call named and shaped as the Claude Code tool that does the same,
// so both count under one tool, its input whole.
func (c call) use() parse.ToolUse {
	var in struct {
		CommandLine, Path, Prompt, TypeName string
		Query                               string `json:"query"`
	}
	_ = json.Unmarshal(c.args, &in)
	var name string
	input := map[string]string{}
	switch c.name {
	case "run_command":
		name = parse.BashToolName
		input["command"] = first(in.CommandLine, c.shown.str(10, 3, 1))
	case "read_file", "edit_file", "write_file":
		name = map[string]string{"read_file": "Read", "edit_file": "Edit", "write_file": "Write"}[c.name]
		input["file_path"] = first(in.Path, filePath(first(c.shown.str(9, 2, 1), c.shown.str(9, 4, 1))))
	case "search_web":
		name = "WebSearch"
		input["query"] = first(in.Query, c.shown.str(9, 1))
	case "invoke_subagent":
		name = "Agent"
		input["prompt"] = first(in.Prompt, c.shown.str(9, 5, 2))
		input["subagent_type"] = first(in.TypeName, c.shown.str(9, 5, 3))
	default:
		use := parse.NewToolUse(c.id, c.name, json.RawMessage(c.args))
		use.Input = first(parse.ToolInputText(c.name, json.RawMessage(c.args)), c.shown.str(9, 1))
		use.InputKey = argsKey(c.args)
		return use
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return parse.ToolUse{ID: c.id, Name: name}
	}
	use := parse.NewToolUse(c.id, name, raw)
	use.Input = parse.ToolInputText(name, raw)
	if name == "Edit" || name == "Write" {
		// The path alone would make two different edits one.
		use.InputKey = argsKey(c.args)
	}
	return use
}

func first(texts ...string) string {
	for _, t := range texts {
		if t != "" {
			return t
		}
	}
	return ""
}

// argsKey identifies a call's arguments without the caption the model writes
// for each call, which differs between two tries of the same thing.
func argsKey(args []byte) uint64 {
	var in map[string]json.RawMessage
	if json.Unmarshal(args, &in) != nil {
		return parse.ToolInputKey(args)
	}
	delete(in, "toolSummary")
	b, err := json.Marshal(in)
	if err != nil {
		return parse.ToolInputKey(args)
	}
	return parse.ToolInputKey(b)
}

// failed reports whether the call errored, was stopped, or ran a command that
// exited with a code other than 0.
func (c call) failed() bool {
	exit, _ := c.shown.num(10, 3, 3)
	return c.status == statusInvalid || c.status == statusCanceled || c.status == statusError || exit != 0
}

func (c call) output() string {
	return first(c.payload.str(140, 2, 1), c.shown.str(10, 3, 4), c.payload.str(31, 3), c.payload.str(31, 2))
}

// FindToolUseDetail reads back the whole input and output of the call id in
// the database at path; found is false when it holds none.
func FindToolUseDetail(path, id string) (out parse.ToolUseDetail, found bool, err error) {
	err = withTx(path, func(tx *sql.Tx) error {
		return eachStep(tx, stepTool, func(s step) {
			if found || s.meta.str(4, 1) != id {
				return
			}
			c := readCall(s)
			use := c.use()
			out, found = parse.ToolUseDetail{ID: id, Name: use.Name, Input: use.Input, Output: c.output()}, true
			if s.status >= statusDone && s.status <= statusError {
				out.Status = "ok"
				if c.failed() {
					out.Status = "error"
				}
			}
		})
	})
	return out, found, err
}

// FindTexts reads back the whole text of the turns, prompts and call inputs
// want names from the database at path.
func FindTexts(path string, want parse.TextRequest) (parse.FullTexts, error) {
	out := parse.NewFullTexts()
	res, err := read(path, textCaps{prompt: whole, input: whole, text: whole})
	for _, t := range res.Turns {
		if want.Turns[t.UUID] {
			out.Turns[t.UUID] = parse.TurnTextDetail{Thinking: t.Thinking, Text: t.Text}
		}
		for _, u := range t.ToolUses {
			if want.Tools[u.ID] {
				out.Inputs[u.ID] = u.Input
			}
		}
	}
	for _, m := range res.UserMessages {
		if want.Users[m.UUID] {
			out.Users[m.UUID] = m.Text
		}
	}
	return out, err
}

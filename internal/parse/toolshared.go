package parse

import (
	"encoding/json"
	"hash/fnv"
	"time"
)

// BashPattern collapses a shell command to the drill-down key a Bash
// ToolUse's Detail carries ("git status", "go test"), so another provider's
// shell tool buckets the same way.
func BashPattern(cmd string) string { return bashPattern(cmd) }

// NewToolUse builds the ToolUse for a call whose name and input are in Claude
// Code's form, whoever wrote the log.
func NewToolUse(id, name string, input json.RawMessage) ToolUse {
	tu := ToolUse{ID: id, Name: name}
	if len(input) > 0 && (name == "Skill" || name == "SlashCommand" || name == "Agent") {
		var in rawSkillInput
		if err := json.Unmarshal(input, &in); err == nil {
			tu.SkillName = in.Skill
			tu.SlashCommand = in.Command
			tu.SubagentType = in.SubagentType
		}
	}
	tu.Detail = extractDetail(name, input)
	tu.Input = extractToolInput(name, input)
	tu.InputKey = ToolInputKey(input)
	return tu
}

// ToolInputText is the text NewToolUse cuts to a snippet for ToolUse.Input.
func ToolInputText(name string, input json.RawMessage) string {
	return extractToolInputFull(name, input)
}

// ToolInputSnippet bounds a tool call's input to the snippet ToolUse.Input
// retains.
func ToolInputSnippet(s string) string { return truncateRunes(s, toolInputMaxChars) }

// ToolInputKey is the identity of a tool call's whole raw input: an FNV-1a
// hash of its bytes, or 0 for an empty input.
func ToolInputKey[T ~string | ~[]byte](raw T) uint64 {
	if len(raw) == 0 {
		return 0
	}
	h := fnv.New64a()
	h.Write([]byte(raw))
	return h.Sum64()
}

// PromptSnippet bounds a user prompt's text to the snippet UserMessage.Text
// retains.
func PromptSnippet(s string) string { return truncateRunes(s, turnTextMaxChars) }

// JoinTurnText appends one more text block to a turn's text, bounded to the
// snippet Turn.Text retains.
func JoinTurnText(text, block string) string {
	return truncateRunes(joinBlocks(text, block), turnTextMaxChars)
}

// NewToolResult builds the ToolResult for a tool call's full output text:
// a bounded Content snippet plus the size and line count of the whole text.
func NewToolResult(toolUseID string, isError bool, full string, ts time.Time) ToolResult {
	return ToolResult{
		ToolUseID:   toolUseID,
		IsError:     isError,
		Content:     truncateRunes(full, toolResultMaxChars),
		OutputBytes: len(full),
		OutputLines: countLines(full),
		Timestamp:   ts,
	}
}

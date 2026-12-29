// Package parse streams Claude Code session JSONL files and extracts
// the per-turn data we need for cost aggregation. We intentionally keep
// the schema decoupled from the upstream Anthropic types — we only
// decode the fields claudit needs, and tolerate unknown ones.
package parse

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kurofune/claudit/v2/internal/jsonl"
)

// Usage is the per-turn token accounting we read off `message.usage`.
// We always take the outer fields; we do NOT also sum `iterations` —
// the outer fields are the rolled-up totals (see brief).
type Usage struct {
	Speed               string
	InputTokens         int
	OutputTokens        int
	CacheCreate5mTokens int
	CacheCreate1hTokens int
	CacheReadTokens     int
	// ReasoningOutputTokens is the share of OutputTokens a provider reports
	// as reasoning. Claude Code logs carry no such split, so its turns
	// leave it at 0.
	ReasoningOutputTokens int
}

// ProviderClaudeCode is the Provider of every turn read from a Claude Code
// session log.
const ProviderClaudeCode = "claude-code"

// ProviderCodex is the Provider of every turn read from a Codex rollout.
const ProviderCodex = "codex"

// ToolUse is one tool_use entry inside an assistant turn.
type ToolUse struct {
	// ID is the tool_use block's id (e.g. "toolu_01..."). It ties this call
	// to its tool_result in the following user turn so the aggregator can
	// join a call to its outcome. Empty for older sessions that omit it.
	ID           string
	Name         string
	SkillName    string // when Name == "Skill"
	SlashCommand string // when Name == "SlashCommand"
	SubagentType string // when Name == "Agent"
	// Detail is a per-tool drill-down key, populated by detail.go's extractor:
	// "git status" for Bash, ".go" for Read/Edit/Write, "github.com" for
	// WebFetch, etc. Empty when no useful sub-key applies.
	Detail string
	// Input is a bounded, human-readable snippet of the tool's input for
	// high-value tools — the full Bash command, the prompt handed to an
	// Agent/Task subagent, etc. (see extractToolInput). Empty for tools
	// whose Detail already says everything useful. Capped to bound payload.
	Input string
	// InputKey identifies the call's whole input (ToolInputKey of the raw
	// input), so two calls compare by exact input although Input is capped
	// and reduces a file tool to its path. Zero when the call had no input.
	InputKey uint64
	// Concurrent marks a call that ran several tools side by side (a Codex
	// exec script calling more than one tools.* function): it fails when
	// any of them does, so its error is no single command's.
	Concurrent bool
}

// ToolResult is one tool_result block from a user turn — the outcome of a
// prior assistant tool_use, linked by ToolUseID. We surface these (despite
// dropping the user turns that carry them) so the Agents view can show
// whether a tool call succeeded and a snippet of what it returned.
type ToolResult struct {
	ToolUseID string
	IsError   bool
	// Content is a bounded snippet of the result text. The wire `content`
	// is either a bare string or an array of {type:"text",text} blocks; both
	// collapse to plain text here. Capped to bound payload size.
	Content string
	// OutputBytes is the byte length of the FULL (untruncated) result content
	// text — the size the tool actually returned, measured before Content's
	// snippet cap. OutputLines is that text's line count. Both are pure counts
	// that carry no content. Zero for an empty result.
	OutputBytes int
	OutputLines int
	// Rows is a structured record count parsed from the line's `toolUseResult`
	// (a top-level sibling of `message`): changed lines for Edit/Write
	// (structuredPatch), or match/result rows for Grep/WebSearch. Zero when the
	// tool carries no such measure.
	Rows int
	// Timestamp is the carrying user line's `timestamp` — the wall-clock moment
	// the tool's result arrived. It's the only per-tool time we can recover (the
	// tool_use side stamps the whole assistant turn, not each call), so the join
	// uses it as each tool's end. Zero when the line lacks a parseable timestamp.
	Timestamp time.Time
}

// Turn is one assistant message — the only event type that costs money.
type Turn struct {
	// Provider names the agent tool that wrote the log this turn came from
	// (ProviderClaudeCode for Claude Code). Prices are looked up per
	// (Provider, Model).
	Provider  string
	SessionID string
	// MessageID is `message.id` — the wire id shared by every JSONL line of
	// one streamed assistant turn (Claude Code writes one line per content
	// block, all repeating this id and the same cumulative usage). It's the
	// key the coalescer groups on so a multi-block turn counts once. Empty
	// for older single-line-per-message transcripts.
	MessageID  string
	UUID       string
	ParentUUID string
	Sidechain  bool
	Timestamp  time.Time
	// EndTimestamp is the timestamp of the LAST JSONL line of this (coalesced)
	// message — Timestamp is the first line. Their gap is the model's streamed
	// generation span (think + emit). For a single-line message it equals
	// Timestamp (zero span). Defaults to Timestamp at parse so it's never the
	// zero value, which would compute a nonsense span downstream.
	EndTimestamp time.Time
	CWD          string
	Model        string
	Usage        Usage
	ToolUses     []ToolUse
	// Thinking is the joined text of the assistant message's `thinking`
	// blocks — the model's extended-thinking reasoning. Empty when none.
	Thinking string
	// Text is the joined text of the assistant message's `text` narration
	// blocks. Empty when none.
	Text string
	// Entrypoint is the session origin from the JSONL line: "cli" for an
	// interactive session, "sdk-cli" for a headless/SDK run. Constant
	// across a session; the aggregator lifts it to the session level.
	Entrypoint string
	// SourceFile is the JSONL path; lets aggregator look up subagent meta.
	SourceFile string
}

// UserMessage is one human-authored prompt (or a slash-command line) — i.e.
// a `type:"user"` line whose content is text rather than tool_result. We
// keep these separately from Turn so the aggregator can walk parentUuid
// chains back to the originating prompt and attribute downstream cost.
type UserMessage struct {
	SessionID  string
	UUID       string
	ParentUUID string
	Timestamp  time.Time
	CWD        string
	// Text is a bounded snippet (turnTextMaxChars) of the prompt — consumers
	// only ever render a prefix, and the full text stays on disk.
	Text string
	// OwnText is the snippet of the prompt with the session's injected
	// instruction documents and its leading copy of them dropped
	// (DropInstructionCopy), taken before the cap so long instructions
	// cannot hide the task behind them; "" when the prompt holds neither.
	OwnText    string
	SourceFile string
}

// ParentLink is one (child UUID → parent UUID) edge from any line type.
// Surface for chain walks that need to climb through non-content lines
// (system events, file-history-snapshots, agent-color markers) which
// sit between an assistant turn and the originating user message.
type ParentLink struct {
	UUID, ParentUUID string
}

// CompactBoundary marks a context compaction: Claude Code writes the
// compaction summary as a user line carrying `isCompactSummary: true`, and
// every tool result produced before it leaves the model's context there.
type CompactBoundary struct {
	SessionID  string
	SourceFile string
	Timestamp  time.Time
}

// Result is what ParseFile returns.
type Result struct {
	Turns        []Turn
	UserMessages []UserMessage
	// ToolResults are the tool_result blocks from this file's user turns,
	// keyed for join by ToolUseID. Surfaced even though the carrying user
	// turns are filtered out of UserMessages.
	ToolResults []ToolResult
	// ParentLinks contains uuid → parentUuid edges from every line that
	// has both fields, including non-content message types. The chain
	// walk needs these to bridge over hooks and snapshots.
	ParentLinks []ParentLink
	// CompactBoundaries are this file's compaction points, in file order.
	CompactBoundaries []CompactBoundary
	Malformed         int // count of lines we couldn't decode
}

// rawLine is the wire format. Only the fields we care about.
type rawLine struct {
	Type       string          `json:"type"`
	SessionID  string          `json:"sessionId"`
	UUID       string          `json:"uuid"`
	ParentUUID string          `json:"parentUuid"`
	Sidechain  bool            `json:"isSidechain"`
	Timestamp  string          `json:"timestamp"`
	CWD        string          `json:"cwd"`
	Entrypoint string          `json:"entrypoint"`
	Message    json.RawMessage `json:"message"`
	IsMeta     bool            `json:"isMeta"`
	// IsCompactSummary flags the user line holding a compaction summary.
	IsCompactSummary bool `json:"isCompactSummary"`
	// ToolUseResult is the line's top-level structured tool outcome (a sibling
	// of `message`, NOT inside the content blocks). Shape varies by tool —
	// structuredPatch for Edit/Write, results/matches for searches — so it's
	// held raw and measured by toolResultRows. Absent for non-result lines.
	ToolUseResult json.RawMessage `json:"toolUseResult"`
}

type rawMessage struct {
	ID      string          `json:"id"`
	Model   string          `json:"model"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Usage   *rawUsage       `json:"usage"`
}

type rawUsage struct {
	Speed        string         `json:"speed"`
	Input        int            `json:"input_tokens"`
	Output       int            `json:"output_tokens"`
	CacheCreate  int            `json:"cache_creation_input_tokens"`
	CacheRead    int            `json:"cache_read_input_tokens"`
	CacheCreaSub *cacheCreation `json:"cache_creation"`
}

type cacheCreation struct {
	Ephemeral5m int `json:"ephemeral_5m_input_tokens"`
	Ephemeral1h int `json:"ephemeral_1h_input_tokens"`
}

type rawContentEntry struct {
	Type     string          `json:"type"`
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Input    json.RawMessage `json:"input"`
	Text     string          `json:"text"`
	Thinking string          `json:"thinking"`
}

// rawToolResultEntry decodes a tool_result block from a user message.
// `content` is either a JSON string or an array of {type:"text",text}
// blocks, so it's held raw and flattened by toolResultText.
type rawToolResultEntry struct {
	Type      string          `json:"type"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// rawUserContentEntry decodes the `{"type":"text","text":"..."}` blocks
// found in user messages. Sharing rawContentEntry would conflate fields
// (Input is for tool_use blocks; Text here is for text blocks).
type rawUserContentEntry struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type rawSkillInput struct {
	Skill        string `json:"skill"`
	Command      string `json:"command"`
	SubagentType string `json:"subagent_type"`
}

// LineKind classifies what ParseLine recognized in a single JSONL line.
type LineKind int

const (
	LineUnknown LineKind = iota
	LineMalformed
	LineAssistant
	LineUserMessage
)

// ParseLine decodes one JSONL line. Returns the turn or user-message it
// produced (only one is non-zero per call) and the kind. path is recorded
// on each surface object so callers can later resolve subagent metadata.
//
// This exists so streaming consumers (like `claudit watch`) can reuse the
// same decoding logic ParseFile uses, without re-implementing JSON
// schema knowledge.
func ParseLine(line []byte, path string) (Turn, UserMessage, LineKind) {
	if len(line) == 0 {
		return Turn{}, UserMessage{}, LineUnknown
	}
	raw, err := decodeLine(line)
	if err != nil {
		return Turn{}, UserMessage{}, LineMalformed
	}
	return classifyRaw(&raw, path, nil)
}

// classifyRaw turns an already-decoded rawLine into the Turn or
// UserMessage it represents. Split out of ParseLine so ParseFile can
// decode each line exactly once and reuse that rawLine for the parent
// link and tool-result extraction too — the per-line JSON decode is the
// dominant cost on a full-corpus load, so re-unmarshaling the same line
// three times (here, peekParentLink, peekToolResults) was the bottleneck.
//
// docs, when non-nil, holds the system-reminder blocks of the file's earlier
// prompts and gains this prompt's: Claude Code's injected instruction
// context, against which a prompt's own text is found (ownPromptText).
func classifyRaw(raw *rawLine, path string, docs *[]string) (Turn, UserMessage, LineKind) {
	switch raw.Type {
	case "assistant":
		if len(raw.Message) == 0 {
			return Turn{}, UserMessage{}, LineUnknown
		}
		msg, err := decodeMessage(raw.Message)
		if err != nil {
			return Turn{}, UserMessage{}, LineMalformed
		}
		if msg.Usage == nil {
			return Turn{}, UserMessage{}, LineUnknown
		}
		ts, _ := time.Parse(time.RFC3339, raw.Timestamp)
		thinking, text, toolUses := extractAssistantContent(msg.Content)
		// Cap at extraction so the full block text is never retained; mergeTurn
		// re-caps after coalescing so multi-line messages stay bounded too.
		thinking = truncateRunes(thinking, turnTextMaxChars)
		text = truncateRunes(text, turnTextMaxChars)
		return Turn{
			Provider:   ProviderClaudeCode,
			SessionID:  raw.SessionID,
			MessageID:  msg.ID,
			UUID:       raw.UUID,
			ParentUUID: raw.ParentUUID,
			Sidechain:  raw.Sidechain,
			Timestamp:  ts,
			// A lone line has no streaming span; mergeTurn
			// advance EndTimestamp to the message's last line.
			EndTimestamp: ts,
			CWD:          raw.CWD,
			Model:        msg.Model,
			Usage:        convertUsage(msg.Usage),
			ToolUses:     toolUses,
			Thinking:     thinking,
			Text:         text,
			Entrypoint:   raw.Entrypoint,
			SourceFile:   path,
		}, UserMessage{}, LineAssistant
	case "user":
		if raw.IsMeta || len(raw.Message) == 0 {
			return Turn{}, UserMessage{}, LineUnknown
		}
		msg, err := decodeMessage(raw.Message)
		if err != nil {
			return Turn{}, UserMessage{}, LineMalformed
		}
		text, hasToolResult := extractUserText(msg.Content)
		if hasToolResult || text == "" {
			return Turn{}, UserMessage{}, LineUnknown
		}
		ts, _ := time.Parse(time.RFC3339, raw.Timestamp)
		own := ""
		if o := ownPromptText(text, docs); o != text {
			own = PromptSnippet(o)
		}
		return Turn{}, UserMessage{
			SessionID:  raw.SessionID,
			UUID:       raw.UUID,
			ParentUUID: raw.ParentUUID,
			Timestamp:  ts,
			CWD:        raw.CWD,
			Text:       PromptSnippet(text),
			OwnText:    own,
			SourceFile: path,
		}, LineUserMessage
	}
	return Turn{}, UserMessage{}, LineUnknown
}

// LineParser parses one session log a line at a time. Its exported fields are
// everything it carries between lines, so a parser saved with encoding/gob
// after a complete line and restored later continues where it stopped.
type LineParser interface {
	// Skim reports whether a line starting with head yields nothing that
	// needs the rest of it.
	Skim(head []byte) bool
	// Line folds in the next line. skimmed says line is only its start.
	Line(line []byte, skimmed bool)
	// Result is what the lines so far yield. Later lines leave it as it is.
	Result() Result
}

// ParseLines feeds every line of rd to p.
func ParseLines(rd *jsonl.Reader, p LineParser) (Result, error) {
	rd.Skim = p.Skim
	for rd.Next() {
		p.Line(rd.Bytes(), rd.Skimmed())
	}
	return p.Result(), rd.Err()
}

// ParseFile streams r line-by-line. path is recorded on each Turn so the
// aggregator can later resolve subagent metadata via the sibling .meta.json.
func ParseFile(r io.Reader, path string) (Result, error) {
	return ParseLines(jsonl.NewReader(r, 0), NewLineParser(path))
}

// claudeLines is the LineParser of a Claude Code session log.
type claudeLines struct {
	Path string
	// Docs holds the system-reminder blocks of the prompts so far.
	Docs []string
	// Res gathers the log's records, its turns already merged per message.
	Res Result

	// byMessage places each message.id in Res.Turns.
	byMessage map[string]int
}

// NewLineParser returns the LineParser of the Claude Code session at path.
func NewLineParser(path string) LineParser { return &claudeLines{Path: path} }

func (c *claudeLines) Skim([]byte) bool { return false }

func (c *claudeLines) Result() Result {
	res := c.Res
	// addTurn rewrites turns in place.
	res.Turns = slices.Clone(res.Turns)
	return res
}

func (c *claudeLines) Line(line []byte, _ bool) {
	if len(line) == 0 {
		return
	}
	raw, err := decodeLine(line)
	if err != nil {
		c.Res.Malformed++
		return
	}
	t, u, kind := classifyRaw(&raw, c.Path, &c.Docs)
	switch kind {
	case LineMalformed:
		c.Res.Malformed++
	case LineAssistant:
		c.addTurn(t)
	case LineUserMessage:
		c.Res.UserMessages = append(c.Res.UserMessages, u)
	}
	// Every line type that carries a parent link keeps it: system and
	// snapshot rows bridge the prompt-attribution chain.
	if raw.UUID != "" && raw.ParentUUID != "" {
		c.Res.ParentLinks = append(c.Res.ParentLinks, ParentLink{UUID: raw.UUID, ParentUUID: raw.ParentUUID})
	}
	c.Res.ToolResults = append(c.Res.ToolResults, toolResultsFromRaw(&raw, c.Path)...)
	if raw.Type == "user" && raw.IsCompactSummary {
		ts, _ := time.Parse(time.RFC3339, raw.Timestamp)
		c.Res.CompactBoundaries = append(c.Res.CompactBoundaries, CompactBoundary{
			SessionID:  raw.SessionID,
			SourceFile: c.Path,
			Timestamp:  ts,
		})
	}
}

// addTurn appends t, or merges it into the turn of the same message: every
// line of one streamed message repeats its message.id and cumulative usage,
// so counting per line inflates cost. A turn with no MessageID stands alone.
// Grouping is by id, not merely consecutive, so an interleaved id still
// collapses to one.
func (c *claudeLines) addTurn(t Turn) {
	if t.MessageID == "" {
		c.Res.Turns = append(c.Res.Turns, t)
		return
	}
	if c.byMessage == nil {
		c.byMessage = make(map[string]int, len(c.Res.Turns))
		for i := range c.Res.Turns {
			if id := c.Res.Turns[i].MessageID; id != "" {
				c.byMessage[id] = i
			}
		}
	}
	if i, ok := c.byMessage[t.MessageID]; ok {
		c.Res.Turns[i] = mergeTurn(c.Res.Turns[i], t)
		return
	}
	c.byMessage[t.MessageID] = len(c.Res.Turns)
	c.Res.Turns = append(c.Res.Turns, t)
}

// mergeTurn folds a continuation line b into the in-progress turn a (same
// message.id). Identity/timing come from a (the first line): UUID, ParentUUID,
// Timestamp, SessionID, etc. are left untouched. Content accumulates in order —
// thinking and text blocks join with newlines, tool_uses concatenate. Usage is
// taken as the per-field max: the lines repeat one identical cumulative total,
// so max counts it once while tolerating a malformed line that lost a field.
func mergeTurn(a, b Turn) Turn {
	// Advance the message's end to its latest line so EndTimestamp−Timestamp is
	// the streamed-generation span. Lines arrive in order, but take the later of
	// the two defensively (an interleaved id could merge out of order).
	if b.EndTimestamp.After(a.EndTimestamp) {
		a.EndTimestamp = b.EndTimestamp
	}
	// Re-cap after joining: each side is already a bounded snippet, but their
	// concatenation could double past the cap per continuation line. Both the
	// batch (claudeLines) and streaming (Coalescer) paths merge through here,
	// so the bound holds for either. Capping an already-capped string is a no-op.
	a.Thinking = truncateRunes(joinBlocks(a.Thinking, b.Thinking), turnTextMaxChars)
	a.Text = truncateRunes(joinBlocks(a.Text, b.Text), turnTextMaxChars)
	a.ToolUses = append(a.ToolUses, b.ToolUses...)
	if a.Usage.Speed == "" {
		a.Usage.Speed = b.Usage.Speed
	}
	a.Usage.InputTokens = maxInt(a.Usage.InputTokens, b.Usage.InputTokens)
	a.Usage.OutputTokens = maxInt(a.Usage.OutputTokens, b.Usage.OutputTokens)
	a.Usage.CacheCreate5mTokens = maxInt(a.Usage.CacheCreate5mTokens, b.Usage.CacheCreate5mTokens)
	a.Usage.CacheCreate1hTokens = maxInt(a.Usage.CacheCreate1hTokens, b.Usage.CacheCreate1hTokens)
	a.Usage.CacheReadTokens = maxInt(a.Usage.CacheReadTokens, b.Usage.CacheReadTokens)
	return a
}

// joinBlocks concatenates two block strings with a newline, skipping the
// separator when either side is empty so a turn with no thinking (or no text)
// doesn't gain a leading/trailing blank line.
func joinBlocks(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "\n" + b
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// Coalescer is the streaming counterpart of claudeLines.addTurn: it merges the
// content-block lines of one assistant message into a single Turn for consumers
// that see one parsed line at a time (e.g. `claudit watch`). Feed each assistant
// Turn through Push in arrival order; call Flush when a non-assistant line or
// end-of-stream signals the in-progress message is done. The zero value is ready
// to use.
//
// Unlike addTurn, this merges only the consecutive run sharing a
// message.id — a stream can't look ahead to regroup interleaved ids — which
// matches how Claude Code writes a message's blocks contiguously.
type Coalescer struct {
	cur    *Turn
	hasCur bool
	curID  string
}

// Push feeds the next assistant Turn. When t continues the in-progress message
// (same non-empty MessageID), it is merged and Push returns (zero, false). When
// t starts a new message, the previous in-progress message is completed and
// returned (turn, true) and t becomes the new in-progress message. A turn with
// an empty MessageID never merges: it flushes any pending message and is itself
// held as a standalone in-progress turn (so legacy lines stay one-per-line).
func (c *Coalescer) Push(t Turn) (Turn, bool) {
	if c.hasCur && t.MessageID != "" && t.MessageID == c.curID {
		merged := mergeTurn(*c.cur, t)
		c.cur = &merged
		return Turn{}, false
	}
	done, ok := c.Flush()
	tc := t
	c.cur = &tc
	c.hasCur = true
	c.curID = t.MessageID
	return done, ok
}

// Flush completes and returns the in-progress message, if any, and clears it.
// Returns (zero, false) when nothing is pending. Call at end-of-stream (or on a
// non-assistant line) so the final message isn't left uncounted.
func (c *Coalescer) Flush() (Turn, bool) {
	if !c.hasCur {
		return Turn{}, false
	}
	out := *c.cur
	c.cur = nil
	c.hasCur = false
	c.curID = ""
	return out, true
}

func convertUsage(u *rawUsage) Usage {
	out := Usage{
		Speed:           u.Speed,
		InputTokens:     u.Input,
		OutputTokens:    u.Output,
		CacheReadTokens: u.CacheRead,
	}
	if u.CacheCreaSub != nil {
		out.CacheCreate5mTokens = u.CacheCreaSub.Ephemeral5m
		out.CacheCreate1hTokens = u.CacheCreaSub.Ephemeral1h
	} else {
		// Older sessions only have the flat cache_creation_input_tokens.
		// Bucket the whole thing as 5m (the default tier) so we don't lose it.
		out.CacheCreate5mTokens = u.CacheCreate
	}
	return out
}

// extractUserText pulls the human-readable text out of a user message's
// content. Returns hasToolResult=true if any block is a tool_result —
// callers skip those entirely because the spec attributes cost only to
// non-tool-result user messages (i.e. real prompts and slash commands).
//
// Content may be a JSON string (older sessions) or an array of typed
// blocks (newer). For arrays, text blocks are joined with newlines.
func extractUserText(content json.RawMessage) (text string, hasToolResult bool) {
	if len(content) == 0 {
		return "", false
	}
	if content[0] == '"' {
		var s string
		if err := json.Unmarshal(content, &s); err == nil {
			return s, false
		}
		return "", false
	}
	entries, err := decodeTextBlocks(content)
	if err != nil {
		return "", false
	}
	var b strings.Builder
	for _, e := range entries {
		if e.Type == "tool_result" {
			return "", true
		}
		if e.Type == "text" && e.Text != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(e.Text)
		}
	}
	return b.String(), false
}

// extractAssistantContent decodes an assistant message's content array
// ONCE and derives all three things we keep from it: the joined thinking
// blocks, the joined text-narration blocks, and the tool_use list.
// Splitting these across two functions meant decoding the (often large)
// content array twice per assistant line — the single biggest remaining
// per-line cost after the line-level decode was deduped.
//
// Content may be a bare JSON string (older sessions) which carries no
// typed blocks, so we return zero values for that case.
func extractAssistantContent(content json.RawMessage) (thinking, text string, toolUses []ToolUse) {
	if len(content) == 0 || content[0] == '"' {
		return "", "", nil
	}
	var entries []rawContentEntry
	if err := json.Unmarshal(content, &entries); err != nil {
		return "", "", nil
	}
	var tb, xb strings.Builder
	for _, e := range entries {
		switch e.Type {
		case "thinking":
			if e.Thinking != "" {
				if tb.Len() > 0 {
					tb.WriteByte('\n')
				}
				tb.WriteString(e.Thinking)
			}
		case "text":
			if e.Text != "" {
				if xb.Len() > 0 {
					xb.WriteByte('\n')
				}
				xb.WriteString(e.Text)
			}
		case "tool_use":
			tu := ToolUse{ID: e.ID, Name: e.Name}
			if len(e.Input) > 0 && (e.Name == "Skill" || e.Name == "SlashCommand" || e.Name == "Agent") {
				var in rawSkillInput
				if err := json.Unmarshal(e.Input, &in); err == nil {
					tu.SkillName = in.Skill
					tu.SlashCommand = in.Command
					tu.SubagentType = in.SubagentType
				}
			}
			tu.Detail = extractDetail(e.Name, e.Input)
			tu.Input = extractToolInput(e.Name, e.Input)
			tu.InputKey = ToolInputKey(e.Input)
			toolUses = append(toolUses, tu)
		}
	}
	return tb.String(), xb.String(), toolUses
}

// toolResultMaxChars bounds the per-result snippet we retain — enough to
// see an error message or short stdout without ballooning the payload.
const toolResultMaxChars = 2000

// turnTextMaxChars bounds the thinking/text snippet retained per assistant
// turn and per user prompt. Every turn of the whole corpus is held in memory
// and shipped in the serve payloads, so uncapped extended-thinking/narration
// (often tens of KB each) balloons both; the full text stays on disk and is
// fetchable on demand via /_claudit/api/agents/full?turn=<uuid>.
const turnTextMaxChars = 2000

// peekToolResults decodes a raw line and returns any tool_result blocks in
// its user-message content. Separate from ParseLine (which drops the
// carrying user turn) so streaming consumers keep their existing contract
// while the corpus path still captures outcomes. Returns nil for any line
// that isn't a user message with tool_result blocks.
func peekToolResults(line []byte) []ToolResult {
	if len(line) == 0 {
		return nil
	}
	raw, err := decodeLine(line)
	if err != nil {
		return nil
	}
	return toolResultsFromRaw(&raw, "")
}

// toolResultsFromRaw extracts the tool_result blocks from an
// already-decoded user line. Shared by peekToolResults (which decodes
// the line first) and ParseFile (which already holds the rawLine), so
// the line is never re-unmarshaled just to reach the tool results.
// path is currently unused but kept for symmetry with classifyRaw.
func toolResultsFromRaw(raw *rawLine, _ string) []ToolResult {
	if raw.Type != "user" || len(raw.Message) == 0 {
		return nil
	}
	msg, err := decodeMessage(raw.Message)
	if err != nil || len(msg.Content) == 0 || msg.Content[0] != '[' {
		return nil
	}
	entries, err := decodeToolResults(msg.Content)
	if err != nil {
		return nil
	}
	ts, _ := time.Parse(time.RFC3339, raw.Timestamp)
	// Rows comes from the single top-level toolUseResult, which describes the
	// line's tool call; lift it once and attach to each result block (a user
	// line carries one tool_result in practice).
	rows := toolResultRows(raw.ToolUseResult)
	var out []ToolResult
	for _, e := range entries {
		if e.Type != "tool_result" {
			continue
		}
		full := toolResultText(e.Content)
		out = append(out, ToolResult{
			ToolUseID:   e.ToolUseID,
			IsError:     e.IsError,
			Content:     truncateRunes(full, toolResultMaxChars),
			OutputBytes: len(full),
			OutputLines: countLines(full),
			Rows:        rows,
			Timestamp:   ts,
		})
	}
	return out
}

// toolResultText flattens a tool_result `content` — a bare JSON string or
// an array of {type:"text",text} blocks — to plain text. Joins multiple
// text blocks with newlines; ignores non-text blocks (e.g. images).
func toolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return s
		}
		return ""
	}
	entries, err := decodeTextBlocks(raw)
	if err != nil {
		return ""
	}
	var b strings.Builder
	for _, e := range entries {
		if e.Type == "text" && e.Text != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(e.Text)
		}
	}
	return b.String()
}

// IsSubagentFile reports whether path is one of the
// `<encoded-cwd>/<sessionId>/subagents/agent-*.jsonl` files.
func IsSubagentFile(path string) bool {
	dir, file := filepath.Split(path)
	if !strings.HasPrefix(file, "agent-") || !strings.HasSuffix(file, ".jsonl") {
		return false
	}
	return filepath.Base(filepath.Clean(dir)) == "subagents"
}

// SubagentMeta is the content of a sibling agent-<id>.meta.json file —
// Claude Code writes one alongside every subagent jsonl, naming the
// subagent type and the description from the launching Agent tool_use.
type SubagentMeta struct {
	AgentType   string
	Description string
	// ToolUseID is the id of the Agent tool_use in the parent session that
	// launched this sub-agent — the exact reverse link from child to the
	// spawning call. Empty for older metas that predate the field.
	ToolUseID string
}

// ReadSubagentMeta loads the sibling .meta.json next to jsonlPath. Returns
// the meta and true if found and parseable, zero value + false otherwise.
func ReadSubagentMeta(jsonlPath string) (SubagentMeta, bool) {
	metaPath := strings.TrimSuffix(jsonlPath, ".jsonl") + ".meta.json"
	b, err := os.ReadFile(metaPath)
	if err != nil {
		return SubagentMeta{}, false
	}
	var raw struct {
		AgentType   string `json:"agentType"`
		Description string `json:"description"`
		ToolUseID   string `json:"toolUseId"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return SubagentMeta{}, false
	}
	return SubagentMeta{
		AgentType:   raw.AgentType,
		Description: raw.Description,
		ToolUseID:   raw.ToolUseID,
	}, true
}

// SubagentTypeFor returns the agentType from the sibling agent-*.meta.json,
// or "" if it doesn't exist or can't be parsed. Thin wrapper around
// ReadSubagentMeta for callers that only need the type.
func SubagentTypeFor(jsonlPath string) string {
	m, _ := ReadSubagentMeta(jsonlPath)
	return m.AgentType
}

// DecodeProjectDir converts an encoded directory name (leading dash + dashes
// for slashes) back into the absolute project path.
//
// The encoding is lossy — a real `-` in the path becomes `--` in the
// directory name, which we round-trip by collapsing `--` to `-`.
func DecodeProjectDir(name string) string {
	if !strings.HasPrefix(name, "-") {
		return name
	}
	// Replace -- with a sentinel, swap remaining - for /, then restore -.
	const sentinel = "\x00"
	s := strings.ReplaceAll(name, "--", sentinel)
	s = strings.ReplaceAll(s, "-", "/")
	s = strings.ReplaceAll(s, sentinel, "-")
	return s
}

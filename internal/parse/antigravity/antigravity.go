// Package antigravity reads the conversations Google's Antigravity agent
// keeps, one SQLite database each, into the per-turn surface the corpus
// consumes. Antigravity documents neither the tables nor the protobuf
// messages in them: the field numbers here were worked out from real
// databases (docs/antigravity-format.md).
package antigravity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/kurofune/claudit/v2/internal/parse"
)

// steps.step_type values.
const (
	stepPrompt     = 14
	stepResponse   = 15
	stepCompaction = 23
	stepMessage    = 101
	stepTool       = 132
)

// steps.status values. A cleared step is one a compaction dropped from the
// model's context: its text goes, a summary of its tool call stays.
const (
	statusDone     = 3
	statusInvalid  = 4
	statusCleared  = 5
	statusCanceled = 6
	statusError    = 7
)

// ConversationID is the conversation the database at path holds.
func ConversationID(path string) string { return strings.TrimSuffix(filepath.Base(path), ".db") }

// ParseFile reads the conversation in the database at path.
func ParseFile(path string) (parse.Result, error) {
	return read(path, textCaps{prompt: parse.PromptSnippet, input: parse.ToolInputSnippet, text: func(s string) string { return parse.JoinTurnText("", s) }})
}

// textCaps bound the text a read keeps.
type textCaps struct {
	prompt, input, text func(string) string
}

func whole(s string) string { return s }

// open opens the database at path for reading only. SQLite reads a database
// with a write-ahead log through files its writer shares; without one the
// database is all there is, and opening it as immutable touches nothing
// beside it.
func open(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); err != nil {
		return nil, err
	}
	q := url.Values{"mode": {"ro"}, "_pragma": {"busy_timeout(2000)"}}
	switch info, err := os.Stat(abs + "-wal"); {
	case errors.Is(err, fs.ErrNotExist) || err == nil && info.Size() == 0:
		q.Set("immutable", "1")
	case err != nil:
		return nil, err
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: p, RawQuery: q.Encode()}).String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// step is one row of the steps table.
type step struct {
	idx, kind, status int
	meta, payload     message
}

// eachStep calls fn with every step in order, those of kind only unless it is
// 0. What fn is given is valid until it returns.
func eachStep(tx *sql.Tx, kind int, fn func(step)) error {
	query, args := "SELECT idx, step_type, status, metadata, step_payload FROM steps", []any{}
	if kind != 0 {
		query, args = query+" WHERE step_type = ?", append(args, kind)
	}
	rows, err := tx.Query(query+" ORDER BY idx", args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var s step
		var meta, payload sql.RawBytes
		if err := rows.Scan(&s.idx, &s.kind, &s.status, &meta, &payload); err != nil {
			return err
		}
		s.meta, s.payload = message(meta), message(payload)
		fn(s)
	}
	return rows.Err()
}

// withTx runs fn over one state of the database at path.
func withTx(path string, fn func(tx *sql.Tx) error) (err error) {
	db, err := open(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return fn(tx)
}

// conversation gathers one database's turns.
type conversation struct {
	path, id, parent, cwd string
	caps                  textCaps
	models                models
	res                   parse.Result
	// at holds the step each of res.Turns came from.
	at []int
	// reply is the turn whose tool calls the next tool steps are, -1 before
	// the first.
	reply  int
	prompt string
	meta   *parse.SubagentMeta
	// times holds each step's start.
	times map[int]time.Time
}

func read(path string, caps textCaps) (parse.Result, error) {
	c := conversation{path: path, id: ConversationID(path), caps: caps, reply: -1, times: map[int]time.Time{}}
	err := withTx(path, func(tx *sql.Tx) error {
		var info []byte
		if err := tx.QueryRow("SELECT data FROM trajectory_metadata_blob LIMIT 1").Scan(&info); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		c.parent = message(info).str(5)
		c.cwd = filePath(message(info).str(1, 1))
		var err error
		if c.models, err = readModels(tx); err != nil {
			return err
		}
		return eachStep(tx, 0, c.step)
	})
	c.addUnlisted()
	c.stamp()
	if err != nil {
		err = fmt.Errorf("antigravity: %w", err)
	}
	return c.res, err
}

func (c *conversation) step(s step) {
	started := s.meta.time(1)
	c.times[s.idx] = started
	switch s.kind {
	case stepPrompt:
		var parts []string
		s.payload.each(func(_ uint64, b []byte) bool { parts = append(parts, string(b)); return true }, 19, 3, 1)
		c.addPrompt(s.idx, started, ownText(strings.Join(parts, "\n")))
	case stepMessage:
		// A sub-agent's prompts arrive as messages from the conversation that
		// started it; other messages are the harness's or a sub-agent's reply.
		if note := s.payload.at(114, 4); c.parent != "" && note.str(3) == c.parent {
			if c.meta == nil {
				c.meta = spawnMeta(note.at(12, 1, 3))
			}
			c.addPrompt(s.idx, started, note.str(4))
		}
	case stepTool:
		c.tool(s)
	case stepCompaction:
		c.res.CompactBoundaries = append(c.res.CompactBoundaries, parse.CompactBoundary{SessionID: c.id, SourceFile: c.path, Timestamp: s.meta.time(8, 7, 1)})
	}
	if usage := s.meta.at(9); usage != nil {
		t := c.turn(s.idx, started, usage)
		if end := s.meta.time(8, 7); end.After(started) {
			t.EndTimestamp = end
		}
		if s.kind == stepResponse {
			t.Text = c.caps.text(s.payload.str(20, 1))
			t.Thinking = c.caps.text(s.payload.str(20, 3))
			c.reply = len(c.res.Turns)
		}
		c.res.Turns = append(c.res.Turns, t)
		c.at = append(c.at, s.idx)
	}
}

func (c *conversation) uuid(idx int) string { return c.id + ":" + strconv.Itoa(idx) }

func (c *conversation) addPrompt(idx int, at time.Time, text string) {
	c.prompt = c.uuid(idx)
	c.res.UserMessages = append(c.res.UserMessages, parse.UserMessage{
		SessionID: c.id, UUID: c.prompt, Timestamp: at, CWD: c.cwd, Text: c.caps.prompt(text), SourceFile: c.path,
	})
}

// turn is the turn of one generation, priced from its usage message.
func (c *conversation) turn(idx int, at time.Time, usage message) parse.Turn {
	uuid, id := c.uuid(idx), generationID(usage)
	delete(c.models.unlisted, id)
	if id == "" {
		id = uuid
	}
	return parse.Turn{
		Provider: parse.ProviderAntigravity, SessionID: c.id, MessageID: id, UUID: uuid, ParentUUID: c.prompt,
		Timestamp: at, EndTimestamp: at, CWD: c.cwd, Model: c.models.of(usage), SourceFile: c.path,
		Usage: parse.Usage{
			InputTokens: usage.int(2), OutputTokens: usage.int(3), CacheCreate5mTokens: usage.int(4),
			CacheReadTokens: usage.int(5), ReasoningOutputTokens: usage.int(9),
		},
	}
}

func generationID(usage message) string {
	if id := usage.str(11); id != "" {
		return id
	}
	return usage.str(7)
}

// tool adds a tool step's call to the reply that made it, and its result.
func (c *conversation) tool(s step) {
	if c.reply < 0 {
		return
	}
	call := readCall(s)
	use := call.use()
	use.Input = c.caps.input(use.Input)
	t := &c.res.Turns[c.reply]
	t.ToolUses = append(t.ToolUses, use)
	if s.status < statusDone || s.status > statusError {
		return
	}
	res := parse.NewToolResult(use.ID, call.failed(), call.output(), s.meta.time(8, 7, 1))
	res.Rows = call.shown.int(9, 4, 2, 1) + call.shown.int(9, 4, 2, 2)
	c.res.ToolResults = append(c.res.ToolResults, res)
}

// addUnlisted places the generations no step records, each after the last
// step it had seen.
func (c *conversation) addUnlisted() {
	for _, id := range slices.Sorted(maps.Keys(c.models.unlisted)) {
		g := c.models.unlisted[id]
		t := c.turn(g.lastStep, c.times[g.lastStep], g.usage)
		if t.Timestamp.IsZero() {
			continue
		}
		t.UUID += ":" + t.MessageID
		i, _ := slices.BinarySearch(c.at, g.lastStep+1)
		c.res.Turns = slices.Insert(c.res.Turns, i, t)
		c.at = slices.Insert(c.at, i, g.lastStep)
	}
}

// stamp marks a sub-agent's turns and links it to the conversation that
// started it.
func (c *conversation) stamp() {
	if c.parent == "" || c.parent == c.id {
		return
	}
	c.res.ParentLinks = append(c.res.ParentLinks, parse.ParentLink{UUID: c.id, ParentUUID: c.parent})
	for i := range c.res.Turns {
		c.res.Turns[i].Sidechain = true
		c.res.Turns[i].Subagent = c.meta
	}
}

// ownText is what the person wrote in a prompt: T3 Code wraps it in a
// user_request block among instructions of its own.
func ownText(prompt string) string {
	const open, end = "<user_request>", "</user_request>"
	_, rest, ok := strings.Cut(prompt, open)
	if !ok {
		return prompt
	}
	if i := strings.LastIndex(rest, end); i >= 0 {
		rest = rest[:i]
	}
	if rest = strings.TrimSpace(rest); rest == "" {
		return prompt
	}
	return rest
}

// spawnMeta describes a sub-agent by the invoke_subagent call that started it.
func spawnMeta(call message) *parse.SubagentMeta {
	if call == nil {
		return nil
	}
	var in struct{ Role, TypeName string }
	_ = json.Unmarshal(call.at(3), &in)
	return &parse.SubagentMeta{AgentType: in.TypeName, Description: in.Role, ToolUseID: call.str(1)}
}

// filePath is the path a file: URI names, or uri itself when it is none.
func filePath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return uri
	}
	p := u.Path
	if len(p) > 2 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p)
}

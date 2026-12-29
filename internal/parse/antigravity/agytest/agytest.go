// Package agytest writes Antigravity conversation databases for tests.
package agytest

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Epoch is the Unix time second 0 of a conversation falls on:
// 2026-12-01T10:00:00Z.
const Epoch = 1796119200

// Msg encodes a protobuf message from pairs of a field number and its value:
// an int, a string or the []byte of another message.
func Msg(pairs ...any) []byte {
	var b []byte
	for i := 0; i < len(pairs); i += 2 {
		num := uint64(pairs[i].(int))
		switch v := pairs[i+1].(type) {
		case int:
			b = binary.AppendUvarint(binary.AppendUvarint(b, num<<3), uint64(v))
		case string:
			b = append(binary.AppendUvarint(binary.AppendUvarint(b, num<<3|2), uint64(len(v))), v...)
		case []byte:
			b = append(binary.AppendUvarint(binary.AppendUvarint(b, num<<3|2), uint64(len(v))), v...)
		default:
			panic("agytest: a field is an int, a string or a []byte")
		}
	}
	return b
}

// at is the timestamp message for sec seconds into the conversation.
func at(sec int) []byte { return Msg(1, Epoch+sec) }

// Step is one row of the steps table.
type Step struct {
	Type, Status  int
	Meta, Payload []byte
}

// Prompt is a person's prompt.
func Prompt(sec int, text string) Step {
	return Step{14, 3, Msg(1, at(sec)), Msg(19, Msg(3, Msg(1, text)))}
}

// Usage is a model call's usage message.
func Usage(model, in, out, cached int, id string) []byte {
	return Msg(1, model, 2, in, 3, out, 5, cached, 11, id)
}

// Reply is a model response that took a second.
func Reply(sec int, usage []byte, text, thinking string) Step {
	return Step{15, 3, Msg(1, at(sec), 8, at(sec+1), 9, usage), Msg(20, Msg(1, text, 3, thinking))}
}

// Tool is a tool step that took a second. args is marshalled to JSON; nil
// leaves the arguments out. shown is the display summary.
func Tool(sec, status int, id, name string, args any, output string, shown []byte) Step {
	call := Msg(1, id, 2, name)
	if args != nil {
		b, err := json.Marshal(args)
		if err != nil {
			panic(err)
		}
		call = Msg(1, id, 2, name, 3, b)
	}
	body := Msg(3, shown)
	if output != "" {
		body = Msg(1, output, 3, shown)
	}
	return Step{132, status, Msg(1, at(sec), 4, call, 8, at(sec+1)), Msg(140, Msg(2, body))}
}

// Spawned is the message a sub-agent's conversation opens with: its prompt
// and the call id of the parent that made it.
func Spawned(sec int, parent, callID, role, typeName, prompt string) Step {
	args, err := json.Marshal(map[string]string{"Prompt": prompt, "Role": role, "TypeName": typeName})
	if err != nil {
		panic(err)
	}
	call := Msg(1, callID, 2, "invoke_subagent", 3, args)
	return Step{101, 3, Msg(1, at(sec)), Msg(114, Msg(4, Msg(3, parent, 4, prompt, 12, Msg(1, Msg(3, call)))))}
}

// Compaction is a context compaction.
func Compaction(sec int) Step { return Step{23, 3, Msg(1, at(sec), 8, at(sec)), nil} }

// Generation is a gen_metadata row: the model's id for a usage message and
// the last step the call had seen.
func Generation(model string, usage []byte, lastStep string) []byte {
	return Msg(1, Msg(19, model, 17, Msg(2, usage), 20, Msg(1, "last_step_index", 2, lastStep)))
}

// Conversation is what one database holds.
type Conversation struct {
	CWD, Parent string
	Steps       []Step
	Generations [][]byte
}

// Write writes c to a new database at path, making its directory.
func Write(tb testing.TB, path string, c Conversation) {
	tb.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tb.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		tb.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			tb.Error(err)
		}
	}()
	Create(tb, db, c)
}

// Create fills the empty database db with c.
func Create(tb testing.TB, db *sql.DB, c Conversation) {
	tb.Helper()
	exec := func(query string, args ...any) {
		if _, err := db.Exec(query, args...); err != nil {
			tb.Fatal(err)
		}
	}
	exec("CREATE TABLE trajectory_metadata_blob (id text, data blob)")
	exec("CREATE TABLE steps (idx integer, step_type integer, status integer, metadata blob, step_payload blob, PRIMARY KEY (idx))")
	exec("CREATE TABLE gen_metadata (idx integer, data blob, PRIMARY KEY (idx))")
	info := Msg(1, Msg(1, "file://"+c.CWD))
	if c.Parent != "" {
		info = Msg(1, Msg(1, "file://"+c.CWD), 5, c.Parent)
	}
	exec("INSERT INTO trajectory_metadata_blob VALUES ('main', ?)", info)
	for i, s := range c.Steps {
		exec("INSERT INTO steps VALUES (?, ?, ?, ?, ?)", i, s.Type, s.Status, s.Meta, s.Payload)
	}
	for i, g := range c.Generations {
		exec("INSERT INTO gen_metadata VALUES (?, ?)", i, g)
	}
}

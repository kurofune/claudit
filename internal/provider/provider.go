// Package provider is the seam between claudit and each agent tool whose
// logs it reads. A Source finds one tool's log files and parses them into
// the per-turn surface the corpus and aggregator consume; the corpus holds a
// list of Sources and never needs to know which tool wrote a file.
package provider

import (
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kurofune/claudit/v2/internal/jsonl"
	"github.com/kurofune/claudit/v2/internal/parse"
	"github.com/kurofune/claudit/v2/internal/srchash"
)

// Source is one provider's logs.
type Source interface {
	// Name is the provider name every turn the Source parses carries in
	// parse.Turn.Provider.
	Name() string
	// Walk invokes fn for every log file the Source owns. When earliest is
	// non-zero, files whose mtime predates it may be skipped.
	Walk(earliest time.Time, fn func(path string, mod time.Time, size int64)) error
	// ParseFile reads one log file Walk yielded.
	ParseFile(r io.Reader, path string) (parse.Result, error)
}

// Storable is a Source whose parse results can be kept on disk.
type Storable interface {
	Source
	// ParserVersion changes whenever the same log could parse differently.
	ParserVersion() string
}

// Appended is a Storable whose logs grow a line at a time, so a grown log
// needs only its new lines read.
type Appended interface {
	Storable
	// LineParser returns a parser for the log at path, or nil when that log
	// is not one plain line after another.
	LineParser(path string) parse.LineParser
}

// Threaded is a Source some of whose logs were started from another log.
type Threaded interface {
	Source
	// LogID names the session or thread the log at path holds, "" for a log
	// nothing is started from.
	LogID(path string) string
	// ParentLogID is the LogID of the log that started the one at path,
	// which parsed to r; "" when none did.
	ParentLogID(path string, r parse.Result) string
}

var (
	_ Appended = (*ClaudeCode)(nil)
	_ Threaded = (*ClaudeCode)(nil)
)

var claudeParserVersion = sync.OnceValue(func() string { return srchash.Of(jsonl.Sources, parse.Sources) })

// ClaudeCode reads Claude Code session JSONL under a projects root
// (~/.claude/projects by default).
type ClaudeCode struct {
	root string
}

// NewClaudeCode returns the Claude Code Source rooted at root.
func NewClaudeCode(root string) *ClaudeCode { return &ClaudeCode{root: root} }

// Name is parse.ProviderClaudeCode.
func (c *ClaudeCode) Name() string { return parse.ProviderClaudeCode }

// Root is the projects root the Source walks.
func (c *ClaudeCode) Root() string { return c.root }

// ParseFile is parse.ParseFile.
func (c *ClaudeCode) ParseFile(r io.Reader, path string) (parse.Result, error) {
	return parse.ParseFile(r, path)
}

// ParserVersion names the version of the Claude Code parser.
func (c *ClaudeCode) ParserVersion() string { return claudeParserVersion() }

// LineParser is parse.NewLineParser.
func (c *ClaudeCode) LineParser(path string) parse.LineParser { return parse.NewLineParser(path) }

// LogID is the session id a session log is named after.
func (c *ClaudeCode) LogID(path string) string {
	if parse.IsSubagentFile(path) {
		return ""
	}
	return strings.TrimSuffix(filepath.Base(path), ".jsonl")
}

// ParentLogID is the session whose directory holds a sub-agent's log.
func (c *ClaudeCode) ParentLogID(path string, _ parse.Result) string {
	if !parse.IsSubagentFile(path) {
		return ""
	}
	return filepath.Base(filepath.Dir(filepath.Dir(path)))
}

// Walk invokes fn for every .jsonl file under the root. When earliest is
// non-zero, files whose mtime predates it are skipped. Tolerates per-entry
// walk errors so a transient FS hiccup mid-walk doesn't abort the whole scan.
func (c *ClaudeCode) Walk(earliest time.Time, fn func(path string, mod time.Time, size int64)) error {
	filter := !earliest.IsZero()
	return filepath.WalkDir(c.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if filter && info.ModTime().Before(earliest) {
			return nil
		}
		fn(path, info.ModTime(), info.Size())
		return nil
	})
}

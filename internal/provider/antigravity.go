package provider

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kurofune/claudit/v2/internal/parse"
	"github.com/kurofune/claudit/v2/internal/parse/antigravity"
	"github.com/kurofune/claudit/v2/internal/srchash"
)

var (
	_ Storable = (*Antigravity)(nil)
	_ Threaded = (*Antigravity)(nil)
)

var antigravityParserVersion = sync.OnceValue(func() string {
	return srchash.Of(parse.Sources, antigravity.Sources)
})

// Antigravity reads the conversation databases of Google's Antigravity agent.
type Antigravity struct {
	roots []string
}

// NewAntigravity returns the Antigravity Source over roots, each a directory
// of <conversation id>.db files or a filepath.Glob pattern naming several.
func NewAntigravity(roots ...string) *Antigravity { return &Antigravity{roots: roots} }

// Name is parse.ProviderAntigravity.
func (a *Antigravity) Name() string { return parse.ProviderAntigravity }

// Root lists the roots the Source walks.
func (a *Antigravity) Root() string { return strings.Join(a.roots, ", ") }

// ParseFile is antigravity.ParseFile. It opens the database at path itself,
// since SQLite reads the files beside it too, and leaves r unread.
func (a *Antigravity) ParseFile(_ io.Reader, path string) (parse.Result, error) {
	return antigravity.ParseFile(path)
}

// ParserVersion names the version of the conversation parser.
func (a *Antigravity) ParserVersion() string { return antigravityParserVersion() }

// LogID is the conversation a database is named after.
func (a *Antigravity) LogID(path string) string { return antigravity.ConversationID(path) }

// ParentLogID is the conversation that started a sub-agent's.
func (a *Antigravity) ParentLogID(_ string, r parse.Result) string {
	if len(r.ParentLinks) == 0 {
		return ""
	}
	return r.ParentLinks[0].ParentUUID
}

// Walk invokes fn for every database directly in a root, with the size and
// mtime its write-ahead log brings it to. A missing root yields nothing;
// another failure does not stop the walk, and Walk returns the first.
func (a *Antigravity) Walk(earliest time.Time, fn func(path string, mod time.Time, size int64)) error {
	var walkErr error
	record := func(err error) {
		if walkErr == nil && !errors.Is(err, fs.ErrNotExist) {
			walkErr = err
		}
	}
	for _, root := range a.roots {
		dirs, err := filepath.Glob(root)
		if err != nil {
			record(err)
		}
		for _, dir := range dirs {
			entries, err := os.ReadDir(dir)
			if err != nil {
				record(err)
			}
			for _, e := range entries {
				if e.IsDir() || filepath.Ext(e.Name()) != ".db" {
					continue
				}
				info, err := e.Info()
				if err != nil {
					record(err)
					continue
				}
				path := filepath.Join(dir, e.Name())
				mod, size := info.ModTime(), info.Size()
				if wal, err := os.Stat(path + "-wal"); err == nil && wal.Size() > 0 {
					size += wal.Size()
					if wal.ModTime().After(mod) {
						mod = wal.ModTime()
					}
				}
				if mod.Before(earliest) {
					continue
				}
				fn(path, mod, size)
			}
		}
	}
	return walkErr
}

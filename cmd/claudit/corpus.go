package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kurofune/claudit/v2/internal/corpus"
	"github.com/kurofune/claudit/v2/internal/pricing"
	"github.com/kurofune/claudit/v2/internal/provider"
)

func defaultProjectsRoot() string {
	// Honor CLAUDE_CONFIG_DIR the same way Claude Code itself does: when
	// set, every ~/.claude path is rerouted under it. Users on dotfiles
	// setups, non-default drives, or sandboxed configs rely on this.
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "projects")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "projects")
}

// defaultCodexRoot is where Codex writes its rollouts: $CODEX_HOME/sessions
// when CODEX_HOME is set (Codex's own override for ~/.codex), else
// ~/.codex/sessions.
func defaultCodexRoot() string {
	if dir := os.Getenv("CODEX_HOME"); dir != "" {
		return filepath.Join(dir, "sessions")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex", "sessions")
}

// codexRootFlag registers --codex-root on fs, defaulting to defaultCodexRoot.
func codexRootFlag(fs *flag.FlagSet) *string {
	return fs.String("codex-root", defaultCodexRoot(), "Codex sessions directory to watch beside --root (defaults to $CODEX_HOME/sessions or ~/.codex/sessions; empty string disables)")
}

// defaultAntigravityRoots are where Antigravity keeps conversations: its CLI's
// own directory and the ones T3 Code runs it in.
func defaultAntigravityRoots() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return strings.Join([]string{
		filepath.Join(home, ".gemini", "antigravity-cli", "conversations"),
		filepath.Join(home, ".t3", "userdata", "providers", "antigravity", "*", "antigravity-acp", "conversations"),
	}, string(filepath.ListSeparator))
}

// antigravityRootFlag registers --antigravity-root on fs, defaulting to
// defaultAntigravityRoots.
func antigravityRootFlag(fs *flag.FlagSet) *string {
	return fs.String("antigravity-root", defaultAntigravityRoots(), "Antigravity (Gemini) conversation directories to watch beside --root, separated by "+string(filepath.ListSeparator)+", * allowed (empty string disables)")
}

// newServeCache is the corpus serve polls: the Claude Code projects root and,
// unless empty, the Codex sessions root and the Antigravity ones.
func newServeCache(root, codexRoot, antigravityRoots string) *corpus.Cache {
	sources := []provider.Source{provider.NewClaudeCode(root)}
	if codexRoot != "" {
		sources = append(sources, provider.NewCodex(codexRoot))
	}
	if roots := filepath.SplitList(antigravityRoots); len(roots) > 0 {
		sources = append(sources, provider.NewAntigravity(roots...))
	}
	return corpus.New(sources...)
}

// defaultLogCache is where parsed logs are kept between runs:
// ~/Library/Caches/claudit/logs on macOS, ~/.cache/claudit/logs on Linux.
func defaultLogCache() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "claudit", "logs")
}

// logCacheFlag registers --log-cache on fs, defaulting to defaultLogCache.
func logCacheFlag(fs *flag.FlagSet) *string {
	return fs.String("log-cache", defaultLogCache(), "directory to keep parsed logs in, so a restart reads only what is new (holds prompt text, readable by you only; safe to delete; empty string disables)")
}

// useLogCache makes cache keep parsed logs in dir unless dir is empty. It
// works without one, only slower to start, so a failure is a warning.
func useLogCache(cache *corpus.Cache, dir string) {
	if dir == "" {
		return
	}
	store, err := corpus.OpenStore(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "claudit: parsed logs will not be kept (%v)\n", err)
		return
	}
	cache.UseStore(store)
	go store.Prune()
}

// loadPrices resolves the prices file (default or override) and parses it.
func loadPrices(override string) (*pricing.Table, error) {
	pricesFile := override
	if pricesFile == "" {
		p, err := pricing.DefaultPath()
		if err != nil {
			return nil, err
		}
		pricesFile = p
	}
	return pricing.Load(pricesFile)
}

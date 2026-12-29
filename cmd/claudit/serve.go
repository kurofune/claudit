package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"runtime/metrics"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kurofune/claudit/v2/internal/aggregate"
	"github.com/kurofune/claudit/v2/internal/serve"
)

// minServeMemory is the soft memory limit serve starts with: it caches
// multi-hundred-MB rendered payloads, and without a limit Go's default GOGC
// policy holds ~2× live heap in RSS.
const minServeMemory = 1536 << 20

// holdServeMemory keeps the soft limit at serveMemoryLimit as logs load,
// until ctx is done. A GOMEMLIMIT the user set stands.
func holdServeMemory(ctx context.Context) {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	live := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	limit := int64(minServeMemory)
	debug.SetMemoryLimit(limit)
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			metrics.Read(live)
			if next := serveMemoryLimit(int64(live[0].Value.Uint64())); next != limit {
				limit = next
				debug.SetMemoryLimit(limit)
			}
		}
	}()
}

// serveMemoryLimit is the soft limit for live bytes of heap: half as much
// again, since a limit near or under the live heap has the collector run
// without pause. It moves in steps of 256 MiB.
func serveMemoryLimit(live int64) int64 {
	const step = 256 << 20
	return max(minServeMemory, (live*3/2+step-1)/step*step)
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("claudit serve", flag.ExitOnError)
	defaultRoot := defaultProjectsRoot()
	root := fs.String("root", defaultRoot, "root directory to watch (defaults to $CLAUDE_CONFIG_DIR/projects or ~/.claude/projects)")
	codexRoot := codexRootFlag(fs)
	antigravityRoots := antigravityRootFlag(fs)
	logCache := logCacheFlag(fs)
	bind := fs.String("bind", "127.0.0.1", "host to bind on (loopback only by default; pass 0.0.0.0 to expose to your LAN at your own risk)")
	port := fs.Int("port", 8787, "TCP port to listen on")
	pricesPath := fs.String("prices", "", "override pricing YAML path (default: ~/.config/claudit/prices.yaml)")
	pollMS := fs.Int("poll-ms", 2000, "how often to re-scan the projects root for changed JSONLs")
	last := fs.String("last", "7d", "default time window when the URL doesn't specify one — Nd or Nw (use empty string to disable; ?scope=all also lifts it per-request)")
	hotspots := fs.Int("hotspots", 10, "default hotspots count when ?hotspots is not in the URL (0 disables)")
	by := fs.String("by", "day", "default trend bucket when ?by is not in the URL (day|week|month|off)")
	cacheSize := fs.Int("cache", 16, "max rendered HTML responses to cache, keyed on (filter, generation); 0 disables")
	openBrowser := fs.Bool("open", true, "open the report in your default browser on startup (skipped on headless hosts)")
	fs.Usage = func() {
		ew := &errWriter{w: fs.Output()}
		ew.Println("claudit serve — run a local web daemon that serves a live-updating report.")
		ew.Println()
		ew.Println("Usage:")
		ew.Println("  claudit serve [flags]")
		ew.Println()
		ew.Println("The server binds to 127.0.0.1 by default. The report can contain prompt")
		ew.Println("text and CWD paths, has no authentication, and is meant for single-user")
		ew.Println("localhost use only. Exposing it to other hosts is at your own risk.")
		ew.Println()
		ew.Println("Filter via URL query params:")
		ew.Println("  /?project=myrepo&last=7d")
		ew.Println("  /?since=2026-05-01&until=2026-05-15&by=week")
		ew.Println()
		ew.Println("Flags:")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *port < 1 || *port > 65535 {
		return fmt.Errorf("--port: must be 1..65535, got %d", *port)
	}
	listenAddr, err := bindListenAddr(*bind, *port)
	if err != nil {
		return err
	}
	period := aggregate.Period(*by)
	switch *by {
	case "off":
		period = aggregate.Period("")
	case "day", "week", "month":
		// already set
	default:
		return fmt.Errorf("--by: must be one of day|week|month|off, got %q", *by)
	}

	var defaultLast time.Duration
	if *last != "" {
		d, err := serveParseLastDuration(*last)
		if err != nil {
			return fmt.Errorf("--last: %w", err)
		}
		defaultLast = d
	}

	prices, err := loadPrices(*pricesPath)
	if err != nil {
		return err
	}

	cache := newServeCache(*root, *codexRoot, *antigravityRoots)
	useLogCache(cache, *logCache)
	srv := serve.NewServer(cache, serve.Options{
		Bind:             listenAddr,
		Prices:           prices,
		PollInterval:     time.Duration(*pollMS) * time.Millisecond,
		DefaultLast:      defaultLast,
		DefaultHotspots:  *hotspots,
		DefaultPeriod:    period,
		MaxCachedRenders: *cacheSize,
		Version:          versionShort(),
	})

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	holdServeMemory(ctx)
	srv.Start(ctx)

	// Banner. Print before we block on Serve so users see the URL
	// even if the listener fails — surface address conflicts loud.
	addr := srv.Addr()
	fmt.Fprintf(os.Stderr, "claudit serve: watching %s\n", *root)
	if *codexRoot != "" {
		fmt.Fprintf(os.Stderr, "claudit serve: watching %s (codex)\n", *codexRoot)
	}
	for _, dir := range filepath.SplitList(*antigravityRoots) {
		fmt.Fprintf(os.Stderr, "claudit serve: watching %s (antigravity)\n", dir)
	}
	fmt.Fprintf(os.Stderr, "claudit serve: listening on %s (Ctrl-C to stop)\n", addr)
	if isNonLoopbackBind(*bind) {
		fmt.Fprintln(os.Stderr, "claudit serve: WARNING — bound to a non-loopback address; this exposes prompt text on your network.")
	}

	if *openBrowser {
		if serve.LooksHeadless() {
			fmt.Fprintln(os.Stderr, "claudit serve: headless host detected; skipping --open")
		} else {
			// Fire-and-forget. Errors here aren't fatal — the URL is
			// printed above and the user can click it directly.
			if err := serve.OpenBrowser(addr); err != nil {
				fmt.Fprintf(os.Stderr, "claudit serve: --open failed: %v\n", err)
			}
		}
	}

	return srv.ListenAndServe(ctx)
}

// bindListenAddr validates that bind is a host without a port and
// returns the listen address composed with port. IPv6 literals like
// "::1" or "[::1]" are hosts, not host:port pairs — net.SplitHostPort
// fails on both, which is exactly the "no port present" signal we want.
func bindListenAddr(bind string, port int) (string, error) {
	if _, _, err := net.SplitHostPort(bind); err == nil {
		return "", fmt.Errorf("--bind takes a host only (got %q); use --port to set the port", bind)
	}
	// Un-bracket "[::1]" so JoinHostPort (which adds brackets to any
	// host containing a colon) doesn't double-wrap it.
	return net.JoinHostPort(trimIPv6Brackets(bind), strconv.Itoa(port)), nil
}

// trimIPv6Brackets strips one layer of "[...]" from a bracketed IPv6
// literal, leaving other hosts untouched.
func trimIPv6Brackets(host string) string {
	return strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
}

// isNonLoopbackBind reports whether bind addresses something other
// than the loopback interface — the trigger for the LAN-exposure
// warning printed at startup.
func isNonLoopbackBind(bind string) bool {
	if bind == "" {
		return true
	}
	host := trimIPv6Brackets(bind)
	if strings.EqualFold(host, "localhost") {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		// Unknown hostname — be conservative and warn. Hostnames that
		// actually resolve to loopback are rare; LAN-routable names are
		// the common case.
		return true
	}
	return !ip.IsLoopback()
}

// serveParseLastDuration parses "Nd" or "Nw" — same shape as the
// report command's --last and the URL ?last= parser. Local copy to
// keep cmd/claudit's dep surface on internal/serve narrow.
func serveParseLastDuration(s string) (time.Duration, error) {
	if len(s) < 2 {
		return 0, fmt.Errorf("expected Nd or Nw, got %q", s)
	}
	unit := s[len(s)-1]
	var mult time.Duration
	switch unit {
	case 'd':
		mult = 24 * time.Hour
	case 'w':
		mult = 7 * 24 * time.Hour
	default:
		return 0, fmt.Errorf("unit must be 'd' or 'w', got %q", string(unit))
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil {
		return 0, fmt.Errorf("expected positive integer prefix, got %q", s)
	}
	if n <= 0 {
		return 0, fmt.Errorf("must be positive, got %d", n)
	}
	return time.Duration(n) * mult, nil
}

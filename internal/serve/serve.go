package serve

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/kurofune/claudit/v2/internal/agentflow"
	"github.com/kurofune/claudit/v2/internal/aggregate"
	"github.com/kurofune/claudit/v2/internal/pricing"
)

// Options configures the server. Bind defaults to loopback only; do
// not change that without a deliberate decision — the report can
// contain prompt text and CWD paths and is not authenticated.
type Options struct {
	Bind         string // host:port, e.g. "127.0.0.1:8787"
	Prices       *pricing.Table
	PollInterval time.Duration

	// Defaults applied when the URL query doesn't pin them. These
	// narrow the served report into the "operational dashboard"
	// shape: last week's data, top sessions. The full archive view
	// is one click away via ?scope=all.
	DefaultLast     time.Duration // 0 disables the default time window
	DefaultHotspots int
	DefaultPeriod   aggregate.Period

	// MaxCachedRenders bounds the (filter, generation) HTML cache.
	// 0 disables caching; 16 is plenty for a single-user tool.
	MaxCachedRenders int

	// MaxCachedRenderBytes bounds the render cache's resident bytes
	// (plain + gzip bodies summed across entries). 0 means the default
	// of 256 MiB. Entry-count and byte bounds are enforced together;
	// see renderLRU.
	MaxCachedRenderBytes int64

	// Version is the short build label rendered in the report's
	// sidebar chrome. Set by cmd/claudit/serve.go from versionShort();
	// internal/serve stays free of debug.ReadBuildInfo so the package
	// remains import-cycle-free and unit-testable.
	Version string

	// Logger is used for the access log and refresh-error reports.
	// nil → slog.Default(). Request-scoped log records carry a
	// request_id attribute so a single failed render can be
	// correlated across the events it produced.
	Logger *slog.Logger
}

// Server is the long-lived HTTP daemon. Build with NewServer, then
// call ListenAndServe (or Serve for a custom listener — used by
// tests).
type Server struct {
	cache *Cache
	opts  Options
	mux   *http.ServeMux

	// subagentLookup memoizes the .meta.json read per source file so a
	// stable session doesn't re-stat the same sibling on every render.
	// Built once in NewServer; the cache lives as long as the Server.
	subagentLookup aggregate.SubagentLookup

	// renderCache stores gzip-encoded and plain response bodies keyed
	// on (canonical-query, section, generation) for every served-mode
	// endpoint — "html" for the rendered report, "data" for the JSON
	// payload, with room for one-per-API-tab section labels in later
	// phases. Section in the key means HTML and JSON halves of one
	// pageload coexist without churning each other (replacing the
	// pre-Phase-1 dual-LRU split). Bounded by entry count AND resident
	// bytes (MaxCachedRenderBytes); each store also sweeps entries from
	// older snapshot generations, which are unreachable because lookups
	// always use the current generation. nil when MaxCachedRenders ==
	// 0.
	renderCache *renderLRU

	// aggregateSF collapses concurrent in-flight aggregate
	// builds for the same (snapshot generation, canonical query).
	// Without it, N parallel cold first-paint fetches (one per browser
	// tab, or the canonical "open /; page fetches /_claudit/data.json
	// in parallel" pageload) each ran the full multi-second
	// aggregation independently. With singleflight, one runs and the
	// rest share the result.
	aggregateSF singleflight.Group

	// aggregateBuildN counts the number of aggregate builds
	// actually executed (i.e. once per singleflight.Do callback
	// invocation). Test-only hook for asserting the collapse — see
	// TestServer_Singleflight_CollapsesConcurrentBuilds.
	aggregateBuildN atomic.Int64

	// promptMemoMu guards promptMemo, the per-generation cache of the
	// query-independent corpus structures (PromptIndex + ReplaySet).
	// Both are built from the unfiltered snapshot, so every query at
	// the same snapshot generation produces bit-identical copies —
	// cache exactly one generation and replace it on mismatch (older
	// generations are unreachable the moment a newer one exists).
	promptMemoMu sync.Mutex
	promptMemo   *promptMemo

	// filterAggMu guards storyMemo, the stories built per (filter,
	// session, stamps of its files) (sessionStory), indexMemo, the session
	// indexes built at the current generation, and indexHist, each
	// filter's last index rows for the next generation to reuse and the
	// builds a ?since cursor can name (sessionIndex), with indexRowBuilds
	// counting each session's row builds.
	filterAggMu    sync.Mutex
	storyMemo      map[string]*storyMemoEntry
	storyMemoTick  int64
	indexMemo      map[string]agentflow.SessionIndex
	indexMemoGen   int64
	indexHist      map[string]*indexHistory
	indexRowBuilds map[string]int
	// cursorInstance names this server in the /sessions cursors it
	// issues, so a cursor from an earlier instance, whose generations
	// overlap this one's, answers the full index.
	cursorInstance string
	// storySF collapses concurrent builds of one story; storyBuildN
	// counts the builds.
	storySF     singleflight.Group
	storyBuildN atomic.Int64

	// layoutMu guards layoutMemo, the current generation's
	// agentflow.Layout (layout).
	layoutMu   sync.Mutex
	layoutMemo *agentflow.Layout
	layoutGen  int64

	// now is the API sections' clock; nil reads time.Now. Tests set it to
	// cross a time boundary without the snapshot moving.
	now func() time.Time

	// promptIndexBuildN counts the number of PromptIndex+ReplaySet
	// builds actually executed (i.e. memo misses). Test-only hook —
	// see promptIndexBuildCount / prompt_memo_test.go.
	promptIndexBuildN atomic.Int64

	// shutdownTimeout caps the graceful-drain wait in serve(). Defaults
	// to 3s; tests override it to force the deadline-exceeded path.
	shutdownTimeout time.Duration

	// shutdownCh is closed at the start of serve()'s shutdown path so
	// long-lived handlers (SSE in particular) can wake from their
	// select loop and return promptly. Without it, http.Server.Shutdown
	// would pin on in-flight SSE connections until shutdownTimeout
	// fires. Closed exactly once via shutdownOnce.
	shutdownCh   chan struct{}
	shutdownOnce sync.Once

	// assets is the rewrite-once-at-startup manifest of the SPA's
	// /web/ source tree. Built by buildAssetManifest during NewServer
	// and served by handleApp + handleWebAsset. nil if the embed walk
	// ever fails — handlers fall through to 500 or 404 in that case
	// rather than crashing the whole daemon.
	assets *assetManifest
}

// NewServer wires the cache, the default options, and the routes.
// Does not start the poller — call Start to begin background refresh.
func NewServer(cache *Cache, opts Options) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 2 * time.Second
	}
	if opts.DefaultPeriod == "" {
		opts.DefaultPeriod = aggregate.Period("day")
	}
	if opts.MaxCachedRenderBytes <= 0 {
		opts.MaxCachedRenderBytes = defaultMaxCachedRenderBytes
	}
	s := &Server{
		cache:           cache,
		opts:            opts,
		mux:             http.NewServeMux(),
		subagentLookup:  aggregate.NewMemoizedSubagentLookup(),
		shutdownTimeout: 3 * time.Second,
		shutdownCh:      make(chan struct{}),
		indexHist:       map[string]*indexHistory{},
		indexRowBuilds:  map[string]int{},
		indexMemo:       map[string]agentflow.SessionIndex{},
		cursorInstance:  newCursorInstance(),
	}
	if opts.MaxCachedRenders > 0 {
		// One LRU holds entries for every section (html, data, and
		// future per-API-tab keys). Cap is doubled vs. the pre-Phase-1
		// per-LRU cap so that pre-warming the JSON cache from a /
		// render doesn't halve the effective per-section capacity. The
		// byte budget (defaulted above) is what actually bounds memory
		// — bodies can run to hundreds of MB, so the count cap alone
		// is no bound at all.
		s.renderCache = newRenderLRU(opts.MaxCachedRenders*2, opts.MaxCachedRenderBytes)
	}
	// Build the SPA asset manifest at startup. A failure here means
	// the embedded web/ tree is broken — the rest of the daemon can
	// still serve / and the API, but /app and /_claudit/web/* will
	// 500/404. Log loudly so a developer notices.
	manifest, aerr := buildAssetManifest(webFS, webRoot)
	if aerr != nil {
		opts.Logger.LogAttrs(context.Background(), slog.LevelError, "serve: build asset manifest failed",
			slog.Any("err", aerr))
	} else {
		s.assets = manifest
		// {{version}} placeholder in index.html → the build label in the
		// sidebar footer (or removed entirely when opts.Version is empty,
		// e.g. tests / unstamped binaries). Substituted once at startup
		// against the already-rewritten shell body so handleApp stays a
		// straight memcpy.
		substituteVersionPlaceholder(manifest, opts.Version)
	}
	s.routes()
	return s
}

// substituteVersionPlaceholder swaps the literal "{{version}}" token in
// the SPA shell for either a populated <footer class="nav-footer"> or an
// empty string when version is blank. Operates on the in-memory entry
// body directly — the manifest's ETag hash is derived from the original
// source bytes, so mutating .body here leaves cache validation
// untouched.
func substituteVersionPlaceholder(m *assetManifest, version string) {
	entry, ok := m.bySourceName["index.html"]
	if !ok {
		return
	}
	var replacement []byte
	if version != "" {
		replacement = []byte(`<footer class="nav-footer">` + htmlEscape(version) + `</footer>`)
	}
	entry.setBody(bytes.ReplaceAll(entry.body, []byte("{{version}}"), replacement))
}

// htmlEscape escapes the four characters that matter inside a text
// node so a malicious or weird version string can't break out of the
// footer markup. Kept local to avoid pulling in html/template just for
// this single substitution.
func htmlEscape(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
	)
	return r.Replace(s)
}

func (s *Server) routes() {
	// Method-qualified Go 1.22+ patterns: "GET /path" also matches
	// HEAD (net/http documents this), and a mismatched verb gets
	// ServeMux's 405 + Allow header — no per-handler method checks.
	// Note there is deliberately NO methodless catch-all: a "/"
	// subtree route would match every verb and swallow the 405s the
	// method-qualified patterns otherwise produce.
	//
	// "GET /{$}" serves the SPA shell at exactly "/". /app is retained
	// as an alias so URLs learned during the Phase-5 A/B window keep
	// working — both routes go through handleApp.
	s.mux.HandleFunc("GET /{$}", s.handleApp)
	s.mux.HandleFunc("GET "+appPath, s.handleApp)
	s.mux.HandleFunc("/_claudit/healthz", s.handleHealthz)
	// /events stays methodless: the SSE handler enforces GET-only
	// itself because it must also reject HEAD, which a "GET /events"
	// pattern would silently admit.
	s.mux.HandleFunc("/events", s.handleEvents)

	// Phase 3: thin API. /_claudit/api/snapshot is no-store; the
	// rest are ETag-cached so the SPA can short-circuit revisits.
	s.mux.HandleFunc("GET "+apiPathSnapshot, s.handleAPISnapshot)
	s.mux.HandleFunc("GET "+apiPathOverview, s.handleAPIOverview)
	s.mux.HandleFunc("GET "+apiPathCost, s.handleAPICost)
	s.mux.HandleFunc("GET "+apiPathTokens, s.handleAPITokens)
	s.mux.HandleFunc("GET "+apiPathTools, s.handleAPITools)
	s.mux.HandleFunc("GET "+apiPathSubagents, s.handleAPISubagents)
	s.mux.HandleFunc("GET "+apiPathTrends, s.handleAPITrends)
	s.mux.HandleFunc("GET "+apiPathAnomalies, s.handleAPIAnomalies)
	s.mux.HandleFunc("POST "+apiPathTheme, s.handleAPITheme)
	s.mux.HandleFunc("GET "+apiPathAgentsFull, s.handleAPIAgentsFull)
	s.mux.HandleFunc("GET "+apiPathSessions, s.handleAPISessions)
	s.mux.HandleFunc("GET "+apiPathSessionsStory, s.handleAPISessionsStory)
	s.mux.HandleFunc("GET "+apiPathSessionsSummary, s.handleAPISessionsSummary)

	s.mux.HandleFunc("GET "+webAssetURLPrefix, s.handleWebAsset)

	// Profiling endpoints. The server binds loopback-only by default and
	// the report itself already exposes prompt text, so pprof adds no new
	// exposure class. Registered on s.mux explicitly — a blank import of
	// net/http/pprof would register on http.DefaultServeMux instead.
	s.mux.HandleFunc("/debug/pprof/", pprof.Index)
	s.mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	s.mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	s.mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	s.mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
}

// Handler exposes the http.Handler. Useful for httptest in tests.
// withRequestID is the outermost wrap so every downstream layer
// (including withBodyLimit's error paths) sees a non-empty
// request_id on the context.
func (s *Server) Handler() http.Handler { return withRequestID(withBodyLimit(s.mux)) }

// maxRequestBytes caps the bytes any handler can read from r.Body.
// Defense-in-depth: today's handlers don't read bodies at all (GET/HEAD
// only), but a future handler shouldn't have to remember to bound its
// own reads. 1 MiB is generous for any plausible legitimate request and
// small enough that a hostile client can't pin memory at scale.
const maxRequestBytes = 1 << 20

// withBodyLimit wraps next so every request's body is capped at
// maxRequestBytes. http.MaxBytesReader installs the limit on r.Body;
// over-cap reads surface as *http.MaxBytesError, which downstream
// handlers can treat the same as any read failure.
func withBodyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
		next.ServeHTTP(w, r)
	})
}

// requestIDCtxKey is the unexported type used to store the request_id
// on a context. Unexported so external packages can't collide.
type requestIDCtxKey struct{}

// maxInboundRequestIDLen bounds X-Request-ID echoes. Long enough for
// realistic UUIDs and trace IDs, short enough that an abusive client
// can't bloat log lines or response headers.
const maxInboundRequestIDLen = 128

// withRequestID installs a request_id on the context and echoes it
// back in the X-Request-ID response header. Honors an inbound
// X-Request-ID if it looks safe (printable ASCII, ≤128 chars, no
// whitespace or control characters); otherwise generates a fresh
// 16-hex-char value from crypto/rand. The strictness on inbound IDs is
// belt-and-suspenders against log injection — slog quotes values that
// contain whitespace, but rejecting them outright keeps the header and
// the log line in lockstep.
func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := sanitizeInboundRequestID(r.Header.Get("X-Request-ID"))
		if id == "" {
			id = newRequestID()
		}
		w.Header().Set("X-Request-ID", id)
		ctx := context.WithValue(r.Context(), requestIDCtxKey{}, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// sanitizeInboundRequestID returns the inbound ID if it's safe to echo
// (non-empty, printable ASCII, no spaces, ≤maxInboundRequestIDLen)
// and "" otherwise so the middleware can generate a fresh one.
func sanitizeInboundRequestID(in string) string {
	if in == "" || len(in) > maxInboundRequestIDLen {
		return ""
	}
	for i := 0; i < len(in); i++ {
		c := in[i]
		if c <= 0x20 || c >= 0x7f {
			return ""
		}
	}
	return in
}

// newRequestID returns 16 hex chars of random data. crypto/rand.Read
// only fails when the kernel RNG is misconfigured; we fall back to a
// time-based ID so a degraded entropy source can't take the server
// down. The ID is not security-sensitive — it's a correlation token.
func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("t%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// requestIDFromContext returns the request_id stored by withRequestID,
// or "" if the context did not pass through the middleware (e.g., a
// test that calls a handler directly on s.mux).
func requestIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(requestIDCtxKey{}).(string); ok {
		return v
	}
	return ""
}

// reqLogger returns the server's base logger with the request_id
// attached if one is on the context. Handler logging should always
// go through this so log records carry the correlation token.
func (s *Server) reqLogger(ctx context.Context) *slog.Logger {
	if id := requestIDFromContext(ctx); id != "" {
		return s.opts.Logger.With("request_id", id)
	}
	return s.opts.Logger
}

// Start loads the default window's logs in the background and then keeps them
// current. It returns at once: a request waits for the logs its own window
// needs (cover), so none is answered from a snapshot that lacks them.
func (s *Server) Start(ctx context.Context) {
	gens, unsub := s.cache.SubscribeGeneration()
	go s.warmLayouts(ctx, gens, unsub)
	go func() {
		if err := s.cache.Cover(ctx, s.defaultWindowStart()); err != nil && ctx.Err() == nil {
			s.opts.Logger.LogAttrs(ctx, slog.LevelError, "serve: initial load failed", slog.Any("err", err))
		}
		if ctx.Err() != nil {
			return
		}
		s.cache.RunPoller(ctx, s.opts.PollInterval, func(err error) {
			s.opts.Logger.LogAttrs(ctx, slog.LevelError, "serve: refresh failed", slog.Any("err", err))
		})
	}()
}

// warmLayouts builds each published generation's session layout as it
// lands, so a session request rarely waits on it: while a log writes, the
// generation moves every poll.
func (s *Server) warmLayouts(ctx context.Context, gens <-chan int64, unsub func()) {
	defer unsub()
	s.layout(s.cache.Snapshot())
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-gens:
			if !ok {
				return
			}
			s.layout(s.cache.Snapshot())
		}
	}
}

// layoutGeneration is the generation of the layout built last. Test-only
// accessor.
func (s *Server) layoutGeneration() int64 {
	s.layoutMu.Lock()
	defer s.layoutMu.Unlock()
	if s.layoutMemo == nil {
		return 0
	}
	return s.layoutGen
}

// ListenAndServe binds opts.Bind and serves until ctx is canceled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.opts.Bind)
	if err != nil {
		return fmt.Errorf("bind %s: %w", s.opts.Bind, err)
	}
	return s.serve(ctx, ln)
}

// Serve is like ListenAndServe but takes a pre-bound listener; used
// by tests that want an ephemeral port.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	return s.serve(ctx, ln)
}

// writeTimeout bounds writing one response.
const writeTimeout = 60 * time.Second

// buildHTTPServer constructs the *http.Server with hardening timeouts
// applied. Slow-loris and stalled-client protection: every kind of
// indefinite hold (headers, body, response write, idle keep-alive)
// gets a bound. Values are conservative defaults — claudit renders
// can be heavy so WriteTimeout is generous, and IdleTimeout permits
// keep-alive reuse for the auto-reload poller. The /events stream lifts
// WriteTimeout for its own response (handleEvents); every other route
// keeps it.
func (s *Server) buildHTTPServer() *http.Server {
	return &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       120 * time.Second,
	}
}

func (s *Server) serve(ctx context.Context, ln net.Listener) error {
	srv := s.buildHTTPServer()
	errCh := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()
	select {
	case <-ctx.Done():
		// Wake long-lived handlers (SSE) first so they return promptly
		// instead of pinning Shutdown until shutdownTimeout fires.
		s.signalShutdown()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), s.shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			s.opts.Logger.LogAttrs(ctx, slog.LevelError, "serve: shutdown failed", slog.Any("err", err))
		}
		return nil
	case err := <-errCh:
		return err
	}
}

// signalShutdown closes s.shutdownCh exactly once so every selector
// blocked on it wakes. Idempotent; called only by serve() today, but a
// future test could call it directly to exercise the drain path.
func (s *Server) signalShutdown() {
	s.shutdownOnce.Do(func() { close(s.shutdownCh) })
}

// Addr returns the bind address as a printable URL for the startup
// banner. Strips the loopback wildcard "" → "127.0.0.1".
func (s *Server) Addr() string {
	a := s.opts.Bind
	if strings.HasPrefix(a, ":") {
		a = "127.0.0.1" + a
	}
	return "http://" + a
}

// applyDefaults overlays server defaults onto an unset query. Mutates
// q in place; the SPA renders its own scope chrome from the snapshot
// API payload, so no descriptor return is needed.
//
// Rules:
//   - ?scope=all skips every server narrowing.
//   - Server's DefaultLast applies only when the URL specified no
//     time-window keys at all (?last, ?since, ?until).
//   - Server's DefaultHotspots / DefaultPeriod apply
//     when the URL didn't specify them.
func (s *Server) applyDefaults(q *Query, now time.Time) {
	urlSetWindow := q.URLHasLast || q.URLHasSince || q.URLHasUntil
	applyDefaultWindow := !q.ScopeAll && !urlSetWindow && s.opts.DefaultLast > 0
	if applyDefaultWindow {
		midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		q.Filter.Since = midnight.Add(-s.opts.DefaultLast)
	}

	if q.Hotspots < 0 {
		q.Hotspots = s.opts.DefaultHotspots
	}
	if !q.URLHasPeriod {
		q.Period = s.opts.DefaultPeriod
	}

	// Single-day window → switch from daily to hourly buckets so the
	// same-day view still draws a chart, broken down by hour. The
	// totals series spans midnight..now (capped at the day's end for a
	// past day) so the chart runs from midnight to the current time
	// regardless of when activity started. Explicit ?by wins.
	if !q.URLHasPeriod && q.URLHasSince && q.URLHasUntil && isSingleLocalDay(q.Filter.Since, q.Filter.Until) {
		q.Period = aggregate.PeriodHour
		q.TrendFillStart = q.Filter.Since
		end := q.Filter.Until.Add(-time.Nanosecond)
		if now.Before(end) {
			end = now
		}
		q.TrendFillEnd = end
	}
}

// isSingleLocalDay reports whether [since, until) covers exactly one
// local calendar day — i.e. since is local midnight and until is the
// next local midnight. This is what the date picker emits when start
// and end are the same day (until is the exclusive next day). AddDate
// keeps the check correct across DST transitions.
func isSingleLocalDay(since, until time.Time) bool {
	if since.IsZero() || until.IsZero() {
		return false
	}
	s := since.Local()
	midnight := time.Date(s.Year(), s.Month(), s.Day(), 0, 0, 0, 0, s.Location())
	if !s.Equal(midnight) {
		return false
	}
	return until.Equal(midnight.AddDate(0, 0, 1))
}

// sharedAggregateData runs buildAggregator for
// (snap.Generation, q.rawQuery), collapsing concurrent in-flight
// computations into one via singleflight. The pageload pattern that
// motivated this is the cold open: the browser fetches / and then,
// once the HTML lands, fetches /_claudit/data.json — but those two
// hits can also arrive in parallel (Cmd-R + the page's own preload),
// and so can N tabs of the same URL. Without the collapse each one
// independently re-ran the multi-second build; with it, exactly one
// build is in flight at a time per (rawQuery, generation).
//
// The build counter is incremented inside the singleflight callback,
// so it's incremented exactly once per actual build — not per caller.
// Test-only accessor: aggregateBuildCount().
//
// A request whose client already hung up returns ctx's error without
// building, so the handler can drop it silently instead of paying for
// a build nobody will read.
func (s *Server) sharedAggregateData(ctx context.Context, snap *Snapshot, q Query) (*aggregate.Aggregator, error) {
	return s.aggregateData(ctx, snap, q, true)
}

// promptFreeAggregateData is sharedAggregateData for a section that reads
// no per-prompt figure: its Aggregator skips the PromptIndex, the costliest
// per-generation structure, under a singleflight key of its own.
func (s *Server) promptFreeAggregateData(ctx context.Context, snap *Snapshot, q Query) (*aggregate.Aggregator, error) {
	return s.aggregateData(ctx, snap, q, false)
}

func (s *Server) aggregateData(ctx context.Context, snap *Snapshot, q Query, prompts bool) (*aggregate.Aggregator, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%d|%s", snap.Generation, q.rawQuery)
	if !prompts {
		key += "|prompt-free"
	}
	v, err, _ := s.aggregateSF.Do(key, func() (any, error) {
		s.aggregateBuildN.Add(1)
		if !prompts {
			return s.buildPromptFreeAggregator(snap, q), nil
		}
		return s.buildAggregator(snap, q), nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*aggregate.Aggregator), nil
}

// aggregateBuildCount returns the number of aggregate builds
// executed since the server started. Test-only accessor.
func (s *Server) aggregateBuildCount() int64 {
	return s.aggregateBuildN.Load()
}

// promptMemo holds the query-independent structures built from one
// snapshot generation. See Server.promptMemoMu for the caching policy.
type promptMemo struct {
	generation int64
	idx        *aggregate.PromptIndex
	replays    aggregate.ReplaySet
}

// promptData returns the PromptIndex and ReplaySet for the snapshot,
// memoized per generation. The build runs under promptMemoMu: it is
// pure CPU over the immutable snapshot, and sharedAggregateData's
// singleflight already serializes same-query callers, so holding the
// lock during the build is acceptable — it also guarantees concurrent
// different-query callers at the same generation build exactly once
// instead of racing to compute identical structures.
func (s *Server) promptData(snap *Snapshot) (*aggregate.PromptIndex, aggregate.ReplaySet) {
	s.promptMemoMu.Lock()
	defer s.promptMemoMu.Unlock()
	if m := s.promptMemo; m != nil && m.generation == snap.Generation {
		return m.idx, m.replays
	}
	s.promptIndexBuildN.Add(1)
	m := &promptMemo{
		generation: snap.Generation,
		idx:        aggregate.BuildPromptIndex(snap.Turns, snap.Users, snap.Links),
		replays:    s.layout(snap).Replays,
	}
	s.promptMemo = m
	return m.idx, m.replays
}

// promptIndexBuildCount returns the number of PromptIndex+ReplaySet
// builds executed since the server started. Test-only accessor.
func (s *Server) promptIndexBuildCount() int64 {
	return s.promptIndexBuildN.Load()
}

// buildAggregator runs the standard aggregation pipeline against the
// snapshot. Mirrors what cmd/claudit/main.go does for `report --html`,
// minus the file-walking stage (the snapshot already has parsed data).
func (s *Server) buildAggregator(snap *Snapshot, q Query) *aggregate.Aggregator {
	promptIdx, replays := s.promptData(snap)
	return s.aggregateSnapshot(snap, q, promptIdx, replays)
}

// buildPromptFreeAggregator is buildAggregator without per-prompt
// attribution: ByPrompt stays empty, every other figure is the same.
func (s *Server) buildPromptFreeAggregator(snap *Snapshot, q Query) *aggregate.Aggregator {
	return s.aggregateSnapshot(snap, q, nil, s.layout(snap).Replays)
}

func (s *Server) aggregateSnapshot(snap *Snapshot, q Query, promptIdx *aggregate.PromptIndex, replays aggregate.ReplaySet) *aggregate.Aggregator {
	agg := aggregate.New(s.opts.Prices).
		WithFilter(q.Filter).
		WithPeriod(q.Period).
		WithTrendFill(q.TrendFillStart, q.TrendFillEnd).
		WithPromptIndex(promptIdx).
		// Same canonical replay dedup as the Agents view, so the headline
		// per-session figures match it deterministically.
		WithReplaySet(replays)
	for _, t := range snap.Turns {
		agg.AddWithSubagent(t, s.subagentLookup)
	}
	agg.AddToolResults(snap.ToolResults)
	agg.AddCompactBoundaries(snap.CompactBoundaries)
	return agg
}

// handleHealthz is the cheapest possible liveness probe.
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if _, err := io.WriteString(w, "ok\n"); err != nil {
		s.reqLogger(r.Context()).LogAttrs(r.Context(), slog.LevelError, "serve: write healthz response failed",
			slog.Any("err", err),
			slog.String("path", "/_claudit/healthz"))
	}
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// acceptsGzip is the standard Accept-Encoding probe. Tokens are
// comma-separated; we check membership rather than a full parse so
// "gzip;q=0.5" or "gzip, deflate" both work.
func acceptsGzip(r *http.Request) bool {
	enc := r.Header.Get("Accept-Encoding")
	if enc == "" {
		return false
	}
	for _, tok := range strings.Split(enc, ",") {
		// Drop q-values; we only care about the encoding name.
		name := strings.TrimSpace(strings.SplitN(tok, ";", 2)[0])
		if strings.EqualFold(name, "gzip") {
			return true
		}
	}
	return false
}

// gzipBytes compresses b at Level=BestSpeed. We're optimizing for
// CPU+latency, not bandwidth — losing a few % compression is fine
// when the alternative is a noticeable hitch on a render-cache miss.
func gzipBytes(b []byte) []byte {
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	_, _ = zw.Write(b)
	_ = zw.Close()
	return buf.Bytes()
}

// writeCached writes the appropriate Content-Encoding/Length headers
// and the body. Body must already be compressed when gz is true.
// Returns the write error so the caller can log truncated transfers
// (client disconnects mid-response).
func writeCached(w http.ResponseWriter, body []byte, gz bool) error {
	if gz {
		w.Header().Set("Content-Encoding", "gzip")
	}
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
	_, err := w.Write(body)
	return err
}

func (s *Server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

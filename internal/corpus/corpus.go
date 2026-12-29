// Package corpus is the single data-loading layer shared by every
// claudit command. It walks each provider.Source, parses its log files
// into the per-turn surface the aggregator consumes, and hands back an
// immutable Snapshot.
//
// Two access patterns sit on the same internals:
//
//   - One-shot consumers call LoadConcurrent once. It
//     fans parsing out across GOMAXPROCS workers and honors an optional
//     mtime pre-filter so a date-windowed query skips files that can't
//     contain an in-window turn.
//   - Long-lived consumers (serve, watch) use a Cache: an initial
//     concurrent load, then cheap incremental Refreshes that re-parse
//     only files whose (mtime, size) changed. RunPoller drives the
//     refresh on an interval and SubscribeGeneration lets consumers
//     react to corpus changes.
//
// Polling (rather than fsnotify) keeps the dependency set at zero new
// directs and matches the human-timescale consumers (browser refresh,
// watch panel) that don't need sub-second change detection.
package corpus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kurofune/claudit/v2/internal/parse"
	"github.com/kurofune/claudit/v2/internal/provider"
)

// fileEntry is what the cache remembers for one JSONL path: when we
// last parsed it, plus the parsed payload itself. Held by value in the
// cache map; ParseFile produces fresh slices on every call so there's
// no aliasing concern.
type fileEntry struct {
	parse.Result
	mtime time.Time
	size  int64
	// source indexes Cache.sources: the Source that yielded the path.
	source int
}

// Snapshot is an immutable view of the parsed corpus at one moment.
// Handlers read it via an atomic.Pointer so the poller can swap a new
// one in without blocking concurrent readers. Treat it as read-only.
type Snapshot struct {
	Turns       []parse.Turn
	Users       []parse.UserMessage
	Links       []parse.ParentLink
	ToolResults []parse.ToolResult
	// CompactBoundaries are every file's compaction points.
	CompactBoundaries []parse.CompactBoundary
	Generation        int64
	LastUpdate        time.Time
	FileCount         int
	Malformed         int
	// Files stamps every parsed file with the (size, mtime) its parse
	// saw: a file whose stamp is unchanged between two snapshots yielded
	// the same turns, so per-session work over it can be reused.
	Files map[string]FileStamp
	// Spans places each file's records in Turns, Users, Links, ToolResults
	// and CompactBoundaries, so work over a few files reads only theirs.
	// Nil for a snapshot assembled by hand: its readers scan every slice.
	Spans map[string]FileSpans
	// FileErrors holds non-fatal per-file open/parse errors. Populated
	// by LoadConcurrent (the one-shot path surfaces them as a warning);
	// the polled Cache leaves it nil since the daemon tolerates broken
	// files silently and re-reads them next tick.
	FileErrors []error
}

// FileStamp is the (size, mtime) a file had when it was parsed: the
// change signal Refresh re-parses on.
type FileStamp struct {
	Size    int64
	ModTime time.Time
}

// Span is the half-open range [Start, End) of one file's records in one
// of a Snapshot's slices.
type Span struct{ Start, End int }

// FileSpans is where one file's records sit in a Snapshot's slices.
type FileSpans struct {
	Turns, Users, Links, ToolResults, CompactBoundaries Span
}

// AddFile appends one parsed file's records to the snapshot, stamping it
// in Files and placing its records in Spans.
func (s *Snapshot) AddFile(path string, stamp FileStamp, turns []parse.Turn, users []parse.UserMessage, links []parse.ParentLink, results []parse.ToolResult, compacts []parse.CompactBoundary) {
	if s.Files == nil {
		s.Files = map[string]FileStamp{}
	}
	if s.Spans == nil {
		s.Spans = map[string]FileSpans{}
	}
	s.Files[path] = stamp
	var sp FileSpans
	sp.Turns.Start, sp.Users.Start, sp.Links.Start = len(s.Turns), len(s.Users), len(s.Links)
	sp.ToolResults.Start, sp.CompactBoundaries.Start = len(s.ToolResults), len(s.CompactBoundaries)
	s.Turns = append(s.Turns, turns...)
	s.Users = append(s.Users, users...)
	s.Links = append(s.Links, links...)
	s.ToolResults = append(s.ToolResults, results...)
	s.CompactBoundaries = append(s.CompactBoundaries, compacts...)
	sp.Turns.End, sp.Users.End, sp.Links.End = len(s.Turns), len(s.Users), len(s.Links)
	sp.ToolResults.End, sp.CompactBoundaries.End = len(s.ToolResults), len(s.CompactBoundaries)
	s.Spans[path] = sp
}

// Equal reports whether two stamps name the same parse of a file.
func (s FileStamp) Equal(o FileStamp) bool {
	return s.Size == o.Size && s.ModTime.Equal(o.ModTime)
}

// Cache walks its Sources and keeps a parsed in-memory copy current
// via polling. Safe for concurrent reads via Snapshot(); only one
// Refresh() should run at a time (the poller guarantees this).
type Cache struct {
	sources []provider.Source
	// store, when set, keeps parsed logs on disk between runs.
	store *Store

	mu    sync.Mutex // guards files map during Refresh
	files map[string]fileEntry
	// loaded is the start of the window the snapshot covers, zero when that
	// is all time; nil before the first load. Written with mu held.
	loaded atomic.Pointer[time.Time]

	// These describe the load under way, for Progress.
	loading                                      atomic.Bool
	doneFiles, totalFiles, doneBytes, totalBytes atomic.Int64

	snapshot atomic.Pointer[Snapshot]
	// generation increments whenever a Refresh actually changes the
	// corpus (file added/modified/removed). Used so consumers can detect
	// "something changed."
	generation int64

	// subsMu guards subs and nextSubID. Separate from mu so a slow
	// subscriber can never stall a Refresh waiting on the files-map
	// lock — publishSnapshot grabs subsMu only after it has finished
	// mutating files under mu.
	subsMu    sync.Mutex
	subs      map[uint64]chan int64
	nextSubID uint64
}

// New returns an empty cache over sources. Call
// Refresh once synchronously before serving traffic so the first read
// has real data. RunPoller does call Refresh on entry, but it must be
// launched in a goroutine, so the listener can race ahead of the first
// refresh — prime it synchronously when that matters.
func New(sources ...provider.Source) *Cache {
	c := &Cache{
		sources: sources,
		files:   map[string]fileEntry{},
	}
	// Publish an empty snapshot so readers don't hit a nil pointer
	// before the first refresh completes.
	c.snapshot.Store(&Snapshot{LastUpdate: time.Now()})
	return c
}

// UseStore makes c keep parsed logs in store. Call it before the first
// Refresh.
func (c *Cache) UseStore(store *Store) { c.store = store }

// Snapshot returns the most recent published snapshot. Never nil after
// New. Callers must treat the returned struct as read-only.
func (c *Cache) Snapshot() *Snapshot {
	return c.snapshot.Load()
}

// Refresh walks every Source, re-parses files whose (mtime, size) changed
// since the last refresh, drops entries for files that no longer exist,
// and (if anything changed) publishes a new Snapshot with an
// incremented generation. Returns whether anything changed plus any
// file-walk error encountered. It keeps to the window Cover has asked for,
// or takes in every log when Cover was never called.
//
// Parsing of the changed set is fanned out across GOMAXPROCS workers,
// so the cold load (every file "changed") parses concurrently while
// steady-state polls re-parse only the handful of files that moved.
//
// Readers calling Snapshot() never wait on it.
func (c *Cache) Refresh() (changed bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded.Load() == nil {
		return c.refresh(time.Time{})
	}
	return c.refresh(*c.loaded.Load())
}

// mtimeSlack is how much older than its newest turn a log's mtime may be and
// still be found by Cover.
const mtimeSlack = time.Hour

// Cover returns once the Snapshot holds every turn at or after since, loading
// the logs written in that time that it does not hold yet; a zero since asks
// for every log. Later Refreshes keep the widest window asked for. A log is
// loaded whole, and so are the ones it was started from, so a session is
// never missing its beginning. It returns early with ctx's error, leaving the
// load to finish.
func (c *Cache) Cover(ctx context.Context, since time.Time) error {
	if c.Covers(since) {
		return nil
	}
	done := make(chan error, 1)
	go func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.Covers(since) {
			done <- nil
			return
		}
		_, err := c.refresh(since)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Covers reports whether Cover(since) would have nothing to load.
func (c *Cache) Covers(since time.Time) bool {
	from := c.loaded.Load()
	return from != nil && (from.IsZero() || !since.IsZero() && !since.Before(*from))
}

// Progress is how far the load under way has come. Total is 0 when none is.
type Progress struct {
	Files      int64 `json:"files"`
	TotalFiles int64 `json:"total_files"`
	Bytes      int64 `json:"bytes"`
	TotalBytes int64 `json:"total_bytes"`
}

// Progress reports on the load a Cover is waiting for.
func (c *Cache) Progress() Progress {
	if !c.loading.Load() {
		return Progress{}
	}
	return Progress{
		Files: c.doneFiles.Load(), TotalFiles: c.totalFiles.Load(),
		Bytes: c.doneBytes.Load(), TotalBytes: c.totalBytes.Load(),
	}
}

// refresh is Refresh for the logs written since from. Called with mu held.
func (c *Cache) refresh(from time.Time) (changed bool, err error) {
	widening := !c.Covers(from)
	earliest := from
	if !from.IsZero() {
		earliest = from.Add(-mtimeSlack)
	}

	// Pass 1: stat-only walk. Collect the live file set and the subset
	// whose (mtime, size) differs from what we have cached.
	seen := map[string]struct{}{}
	var toParse, older []fileJob
	failed, walkErr := walkSources(c.sources, time.Time{}, func(i int, path string, mod time.Time, size int64) {
		seen[path] = struct{}{}
		job := fileJob{src: c.sources[i], source: i, path: path, size: size, mod: mod}
		old, ok := c.files[path]
		if !ok && mod.Before(earliest) {
			older = append(older, job)
			return
		}
		// (mtime, size) is a good-enough change signal for append-only
		// session logs: any new turn changes both. A pure mtime check
		// can miss writes inside the FS mtime resolution window; size
		// guards against that. The owning Source is part of the key: its
		// parser decides Provider and pricing, so a new owner re-parses.
		if ok && old.mtime.Equal(mod) && old.size == size && old.source == i {
			return
		}
		toParse = append(toParse, job)
	})

	// Pass 2: parse the changed set concurrently and fold the results
	// back into the files map, then the logs those were started from.
	if widening {
		c.doneFiles.Store(0)
		c.doneBytes.Store(0)
		c.totalFiles.Store(0)
		c.totalBytes.Store(0)
		c.loading.Store(true)
		defer c.loading.Store(false)
	}
	parents := newParentFinder(older)
	for len(toParse) > 0 {
		changed = true
		c.expect(toParse)
		var next []fileJob
		for _, pr := range parseFiles(toParse, c.store, c.parsed) {
			// On a parse error we still persist whatever we managed to
			// read plus the new (mtime, size) so we don't re-parse the
			// same broken file on every tick.
			c.files[pr.job.path] = fileEntry{
				Result: pr.Result,
				mtime:  pr.job.mod,
				size:   pr.job.size,
				source: pr.job.source,
			}
			if job, ok := parents.take(pr); ok {
				next = append(next, job)
			}
		}
		toParse = next
	}

	// Drop entries for files that disappeared (session deleted, rotated).
	// A Source whose walk failed may have stopped before yielding files
	// that still exist, so its unseen entries stay until a walk succeeds.
	for path, e := range c.files {
		if _, ok := seen[path]; !ok && !failed[e.source] {
			delete(c.files, path)
			changed = true
		}
	}

	if changed || c.snapshot.Load().FileCount != len(c.files) {
		changed = true
		c.publishSnapshot()
	}
	if widening {
		c.loaded.Store(&from)
	}
	return changed, walkErr
}

// expect adds jobs to the load Progress reports on.
func (c *Cache) expect(jobs []fileJob) {
	c.totalFiles.Add(int64(len(jobs)))
	for _, j := range jobs {
		c.totalBytes.Add(j.size)
	}
}

func (c *Cache) parsed(j fileJob) {
	c.doneFiles.Add(1)
	c.doneBytes.Add(j.size)
}

// parentFinder finds, among logs too old to be loaded for their own sake,
// the ones loaded logs were started from.
type parentFinder struct {
	older []fileJob
	byID  map[parentKey]fileJob
}

type parentKey struct {
	source int
	id     string
}

func newParentFinder(older []fileJob) *parentFinder { return &parentFinder{older: older} }

// take returns the log pr's was started from, once.
func (f *parentFinder) take(pr parseResult) (fileJob, bool) {
	src, ok := pr.job.src.(provider.Threaded)
	if !ok || len(f.older) == 0 {
		return fileJob{}, false
	}
	id := src.ParentLogID(pr.job.path, pr.Result)
	if id == "" {
		return fileJob{}, false
	}
	if f.byID == nil {
		f.byID = make(map[parentKey]fileJob, len(f.older))
		for _, j := range f.older {
			if t, ok := j.src.(provider.Threaded); ok {
				if id := t.LogID(j.path); id != "" {
					f.byID[parentKey{j.source, id}] = j
				}
			}
		}
	}
	key := parentKey{pr.job.source, id}
	job, ok := f.byID[key]
	delete(f.byID, key)
	return job, ok
}

// publishSnapshot concatenates every cached fileEntry into fresh slices
// and atomically swaps in a new Snapshot. Called with mu held.
func (c *Cache) publishSnapshot() {
	var totalTurns, totalUsers, totalLinks, totalResults, malformed int
	for _, e := range c.files {
		totalTurns += len(e.Turns)
		totalUsers += len(e.UserMessages)
		totalLinks += len(e.ParentLinks)
		totalResults += len(e.ToolResults)
		malformed += e.Malformed
	}
	snap := &Snapshot{
		Turns:       make([]parse.Turn, 0, totalTurns),
		Users:       make([]parse.UserMessage, 0, totalUsers),
		Links:       make([]parse.ParentLink, 0, totalLinks),
		ToolResults: make([]parse.ToolResult, 0, totalResults),
		Generation:  atomic.AddInt64(&c.generation, 1),
		LastUpdate:  time.Now(),
		FileCount:   len(c.files),
		Malformed:   malformed,
		Files:       make(map[string]FileStamp, len(c.files)),
		Spans:       make(map[string]FileSpans, len(c.files)),
	}
	// In path order: records tied on time resolve by their place, and a
	// restart must not change what a page says.
	for _, path := range slices.Sorted(maps.Keys(c.files)) {
		e := c.files[path]
		snap.AddFile(path, FileStamp{Size: e.size, ModTime: e.mtime}, e.Turns, e.UserMessages, e.ParentLinks, e.ToolResults, e.CompactBoundaries)
		// The entry reads its records out of the snapshot from here on, so
		// they are held once.
		sp := snap.Spans[path]
		e.Turns = snap.Turns[sp.Turns.Start:sp.Turns.End:sp.Turns.End]
		e.UserMessages = snap.Users[sp.Users.Start:sp.Users.End:sp.Users.End]
		e.ParentLinks = snap.Links[sp.Links.Start:sp.Links.End:sp.Links.End]
		e.ToolResults = snap.ToolResults[sp.ToolResults.Start:sp.ToolResults.End:sp.ToolResults.End]
		c.files[path] = e
	}
	c.snapshot.Store(snap)
	c.notifySubscribers(snap.Generation)
}

// SubscribeGeneration registers a buffered channel that receives every
// new snapshot generation published by publishSnapshot, plus an
// unsubscribe func the caller MUST invoke (typically via defer). The
// channel is closed on unsubscribe; callers should not close it.
//
// Pressure-release contract: notifySubscribers does a non-blocking
// send. A subscriber that falls behind coalesces to the most recent
// generation rather than blocking the publisher. Buffer size 1 — the
// only thing a subscriber cares about is "is there a generation newer
// than the one I last rendered?"
func (c *Cache) SubscribeGeneration() (<-chan int64, func()) {
	c.subsMu.Lock()
	if c.subs == nil {
		c.subs = map[uint64]chan int64{}
	}
	id := c.nextSubID
	c.nextSubID++
	ch := make(chan int64, 1)
	c.subs[id] = ch
	c.subsMu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			c.subsMu.Lock()
			if _, ok := c.subs[id]; ok {
				delete(c.subs, id)
				close(ch)
			}
			c.subsMu.Unlock()
		})
	}
	return ch, unsub
}

// notifySubscribers fans the new generation out to every registered
// subscriber. Non-blocking: a full channel triggers a drain-then-resend
// so the latest generation always lands in the buffer once the consumer
// next reads. publishSnapshot holds c.mu when this is called; using a
// separate subsMu keeps the contention surfaces disjoint.
func (c *Cache) notifySubscribers(gen int64) {
	c.subsMu.Lock()
	defer c.subsMu.Unlock()
	for _, ch := range c.subs {
		select {
		case ch <- gen:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- gen:
			default:
			}
		}
	}
}

// RunPoller refreshes the cache once immediately, then every interval
// until ctx is done. Errors are reported via onErr (if non-nil) but do
// not stop the loop — a transient walk error shouldn't take the
// consumer offline. Returns when ctx is canceled.
func (c *Cache) RunPoller(ctx context.Context, interval time.Duration, onErr func(error)) {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	if _, err := c.Refresh(); err != nil && onErr != nil {
		onErr(err)
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := c.Refresh(); err != nil && onErr != nil {
				onErr(err)
			}
		}
	}
}

// LoadConcurrent walks every Source once and parses each file concurrently,
// returning an immutable Snapshot. When earliest is non-zero, files
// whose mtime predates it are skipped before opening — the mtime
// pre-filter that makes date-windowed report/diff queries cheap.
//
// This is the one-shot entry point; it shares the walk and concurrent
// parse with Cache but keeps no state and never polls.
func LoadConcurrent(sources []provider.Source, earliest time.Time) (*Snapshot, error) {
	// The concurrent parse allocates heavily (every line decodes into
	// short-lived intermediate structs), so the default GC pace fires
	// often and steals cycles from the parse workers — it measurably
	// hurts multicore scaling on a full-corpus load. This is a one-shot
	// batch path (report/diff) that parses everything then exits, so a
	// looser GC target trades a bounded bump in peak heap for a faster
	// load. Scoped to this call and restored on return so the long-lived
	// serve/watch daemons (which use Cache, not LoadConcurrent) keep the
	// default steady-state memory profile.
	defer debug.SetGCPercent(debug.SetGCPercent(200))

	var jobs []fileJob
	stamps := map[string]FileStamp{}
	_, walkErr := walkSources(sources, earliest, func(i int, path string, mod time.Time, size int64) {
		jobs = append(jobs, fileJob{src: sources[i], path: path, size: size, mod: mod})
		stamps[path] = FileStamp{Size: size, ModTime: mod}
	})
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].path < jobs[j].path })

	snap := &Snapshot{LastUpdate: time.Now(), FileCount: len(jobs), Files: stamps, Spans: make(map[string]FileSpans, len(jobs))}
	for _, pr := range parseFiles(jobs, nil, nil) {
		snap.AddFile(pr.job.path, stamps[pr.job.path], pr.Turns, pr.UserMessages, pr.ParentLinks, pr.ToolResults, pr.CompactBoundaries)
		snap.Malformed += pr.Malformed
		if pr.err != nil {
			snap.FileErrors = append(snap.FileErrors, pr.err)
		}
	}
	return snap, nil
}

// parseResult is one file's parsed payload, tagged with its job so the
// Cache can fold it back into the right map slot.
type parseResult struct {
	parse.Result
	job fileJob
	err error
}

// fileJob is one file to parse and the Source whose parser reads it.
type fileJob struct {
	src    provider.Source
	source int // src's place in Cache.sources
	path   string
	size   int64
	mod    time.Time
}

// walkSources walks every Source in order and hands fn each file with
// the index of the Source that owns it. A path an earlier Source already
// yielded is skipped, so overlapping roots never count a file twice.
// Walk errors are joined; one failing Source does not stop the others.
// failed[i] reports whether sources[i]'s walk returned an error, so its
// enumeration may be incomplete.
func walkSources(sources []provider.Source, earliest time.Time, fn func(i int, path string, mod time.Time, size int64)) (failed []bool, err error) {
	owner := map[string]struct{}{}
	failed = make([]bool, len(sources))
	var errs []error
	for i, src := range sources {
		err := src.Walk(earliest, func(path string, mod time.Time, size int64) {
			if _, dup := owner[path]; dup {
				return
			}
			owner[path] = struct{}{}
			fn(i, path, mod, size)
		})
		if err != nil {
			failed[i] = true
			errs = append(errs, fmt.Errorf("%s: %w", src.Name(), err))
		}
	}
	return failed, errors.Join(errs...)
}

// parseFiles fans parsing of jobs out across GOMAXPROCS workers and
// returns one parseResult per job (in arbitrary order). A parse
// error is attached to its result but still carries whatever turns were
// read before the error — a corrupt line shouldn't discard the file. The
// largest go first, so none is left running alone at the end. store and done,
// called as each file finishes, may be nil.
func parseFiles(paths []fileJob, store *Store, done func(fileJob)) []parseResult {
	paths = slices.SortedFunc(slices.Values(paths), func(a, b fileJob) int { return cmp.Compare(b.size, a.size) })
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	if workers > len(paths) {
		workers = len(paths)
	}
	jobs := make(chan fileJob, workers*2)
	results := make(chan parseResult, len(paths))
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				pr := parseOne(job, store)
				if done != nil {
					done(job)
				}
				results <- pr
			}
		}()
	}
	go func() {
		for _, p := range paths {
			jobs <- p
		}
		close(jobs)
	}()
	go func() {
		wg.Wait()
		close(results)
	}()

	out := make([]parseResult, 0, len(paths))
	for r := range results {
		out = append(out, r)
	}
	return out
}

// parseOne parses the job's log, through store unless it is nil.
func parseOne(job fileJob, store *Store) parseResult {
	read := parseWhole
	if store != nil {
		read = store.parse
	}
	r, err := read(job)
	pr := parseResult{Result: r, job: job}
	if err != nil {
		pr.err = fmt.Errorf("parse %s: %w", job.path, err)
	}
	return pr
}

// parseWhole reads the job's log from its start with its Source's parser. The
// close error is surfaced iff parsing succeeded: a parse error tells the
// caller more.
func parseWhole(job fileJob) (parse.Result, error) {
	f, err := os.Open(job.path)
	if err != nil {
		return parse.Result{}, err
	}
	r, err := job.src.ParseFile(f, job.path)
	if cerr := f.Close(); cerr != nil && err == nil {
		err = cerr
	}
	return r, err
}

// HostInfo is a small struct of cache vitals for diagnostic endpoints.
type HostInfo struct {
	Root       string `json:"root"`
	Hostname   string `json:"hostname"`
	GoOS       string `json:"goos"`
	GoArch     string `json:"goarch"`
	GoRuntime  string `json:"go"`
	NumCPU     int    `json:"num_cpu"`
	GOMAXPROCS int    `json:"gomaxprocs"`
}

// HostInfo returns the cache vitals used by serve's /snapshot endpoint.
// Root lists the root of every Source that has one, comma-separated.
func (c *Cache) HostInfo() HostInfo {
	hn, _ := os.Hostname()
	var roots []string
	for _, src := range c.sources {
		if r, ok := src.(interface{ Root() string }); ok {
			roots = append(roots, r.Root())
		}
	}
	return HostInfo{
		Root:       strings.Join(roots, ", "),
		Hostname:   hn,
		GoOS:       runtime.GOOS,
		GoArch:     runtime.GOARCH,
		GoRuntime:  runtime.Version(),
		NumCPU:     runtime.NumCPU(),
		GOMAXPROCS: runtime.GOMAXPROCS(0),
	}
}

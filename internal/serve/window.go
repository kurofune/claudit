package serve

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// windowStart is how far back q's payload reads: the start of its window, or
// of the one before it when withPrev. Zero is all time.
func windowStart(q Query, withPrev bool, now time.Time) time.Time {
	if withPrev {
		if pq, ok := previousWindow(q, now); ok {
			return pq.Filter.Since
		}
	}
	return q.Filter.Since
}

// defaultWindowStart is how far back the page opened without a filter reads.
func (s *Server) defaultWindowStart() time.Time {
	now := s.clock()
	q, err := parseQuery(nil, now)
	if err != nil {
		return time.Time{}
	}
	s.applyDefaults(&q, now)
	return windowStart(q, true, now)
}

// cover waits until the snapshot holds the logs written since since; false
// means the client left or the server is stopping, and there is nobody to
// answer. A log that cannot be read is reported and leaves the rest served.
func (s *Server) cover(w http.ResponseWriter, r *http.Request, since time.Time) bool {
	if s.cache.Covers(since) {
		return true
	}
	// The write timeout runs from the start of the request, and a first load of
	// many logs can outlast it. A writer without deadlines (a test recorder)
	// has none to renew.
	defer func() { _ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(writeTimeout)) }()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		select {
		case <-s.shutdownCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	err := s.cache.Cover(ctx, since)
	if ctx.Err() != nil {
		return false
	}
	if err != nil {
		s.reqLogger(r.Context()).LogAttrs(r.Context(), slog.LevelError, "serve: loading logs failed", slog.Any("err", err))
	}
	return true
}

// coverSession is cover for everything session holds, which may have begun
// before q's window; found is false when no log has it.
func (s *Server) coverSession(w http.ResponseWriter, r *http.Request, q Query, session string) (found, ok bool) {
	if !s.cover(w, r, windowStart(q, false, s.clock())) {
		return false, false
	}
	if !s.layout(s.cache.Snapshot()).Has(session) && !s.cover(w, r, time.Time{}) {
		return false, false
	}
	start, found := s.layout(s.cache.Snapshot()).Start(session)
	if !found {
		return false, true
	}
	return true, s.cover(w, r, start)
}

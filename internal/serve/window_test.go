package serve

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kurofune/claudit/v2/internal/corpus"
	"github.com/kurofune/claudit/v2/internal/parse"
	"github.com/kurofune/claudit/v2/internal/provider"
)

func sessionLog(t *testing.T, dir, session string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	path := filepath.Join(dir, "p", session+".jsonl")
	writeJSONL(t, path, mkAssistantLineWithCWD(session, session+"-1", "", "/p/"+session, "claude-opus-4-7", 100, 10, at))
	if err := chtimes(path, at); err != nil {
		t.Fatal(err)
	}
}

func listedSessions(t *testing.T, srv *Server, query string) map[string]bool {
	t.Helper()
	w := doAPI(t, srv, http.MethodGet, apiPathSessions+query, nil)
	var body sessionIndexBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: %v in %s", query, err, w.Body)
	}
	out := map[string]bool{}
	for _, r := range body.Sessions {
		out[r.SessionID] = true
	}
	return out
}

const day = 24 * time.Hour

// Each request loads the logs its own window needs and no more.
func TestRequests_LoadTheirWindow(t *testing.T) {
	dir := t.TempDir()
	sessionLog(t, dir, "s-new", day)
	sessionLog(t, dir, "s-prev", 10*day)
	sessionLog(t, dir, "s-old", 90*day)
	srv := NewServer(NewCache(dir), Options{Prices: loadPricesForTest(t), DefaultLast: 7 * day})
	held := func(when string, want int) {
		t.Helper()
		if got := srv.cache.Snapshot().FileCount; got != want {
			t.Errorf("%s: %d logs loaded, want %d", when, got, want)
		}
	}

	if got := listedSessions(t, srv, ""); len(got) != 1 || !got["s-new"] {
		t.Errorf("default window lists %v, want s-new", got)
	}
	held("sessions, 7 days", 1)
	doAPI(t, srv, http.MethodGet, apiPathOverview, nil)
	held("overview, which compares with the 7 days before", 2)
	if got := listedSessions(t, srv, "?scope=all"); len(got) != 3 {
		t.Errorf("?scope=all lists %v, want all three", got)
	}
	held("all time", 3)
}

// A link to a session older than the window opens it.
func TestSessionLink_LoadsAnOldSession(t *testing.T) {
	for _, path := range []string{apiPathSessionsStory, apiPathSessionsSummary} {
		dir := t.TempDir()
		sessionLog(t, dir, "s-new", day)
		sessionLog(t, dir, "s-old", 90*day)
		srv := NewServer(NewCache(dir), Options{Prices: loadPricesForTest(t), DefaultLast: 7 * day})
		if w := doAPI(t, srv, http.MethodGet, path+"?session=s-old", nil); w.Code != http.StatusOK {
			t.Errorf("%s of an old session: status %d", path, w.Code)
		}
		if w := doAPI(t, srv, http.MethodGet, path+"?session=nope", nil); w.Code != http.StatusNotFound {
			t.Errorf("%s of an unknown session: status %d, want 404", path, w.Code)
		}
	}
}

type gatedSource struct {
	provider.Source
	gate chan struct{}
}

func (g gatedSource) ParseFile(r io.Reader, path string) (parse.Result, error) {
	<-g.gate
	return g.Source.ParseFile(r, path)
}

// While the first load runs the page is served and its progress reported, and
// a data request outlasts the server's timeouts to answer with the data.
func TestStart_ServesWhileLoading(t *testing.T) {
	dir := t.TempDir()
	sessionLog(t, dir, "s-new", day)
	gate := make(chan struct{})
	cache := corpus.New(gatedSource{provider.NewClaudeCode(dir), gate})
	srv := NewServer(cache, Options{Prices: loadPricesForTest(t), DefaultLast: 7 * day})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.Start(ctx)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := srv.buildHTTPServer()
	hs.ReadTimeout, hs.WriteTimeout = 100*time.Millisecond, 100*time.Millisecond
	go func() { _ = hs.Serve(ln) }()
	defer func() { _ = hs.Close() }()
	base := "http://" + ln.Addr().String()
	// A reused connection would hide a cut response: the client asks again.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	get := func(path string) (int, []byte, error) {
		resp, err := client.Get(base + path)
		if err != nil {
			return 0, nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, b, err
	}

	if code, _, err := get("/"); err != nil || code != http.StatusOK {
		t.Fatalf("page while loading: %d, %v", code, err)
	}
	resp, err := client.Get(base + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	events := bufio.NewScanner(resp.Body)
	nextLoading := func() (p corpus.Progress) {
		t.Helper()
		for events.Scan() {
			if events.Text() != "event: loading" {
				continue
			}
			events.Scan()
			if err := json.Unmarshal([]byte(strings.TrimPrefix(events.Text(), "data: ")), &p); err != nil {
				t.Fatal(err)
			}
			return p
		}
		t.Fatalf("event stream ended: %v", events.Err())
		return p
	}
	if p := nextLoading(); p.TotalFiles != 1 || p.Files != 0 || p.TotalBytes == 0 {
		t.Errorf("loading event = %+v, want none of one file read", p)
	}

	time.AfterFunc(400*time.Millisecond, func() { close(gate) })
	code, b, err := get(apiPathSessions)
	if err != nil || code != http.StatusOK {
		t.Fatalf("sessions asked for while loading: %d, %v", code, err)
	}
	var idx sessionIndexBody
	if err := json.Unmarshal(b, &idx); err != nil || len(idx.Sessions) != 1 {
		t.Errorf("sessions = %s (%v), want s-new", b, err)
	}
	for nextLoading() != (corpus.Progress{}) {
	}
}

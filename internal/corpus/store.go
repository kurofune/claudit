package corpus

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/kurofune/claudit/v2/internal/jsonl"
	"github.com/kurofune/claudit/v2/internal/parse"
	"github.com/kurofune/claudit/v2/internal/provider"
)

const (
	// storeFormat is the version of the entry layout itself.
	storeFormat = "1"
	// tailBytes is how much of what was already read is compared before a
	// grown log is resumed, so a rewritten one is not.
	tailBytes = 4096
	// saveEvery is how many appended bytes a live log may gather before its
	// entry is rewritten: a restart re-reads at most this much of it.
	saveEvery = 32 << 20
	// maxLive bounds the parsers held for logs being written.
	maxLive = 32
)

// Store keeps each log's parse on disk, so a log is read once however often
// claudit starts, and only its new lines are read as it grows. An entry that
// is missing, damaged, or from another parser version costs a full parse,
// never a wrong answer. Entries hold the same prompt and output snippets the
// corpus does, so they are readable by the user alone.
type Store struct {
	dir string

	mu   sync.Mutex
	live map[string]*liveLog
	tick int64
}

// entryHeader opens an entry.
type entryHeader struct {
	Version string
	Path    string
	Size    int64
	ModTime time.Time
	// Offset and Tail place a resumable entry: the start of the first line
	// its parser has not seen, and the bytes before it. Offset is -1 for an
	// entry holding a finished parse.Result.
	Offset int64
	Tail   []byte
}

// liveLog is the parser of a log seen growing.
type liveLog struct {
	parser  parse.LineParser
	header  entryHeader
	unsaved int64
	used    int64
}

// OpenStore returns the Store in dir, creating dir when it is missing.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("parsed-log store: %w", err)
	}
	return &Store{dir: dir, live: map[string]*liveLog{}}, nil
}

// parse is what src parses from the log at job.path.
func (s *Store) parse(job fileJob) (parse.Result, error) {
	src, ok := job.src.(provider.Storable)
	if !ok {
		return parseWhole(job)
	}
	want := entryHeader{Version: storeFormat + "-" + src.Name() + "-" + src.ParserVersion(), Path: job.path, Size: job.size, ModTime: job.mod}
	if a, ok := src.(provider.Appended); ok {
		if p := a.LineParser(job.path); p != nil {
			return s.parseLines(want, p, func() parse.LineParser { return a.LineParser(job.path) })
		}
	}
	var res parse.Result
	if h, ok := s.load(want, &res); ok && h.Offset == -1 && h.unchanged(want) {
		return res, nil
	}
	res, err := parseWhole(job)
	if err == nil {
		want.Offset = -1
		s.save(want, &res)
	}
	return res, err
}

func (h entryHeader) unchanged(want entryHeader) bool {
	return h.Size == want.Size && h.ModTime.Equal(want.ModTime)
}

func (s *Store) parseLines(want entryHeader, p parse.LineParser, fresh func() parse.LineParser) (parse.Result, error) {
	l := s.takeLive(want)
	fromDisk := l == nil
	if fromDisk {
		l = &liveLog{parser: p}
		var ok bool
		if l.header, ok = s.load(want, p); ok && l.header.Offset >= 0 && l.header.unchanged(want) && l.header.Offset == want.Size {
			return p.Result(), nil
		} else if !ok || l.header.Offset < 0 {
			l.parser, l.header = fresh(), entryHeader{}
		}
	}

	f, err := os.Open(want.Path)
	if err != nil {
		return parse.Result{}, err
	}
	defer func() { _ = f.Close() }()
	resumed := l.header.Offset > 0 && (want.Size > l.header.Size || l.header.unchanged(want)) && l.header.follows(f)
	if !resumed {
		l.parser, l.header, l.unsaved = fresh(), entryHeader{}, 0
	}
	start := l.header.Offset
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return parse.Result{}, err
	}

	rd := jsonl.NewReader(f, start)
	rd.Skim = l.parser.Skim
	var last []byte
	for rd.Next() {
		if !rd.Complete() {
			last = slices.Clone(rd.Bytes())
			break
		}
		l.parser.Line(rd.Bytes(), rd.Skimmed())
	}
	if err := rd.Err(); err != nil {
		return l.parser.Result(), err
	}
	l.header = want
	l.header.Offset = rd.Offset()
	l.header.Tail = readTail(f, l.header.Offset)
	l.unsaved += l.header.Offset - start
	if !resumed || l.unsaved >= saveEvery {
		s.save(l.header, l.parser)
		l.unsaved = 0
	}

	if last != nil {
		// An unfinished line counts for now; the parser that carries on must
		// see it whole, so another one reads it.
		p := fresh()
		if err := clone(l.parser, p); err != nil {
			return l.parser.Result(), nil
		}
		p.Line(last, false)
		if resumed {
			s.keepLive(l)
		}
		return p.Result(), nil
	}
	if resumed {
		s.keepLive(l)
	}
	return l.parser.Result(), nil
}

// follows reports whether f still holds, before Offset, the bytes the entry's
// parser read there.
func (h entryHeader) follows(f io.ReaderAt) bool {
	return len(h.Tail) > 0 && bytes.Equal(h.Tail, readTail(f, h.Offset))
}

func readTail(f io.ReaderAt, offset int64) []byte {
	b := make([]byte, min(offset, tailBytes))
	if _, err := f.ReadAt(b, offset-int64(len(b))); err != nil {
		return nil
	}
	return b
}

func clone(from, to parse.LineParser) error {
	var b bytes.Buffer
	if err := gob.NewEncoder(&b).Encode(from); err != nil {
		return err
	}
	return gob.NewDecoder(&b).Decode(to)
}

// takeLive hands over the parser held for want's log, if any.
func (s *Store) takeLive(want entryHeader) *liveLog {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.live[want.Path]
	delete(s.live, want.Path)
	if l == nil || l.header.Version != want.Version {
		return nil
	}
	return l
}

func (s *Store) keepLive(l *liveLog) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tick++
	l.used = s.tick
	s.live[l.header.Path] = l
	if len(s.live) <= maxLive {
		return
	}
	oldest := l
	for _, o := range s.live {
		if o.used < oldest.used {
			oldest = o
		}
	}
	delete(s.live, oldest.header.Path)
}

func (s *Store) entryPath(path string) string {
	sum := sha256.Sum256([]byte(path))
	name := hex.EncodeToString(sum[:16])
	return filepath.Join(s.dir, name[:2], name[2:])
}

// load reads the entry for want's log into body; ok is false when there is
// none this parser version wrote. The entry may be of an earlier state of the
// log.
func (s *Store) load(want entryHeader, body any) (h entryHeader, ok bool) {
	f, err := os.Open(s.entryPath(want.Path))
	if err != nil {
		return h, false
	}
	defer func() { _ = f.Close() }()
	z, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return h, false
	}
	defer z.Close()
	dec := gob.NewDecoder(bufio.NewReaderSize(z, 1<<16))
	if dec.Decode(&h) != nil || h.Version != want.Version || h.Path != want.Path {
		return entryHeader{}, false
	}
	return h, dec.Decode(body) == nil
}

// save writes an entry, replacing any earlier one whole. A failed write costs
// the next start a parse and nothing else.
func (s *Store) save(h entryHeader, body any) {
	path := s.entryPath(h.Path)
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), "tmp-*")
	if err != nil {
		return
	}
	err = writeEntry(f, h, body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
}

func writeEntry(w io.Writer, h entryHeader, body any) error {
	z, err := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return err
	}
	enc := gob.NewEncoder(z)
	if err := enc.Encode(h); err != nil {
		return errors.Join(err, z.Close())
	}
	return errors.Join(enc.Encode(body), z.Close())
}

// Prune removes the entries of logs that no longer exist.
func (s *Store) Prune() {
	_ = filepath.WalkDir(s.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		var h entryHeader
		if readHeader(path, &h) == nil {
			if _, err := os.Stat(h.Path); !errors.Is(err, fs.ErrNotExist) {
				return nil
			}
		}
		if info, err := d.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
			_ = os.Remove(path)
		}
		return nil
	})
}

func readHeader(path string, h *entryHeader) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	z, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
	if err != nil {
		return err
	}
	defer z.Close()
	return gob.NewDecoder(z).Decode(h)
}

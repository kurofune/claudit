// Package jsonl reads session logs whose lines can run to hundreds of
// megabytes: Reader yields lines with no length limit, and Fields, Elems and
// String take a line apart without decoding the values a caller skips.
package jsonl

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

const readerBuffer = 1 << 20

// Reader yields the lines of a log one at a time.
type Reader struct {
	// Skim, when set, sees the first readerBuffer bytes of a line longer than
	// that. Returning true drops the rest of the line unread: Bytes then holds
	// only those first bytes and Skimmed reports true.
	Skim func(head []byte) bool

	br       *bufio.Reader
	long     []byte
	line     []byte
	offset   int64
	complete bool
	skimmed  bool
	err      error
}

// NewReader returns a Reader over r, whose first byte is at offset in the log.
func NewReader(r io.Reader, offset int64) *Reader {
	return &Reader{br: bufio.NewReaderSize(r, readerBuffer), offset: offset}
}

// Next advances to the next line, returning false at the end of the log or on
// a read error.
func (r *Reader) Next() bool {
	r.line, r.skimmed, r.complete = nil, false, false
	if r.err != nil {
		return false
	}
	chunk, err := r.br.ReadSlice('\n')
	n := int64(len(chunk))
	if errors.Is(err, bufio.ErrBufferFull) {
		r.long = append(r.long[:0], chunk...)
		r.skimmed = r.Skim != nil && r.Skim(r.long)
		for errors.Is(err, bufio.ErrBufferFull) {
			chunk, err = r.br.ReadSlice('\n')
			n += int64(len(chunk))
			if !r.skimmed {
				r.long = append(r.long, chunk...)
			}
		}
		chunk = r.long
	}
	if err != nil {
		r.err = err
		if n == 0 || !errors.Is(err, io.EOF) {
			return false
		}
	}
	r.complete = err == nil
	if r.complete {
		r.offset += n
	}
	if !r.skimmed {
		chunk = bytes.TrimSuffix(bytes.TrimSuffix(chunk, []byte("\n")), []byte("\r"))
	}
	r.line = chunk
	return true
}

// Bytes is the current line without its line ending, valid until Next.
func (r *Reader) Bytes() []byte { return r.line }

// Skimmed reports whether Bytes holds only the start of the current line.
func (r *Reader) Skimmed() bool { return r.skimmed }

// Complete reports whether the current line ended in a newline. The last line
// of a log still being written may not.
func (r *Reader) Complete() bool { return r.complete }

// Offset is where the line after the last complete one starts.
func (r *Reader) Offset() int64 { return r.offset }

// Err is the read error that ended the log early, if any.
func (r *Reader) Err() error {
	if errors.Is(r.err, io.EOF) {
		return nil
	}
	return r.err
}

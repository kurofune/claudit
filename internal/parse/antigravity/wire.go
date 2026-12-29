package antigravity

import (
	"encoding/binary"
	"time"
)

// message is one encoded protobuf message, read by field number: Antigravity
// publishes no schema.
type message []byte

// next splits m's first field from the rest. val holds a varint, data a
// length-delimited value; ok is false at the end or where m stops being a
// message.
func (m message) next() (num int, val uint64, data []byte, rest message, ok bool) {
	key, n := binary.Uvarint(m)
	if n <= 0 || key>>3 == 0 {
		return 0, 0, nil, nil, false
	}
	m = m[n:]
	switch key & 7 {
	case 0:
		if val, n = binary.Uvarint(m); n <= 0 {
			return 0, 0, nil, nil, false
		}
	case 1:
		n = 8
	case 5:
		n = 4
	case 2:
		size, k := binary.Uvarint(m)
		if k <= 0 || size > uint64(len(m)-k) {
			return 0, 0, nil, nil, false
		}
		n = k + int(size)
		data = m[k:n]
	default:
		return 0, 0, nil, nil, false
	}
	if n > len(m) {
		return 0, 0, nil, nil, false
	}
	return int(key >> 3), val, data, m[n:], true
}

// each calls fn with every value of the field path names, the messages on the
// way included, until fn returns false.
func (m message) each(fn func(val uint64, data []byte) bool, path ...int) bool {
	for len(m) > 0 {
		num, val, data, rest, ok := m.next()
		if !ok {
			return true
		}
		m = rest
		if num != path[0] {
			continue
		}
		if len(path) == 1 {
			if !fn(val, data) {
				return false
			}
		} else if !message(data).each(fn, path[1:]...) {
			return false
		}
	}
	return true
}

// at is the first message at path, nil when there is none.
func (m message) at(path ...int) (out message) {
	m.each(func(_ uint64, data []byte) bool { out = data; return false }, path...)
	return out
}

func (m message) str(path ...int) string { return string(m.at(path...)) }

// num is the first integer at path; ok is false when there is none.
func (m message) num(path ...int) (out uint64, ok bool) {
	m.each(func(val uint64, _ []byte) bool { out, ok = val, true; return false }, path...)
	return out, ok
}

func (m message) int(path ...int) int {
	n, _ := m.num(path...)
	return int(n)
}

// time is the first of the timestamps at fields that is set.
func (m message) time(fields ...int) time.Time {
	for _, f := range fields {
		if t := m.at(f); t != nil {
			return time.Unix(int64(t.int(1)), int64(t.int(2))).UTC()
		}
	}
	return time.Time{}
}

package jsonl

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"
)

// Fields calls fn with each key of the JSON object obj and its raw value, a
// slice of obj. It stops early, reporting true, when fn returns false. It
// reports false for anything it cannot take apart, an escaped key included;
// the caller then decodes obj with encoding/json. Values are delimited, not
// validated.
func Fields(obj []byte, fn func(key string, val []byte) bool) bool {
	i := space(obj, 0)
	if i >= len(obj) || obj[i] != '{' {
		return false
	}
	i = space(obj, i+1)
	if i < len(obj) && obj[i] == '}' {
		return space(obj, i+1) == len(obj)
	}
	for {
		if i >= len(obj) || obj[i] != '"' {
			return false
		}
		end := skipString(obj, i)
		if end < 0 {
			return false
		}
		key := obj[i+1 : end-1]
		if bytes.IndexByte(key, '\\') >= 0 {
			return false
		}
		i = space(obj, end)
		if i >= len(obj) || obj[i] != ':' {
			return false
		}
		i = space(obj, i+1)
		end = skipValue(obj, i)
		if end < 0 {
			return false
		}
		if !fn(string(key), obj[i:end]) {
			return true
		}
		i = space(obj, end)
		if i >= len(obj) {
			return false
		}
		switch obj[i] {
		case ',':
			i = space(obj, i+1)
		case '}':
			return space(obj, i+1) == len(obj)
		default:
			return false
		}
	}
}

// Elems is Fields for the elements of a JSON array.
func Elems(arr []byte, fn func(val []byte) bool) bool {
	i := space(arr, 0)
	if i >= len(arr) || arr[i] != '[' {
		return false
	}
	i = space(arr, i+1)
	if i < len(arr) && arr[i] == ']' {
		return space(arr, i+1) == len(arr)
	}
	for {
		end := skipValue(arr, i)
		if end < 0 {
			return false
		}
		if !fn(arr[i:end]) {
			return true
		}
		i = space(arr, end)
		if i >= len(arr) {
			return false
		}
		switch arr[i] {
		case ',':
			i = space(arr, i+1)
		case ']':
			return space(arr, i+1) == len(arr)
		default:
			return false
		}
	}
}

// String decodes a raw JSON string; ok is false when raw is not one. null
// decodes to "", as it does into a Go string.
func String(raw []byte) (s string, ok bool) {
	if string(raw) == "null" {
		return "", true
	}
	if len(raw) < 2 || raw[0] != '"' {
		return "", false
	}
	if body := raw[1 : len(raw)-1]; bytes.IndexByte(body, '\\') < 0 && utf8.Valid(body) {
		return string(body), true
	}
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func space(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
		i++
	}
	return i
}

// skipString is the index after the string opening at b[i], or -1.
func skipString(b []byte, i int) int {
	for i++; ; i++ {
		n := bytes.IndexByte(b[i:], '"')
		if n < 0 {
			return -1
		}
		i += n
		slashes := 0
		for b[i-1-slashes] == '\\' {
			slashes++
		}
		if slashes%2 == 0 {
			return i + 1
		}
	}
}

// skipValue is the index after the value starting at b[i], or -1.
func skipValue(b []byte, i int) int {
	if i >= len(b) {
		return -1
	}
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for i < len(b) {
			switch b[i] {
			case '"':
				if i = skipString(b, i); i < 0 {
					return -1
				}
				continue
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return i + 1
				}
			}
			i++
		}
		return -1
	}
	start := i
	for i < len(b) {
		switch b[i] {
		case ',', '}', ']', ' ', '\t', '\r', '\n':
			if i == start {
				return -1
			}
			return i
		case '"', '{', '[', ':':
			return -1
		}
		i++
	}
	return i
}

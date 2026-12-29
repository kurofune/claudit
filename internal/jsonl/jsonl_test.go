package jsonl

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestReader_LongLinesAndOffsets(t *testing.T) {
	long := strings.Repeat("x", 3*readerBuffer)
	skim := "skim" + strings.Repeat("y", 2*readerBuffer)
	in := "a\r\n\n" + long + "\n" + skim + "\nb\ntail"
	rd := NewReader(strings.NewReader(in), 100)
	rd.Skim = func(head []byte) bool { return strings.HasPrefix(string(head), "skim") }
	want := []struct {
		line              string
		skimmed, complete bool
	}{
		{"a", false, true}, {"", false, true}, {long, false, true},
		{skim[:readerBuffer], true, true}, {"b", false, true}, {"tail", false, false},
	}
	for i, w := range want {
		if !rd.Next() {
			t.Fatalf("line %d: Next = false, err %v", i, rd.Err())
		}
		if string(rd.Bytes()) != w.line || rd.Skimmed() != w.skimmed || rd.Complete() != w.complete {
			t.Errorf("line %d = %d bytes, skimmed %v, complete %v; want %d bytes, %v, %v",
				i, len(rd.Bytes()), rd.Skimmed(), rd.Complete(), len(w.line), w.skimmed, w.complete)
		}
	}
	if rd.Next() || rd.Err() != nil {
		t.Errorf("after the last line: Next true or err %v", rd.Err())
	}
	if got, want := rd.Offset(), int64(100+len(in)-len("tail")); got != want {
		t.Errorf("Offset = %d, want %d, the start of the unfinished line", got, want)
	}
}

func FuzzFields(f *testing.F) {
	for _, s := range []string{
		`{}`, ` { "a" : 1 , "b":[1,{"c":"]}"}], "d":"q\"\\" } `, `{"a":"\\\""}`, `{"a":null,"a":true}`,
		`{"a":1`, `{"a"}`, `[1]`, `{"a":1}x`, `{"a":"é\n"}`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		var want map[string]json.RawMessage
		if json.Unmarshal([]byte(s), &want) != nil || want == nil {
			return
		}
		got := map[string]json.RawMessage{}
		if !Fields([]byte(s), func(k string, v []byte) bool { got[k] = v; return true }) {
			return
		}
		if strings.ToValidUTF8(s, "") == s && !reflect.DeepEqual(got, want) {
			t.Errorf("Fields(%q) = %q, want %q", s, got, want)
		}
	})
}

func TestString(t *testing.T) {
	for raw, want := range map[string]string{`"a"`: "a", `"a\n\"\u00e9"`: "a\n\"é", `null`: "", `""`: ""} {
		if got, ok := String([]byte(raw)); !ok || got != want {
			t.Errorf("String(%s) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	for _, raw := range []string{`1`, `{}`, `"`, ``} {
		if got, ok := String([]byte(raw)); ok {
			t.Errorf("String(%s) = %q, want not a string", raw, got)
		}
	}
}

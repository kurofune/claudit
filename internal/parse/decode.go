package parse

import (
	"encoding/json"

	"github.com/kurofune/claudit/v2/internal/jsonl"
)

// The decoders here read the same schema json.Unmarshal does, one pass over
// the bytes and only the fields kept: a line's tool output can run to
// megabytes, and encoding/json scans it again at every level it is nested.
// Anything jsonl cannot take apart goes to json.Unmarshal.

func decodeLine(line []byte) (rawLine, error) {
	var raw rawLine
	good := true
	str := func(dst *string, val []byte) {
		s, ok := jsonl.String(val)
		*dst, good = s, good && ok
	}
	boolean := func(dst *bool, val []byte) {
		*dst = string(val) == "true"
		good = good && (*dst || string(val) == "false" || string(val) == "null")
	}
	ok := jsonl.Fields(line, func(key string, val []byte) bool {
		switch key {
		case "type":
			str(&raw.Type, val)
		case "sessionId":
			str(&raw.SessionID, val)
		case "uuid":
			str(&raw.UUID, val)
		case "parentUuid":
			str(&raw.ParentUUID, val)
		case "isSidechain":
			boolean(&raw.Sidechain, val)
		case "timestamp":
			str(&raw.Timestamp, val)
		case "cwd":
			str(&raw.CWD, val)
		case "entrypoint":
			str(&raw.Entrypoint, val)
		case "message":
			raw.Message = val
		case "isMeta":
			boolean(&raw.IsMeta, val)
		case "isCompactSummary":
			boolean(&raw.IsCompactSummary, val)
		case "toolUseResult":
			raw.ToolUseResult = val
		}
		return good
	})
	if ok && good {
		return raw, nil
	}
	raw = rawLine{}
	err := json.Unmarshal(line, &raw)
	return raw, err
}

func decodeMessage(b []byte) (rawMessage, error) {
	var msg rawMessage
	good := true
	str := func(dst *string, val []byte) {
		s, ok := jsonl.String(val)
		*dst, good = s, good && ok
	}
	ok := jsonl.Fields(b, func(key string, val []byte) bool {
		switch key {
		case "id":
			str(&msg.ID, val)
		case "model":
			str(&msg.Model, val)
		case "role":
			str(&msg.Role, val)
		case "content":
			msg.Content = val
		case "usage":
			good = good && json.Unmarshal(val, &msg.Usage) == nil
		}
		return good
	})
	if ok && good {
		return msg, nil
	}
	msg = rawMessage{}
	err := json.Unmarshal(b, &msg)
	return msg, err
}

// decodeTextBlocks decodes a content array's {type, text} blocks. A block of
// another type keeps only its type.
func decodeTextBlocks(content []byte) ([]rawUserContentEntry, error) {
	var out []rawUserContentEntry
	good := true
	ok := jsonl.Elems(content, func(elem []byte) bool {
		var e rawUserContentEntry
		good = jsonl.Fields(elem, func(key string, val []byte) bool {
			ok := true
			switch key {
			case "type":
				e.Type, ok = jsonl.String(val)
			case "text":
				e.Text, ok = jsonl.String(val)
			}
			good = ok
			return ok
		}) && good
		out = append(out, e)
		return good
	})
	if ok && good {
		return out, nil
	}
	out = nil
	err := json.Unmarshal(content, &out)
	return out, err
}

func decodeToolResults(content []byte) ([]rawToolResultEntry, error) {
	var out []rawToolResultEntry
	good := true
	ok := jsonl.Elems(content, func(elem []byte) bool {
		var e rawToolResultEntry
		good = jsonl.Fields(elem, func(key string, val []byte) bool {
			ok := true
			switch key {
			case "type":
				e.Type, ok = jsonl.String(val)
			case "tool_use_id":
				e.ToolUseID, ok = jsonl.String(val)
			case "is_error":
				e.IsError = string(val) == "true"
				ok = e.IsError || string(val) == "false" || string(val) == "null"
			case "content":
				e.Content = val
			}
			good = ok
			return ok
		}) && good
		out = append(out, e)
		return good
	})
	if ok && good {
		return out, nil
	}
	out = nil
	err := json.Unmarshal(content, &out)
	return out, err
}

func decodeToolUseResult(raw []byte) (rawToolUseResult, error) {
	var r rawToolUseResult
	var err error
	ok := jsonl.Fields(raw, func(key string, val []byte) bool {
		switch key {
		case "structuredPatch":
			err = json.Unmarshal(val, &r.StructuredPatch)
		case "matches":
			err = json.Unmarshal(val, &r.Matches)
		case "results":
			err = json.Unmarshal(val, &r.Results)
		}
		return err == nil
	})
	if ok {
		return r, err
	}
	r = rawToolUseResult{}
	err = json.Unmarshal(raw, &r)
	return r, err
}

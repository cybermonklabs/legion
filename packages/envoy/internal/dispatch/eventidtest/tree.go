package eventidtest

import (
	"encoding/json"
	"strings"
)

// treeValue is a JSON value of a parse tree with the values that it holds. names has the name of each in an object, and is
// nil in an array.
type treeValue struct {
	raw    json.RawMessage
	names  []string
	values []treeValue
}

// readTree reads raw, which is valid JSON, in one pass: decoding it again at each of its levels takes most of a walk's time
// under the race detector.
func readTree(raw json.RawMessage) treeValue {
	reader := treeReader{raw: raw, text: string(raw)}
	if reader.skipSpace(); reader.at == len(raw) {
		return treeValue{}
	}
	return reader.value()
}

type treeReader struct {
	raw  json.RawMessage
	text string
	at   int
}

func (r *treeReader) skipSpace() {
	for r.at < len(r.text) && strings.IndexByte(" \t\r\n", r.text[r.at]) >= 0 {
		r.at++
	}
}

func (r *treeReader) value() treeValue {
	start := r.at
	var value treeValue
	switch r.text[start] {
	case '{':
		value.names = []string{}
		r.members('}', func() {
			name := r.at
			r.skipString()
			value.names = append(value.names, rawString(r.raw[name:r.at]))
			r.skipSpace()
			r.at++
			r.skipSpace()
			value.values = append(value.values, r.value())
		})
	case '[':
		r.members(']', func() { value.values = append(value.values, r.value()) })
	case '"':
		r.skipString()
	default:
		for r.at < len(r.text) && strings.IndexByte(",]} \t\r\n", r.text[r.at]) < 0 {
			r.at++
		}
	}
	value.raw = r.raw[start:r.at]
	return value
}

func (r *treeReader) members(end byte, read func()) {
	for r.at++; ; {
		switch r.skipSpace(); r.text[r.at] {
		case end:
			r.at++
			return
		case ',':
			r.at++
		default:
			read()
		}
	}
}

func (r *treeReader) skipString() {
	for r.at++; r.text[r.at] != '"'; r.at++ {
		if r.text[r.at] == '\\' {
			r.at++
		}
	}
	r.at++
}

package nuljson

import (
	"bytes"
	"cmp"
	"encoding/json"
	"strconv"
	"strings"
)

var nulEscape, replacementEscape = []byte(`\u0000`), []byte(`\ufffd`)

// WithoutNul rewrites each NUL escape of encoded, a JSON text, as U+FFFD, in a member's name or a
// value, in place, and returns encoded. The escape is valid JSON and the one form of U+0000 that Go's
// encoder writes, and PostgreSQL's jsonb refuses it ("unsupported Unicode escape sequence", SQLSTATE
// 22P05). A backslash in valid JSON only ever starts an escape inside a string, so stepping over
// each escape whole tells the NUL escape from an escaped backslash followed by `u0000`, which is six
// characters of text and no NUL.
func WithoutNul(encoded []byte) []byte {
	if !bytes.Contains(encoded, nulEscape) {
		return encoded
	}
	for index := 0; index < len(encoded); index++ {
		if encoded[index] != '\\' {
			continue
		}
		if bytes.HasPrefix(encoded[index:], nulEscape) {
			copy(encoded[index:], replacementEscape)
			index += len(nulEscape) - 1
			continue
		}
		index++
	}
	return encoded
}

func NulEscaped(name string) string {
	return strings.ReplaceAll(name, "\x00", `\u0000`)
}

func NulInJSON(prefix string, data []byte) (place, value string, found bool) {
	if !bytes.Contains(data, nulEscape) {
		return "", "", false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var open []jsonFrame
	for {
		token, err := decoder.Token()
		if err != nil {
			return "", "", false
		}
		if token == json.Delim('}') || token == json.Delim(']') {
			open = open[:len(open)-1]
			if len(open) == 0 {
				return "", "", false
			}
			continue
		}
		if len(open) > 0 {
			frame := &open[len(open)-1]
			switch frame.next {
			case nextElement:
				frame.elements++
			case nextName:
				frame.member, _ = token.(string)
				frame.next = nextValue
				if strings.IndexByte(frame.member, 0) >= 0 {
					return jsonPlace(prefix, open), frame.member, true
				}
				continue
			case nextValue:
				frame.next = nextName
			}
		}
		switch token := token.(type) {
		case json.Delim:
			frame := jsonFrame{next: nextElement}
			if token == '{' {
				frame.next = nextName
			}
			open = append(open, frame)
		case string:
			if strings.IndexByte(token, 0) >= 0 {
				return cmp.Or(jsonPlace(prefix, open), "body"), token, true
			}
		}
		if len(open) == 0 {
			return "", "", false
		}
	}
}

func jsonPlace(prefix string, open []jsonFrame) string {
	var place strings.Builder
	place.WriteString(prefix)
	for _, frame := range open {
		if frame.next == nextElement {
			place.WriteString("[" + strconv.Itoa(frame.elements-1) + "]")
			continue
		}
		if place.Len() > 0 {
			place.WriteByte('.')
		}
		place.WriteString(NulEscaped(frame.member))
	}
	return place.String()
}

type jsonFrame struct {
	next     jsonNext
	elements int
	member   string
}

type jsonNext int

const (
	nextElement jsonNext = iota
	nextName
	nextValue
)

package nuljson

import (
	"bytes"
	"cmp"
	"encoding/json"
	"strconv"
	"strings"
)

var nulEscape = []byte(`\u0000`)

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

package nuljson

import (
	"bytes"
	"encoding/json"
	"fmt"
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
		at := prefix
		if len(open) > 0 {
			frame := &open[len(open)-1]
			switch frame.next {
			case nextElement:
				at = fmt.Sprintf("%s[%d]", frame.path, frame.elements)
				frame.elements++
			case nextName:
				name, _ := token.(string)
				frame.member, frame.next = NulEscaped(name), nextValue
				if frame.path != "" {
					frame.member = frame.path + "." + frame.member
				}
				if strings.IndexByte(name, 0) >= 0 {
					return frame.member, name, true
				}
				continue
			case nextValue:
				at, frame.next = frame.member, nextName
			}
		}
		switch token := token.(type) {
		case json.Delim:
			frame := jsonFrame{path: at, next: nextElement}
			if token == '{' {
				frame.next = nextName
			}
			open = append(open, frame)
		case string:
			if strings.IndexByte(token, 0) >= 0 {
				if at == "" {
					at = "body"
				}
				return at, token, true
			}
		}
		if len(open) == 0 {
			return "", "", false
		}
	}
}

type jsonFrame struct {
	path     string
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

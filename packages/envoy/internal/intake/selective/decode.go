package selective

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
)

type mode uint8

const (
	object mode = iota
	scalar
	complete
	present
	array
	lengthOnly
	slackTree
	slackFiles
	workflowNumbers
	ciNumbers
)

type node struct {
	mode    mode
	fields  map[string]member
	element *node
}

type member struct {
	name string // Canonical table key; never retain or copy a webhook key.
	node *node
}

var scalarNode = &node{mode: scalar}
var completeNode = &node{mode: complete}
var presentNode = &node{mode: present}
var lengthNode = &node{mode: lengthOnly}
var treeNode = &node{mode: slackTree}
var filesNode = &node{mode: slackFiles}
var workflowNumbersNode = &node{mode: workflowNumbers}
var ciNumbersNode = &node{mode: ciNumbers}

// Decode applies the processor's route/event read set after the unconditional
// malformed-input gate. Workflow PR arrays become their complete joined number
// string. Check-run/suite PR arrays retain routing emptiness and the first valid
// number only: observation consumers must also use PullRequestArray and
// VisitPullRequestNumbers on the original body to visit every PR.
// The independent typed CI projection still reads the original bytes.
func Decode(body []byte, route, event string) (map[string]any, error) {
	if err := Scan(body); err != nil {
		return nil, err
	}
	s := scanner{body: body}
	s.space()
	if route == "slack" && body[s.pos] != '{' {
		return nil, errors.New("selective: Slack body must be a JSON object")
	}
	if body[s.pos] == 'n' {
		return nil, nil
	}
	table := githubTables[event]
	if table == nil {
		table = githubBase
	}
	if route == "slack" {
		table = slackTable
	}
	value, _ := decode(&s, table)
	return value.(map[string]any), nil
}

// skipKnown traverses already validated JSON without constructing any token or
// checking numbers again. Strings are still skipped atomically so escaped
// quotes and braces inside them cannot affect the container depth.
func skipKnown(s *scanner) {
	s.space()
	switch s.body[s.pos] {
	case '"':
		s.stringEnd()
	case '{', '[':
		depth := 0
		for {
			switch s.body[s.pos] {
			case '"':
				s.stringEnd()
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					s.pos++
					return
				}
			}
			s.pos++
		}
	default:
		for s.pos < len(s.body) {
			switch s.body[s.pos] {
			case ',', ']', '}', ' ', '\n', '\r', '\t':
				return
			}
			s.pos++
		}
	}
}

func decodedString(raw []byte) string {
	inner := raw[1 : len(raw)-1]
	if !bytes.ContainsAny(inner, "\\") {
		// Unmarshal is still needed for invalid UTF-8, which it replaces bytewise.
		ascii := true
		for _, c := range inner {
			if c >= 0x80 {
				ascii = false
				break
			}
		}
		if ascii {
			return string(inner)
		}
	}
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func decode(s *scanner, n *node) (any, bool) {
	s.space()
	if n == nil {
		skipKnown(s)
		return nil, false
	}
	c := s.body[s.pos]
	switch n.mode {
	case complete:
		return decodeIterative(s, false), true
	case present:
		skipKnown(s)
		if c == 'n' {
			return nil, true
		}
		return true, true // This path is read only as != nil, never for its type.
	case scalar:
		if c == '{' || c == '[' {
			skipKnown(s)
			return nil, false
		}
		start := s.pos
		skipKnown(s)
		raw := s.body[start:s.pos]
		switch c {
		case '"':
			return decodedString(raw), true
		case 'n':
			return nil, true
		case 't':
			return true, true
		case 'f':
			return false, true
		default:
			value, _ := strconv.ParseFloat(string(raw), 64)
			return value, true
		}
	case object:
		if c != '{' {
			skipKnown(s)
			return nil, false
		}
		return decodeObject(s, n), true
	case array, lengthOnly, slackFiles:
		if c != '[' {
			skipKnown(s)
			return nil, false
		}
		return decodeArray(s, n), true
	case workflowNumbers, ciNumbers:
		if c != '[' {
			skipKnown(s)
			return nil, false
		}
		return compactPullRequests(s, n.mode), true
	case slackTree:
		if c != '{' && c != '[' {
			skipKnown(s)
			return nil, false
		}
		return decodeIterative(s, true), true
	}
	panic("selective: invalid table")
}

func decodeObject(s *scanner, n *node) map[string]any {
	out := make(map[string]any)
	s.pos++
	s.space()
	for s.body[s.pos] != '}' {
		start := s.pos
		s.stringEnd()
		raw := s.body[start:s.pos]
		keyBytes := raw[1 : len(raw)-1]
		var key string
		if bytes.ContainsRune(keyBytes, '\\') {
			key = decodedString(raw)
		}
		s.space()
		s.pos++
		s.space()
		var child *node
		if n.mode == slackTree {
			child = treeNode
			if s.body[s.pos] == '"' && displayKey(keyBytes, key) {
				child = scalarNode
			}
		} else {
			var field member
			if key != "" {
				field = n.fields[key]
			} else {
				field = n.fields[string(keyBytes)]
			}
			key, child = field.name, field.node
		}
		value, keep := decode(s, child)
		if keep {
			if key == "" {
				key = decodedString(raw)
			}
			out[key] = value
		} else if len(out) > 0 {
			// A discarded last duplicate must erase an earlier retained container.
			if key != "" {
				delete(out, key)
			} else {
				delete(out, string(keyBytes))
			}
		}
		s.space()
		if s.body[s.pos] == '}' {
			break
		}
		s.pos++
		s.space()
	}
	s.pos++
	return out
}

func displayKey(raw []byte, key string) bool {
	if key == "" {
		key = string(raw)
	}
	switch key {
	case "pretext", "author_name", "author_subname", "title", "text", "alt_text", "value", "footer", "type", "fallback":
		return true
	}
	return false
}

var fileFirst = table("name", "filetype", "title")
var fileNext = table("name", "filetype")

func decodeArray(s *scanner, n *node) []any {
	// Count validated element spans first. One exact slice avoids geometric
	// growth copies, particularly for multi-million-element required arrays.
	s.pos++
	s.space()
	first := s.pos
	count := 0
	for s.body[s.pos] != ']' {
		skipKnown(s)
		count++
		s.space()
		if s.body[s.pos] == ']' {
			break
		}
		s.pos++
		s.space()
	}
	out := make([]any, count)
	if n.mode == lengthOnly {
		s.pos++
		return out
	}
	s.pos = first
	count, maps := 0, 0
	for s.body[s.pos] != ']' {
		child := n.element
		switch n.mode {
		case slackFiles:
			child = nil
			if s.body[s.pos] == '{' && maps < 10 {
				child = fileNext
				if count == 0 {
					child = fileFirst
				}
				maps++
			}
		}
		value, _ := decode(s, child)
		out[count] = value
		count++
		s.space()
		if s.body[s.pos] == ']' {
			break
		}
		s.pos++
		s.space()
	}
	s.pos++
	return out
}

// decodeIterative decodes either a complete JSON subtree (treeOnly=false) or a Slack display tree
// (treeOnly=true) using an explicit heap stack so 10,000-deep inputs never grow goroutine stacks.
func decodeIterative(s *scanner, treeOnly bool) any {
	type frame struct {
		isObj bool
		obj   map[string]any
		arr   []any
		key   string
	}
	var stack []frame
	pushValue := func(val any, keep bool) (done any, finished bool) {
		for len(stack) > 0 {
			top := &stack[len(stack)-1]
			if top.isObj {
				if keep {
					top.obj[top.key] = val
				} else if len(top.obj) > 0 {
					delete(top.obj, top.key)
				}
				s.space()
				if s.body[s.pos] == '}' {
					s.pos++
					val = top.obj
					keep = true
					stack = stack[:len(stack)-1]
					continue
				}
				s.pos++ // ','
				return nil, false
			}
			top.arr = append(top.arr, val)
			s.space()
			if s.body[s.pos] == ']' {
				s.pos++
				val = top.arr
				keep = true
				stack = stack[:len(stack)-1]
				continue
			}
			s.pos++ // ','
			return nil, false
		}
		return val, true
	}

	for {
		// If the top frame is an object, read its next member key before decoding its value.
		if len(stack) > 0 && stack[len(stack)-1].isObj {
			top := &stack[len(stack)-1]
			s.space()
			start := s.pos
			s.stringEnd()
			top.key = decodedString(s.body[start:s.pos])
			s.space()
			s.pos++ // ':'
		}
		s.space()
		c := s.body[s.pos]
		switch c {
		case '{':
			s.pos++
			s.space()
			if s.body[s.pos] == '}' {
				s.pos++
				if done, ok := pushValue(make(map[string]any), true); ok {
					return done
				}
				continue
			}
			stack = append(stack, frame{isObj: true, obj: make(map[string]any)})
		case '[':
			s.pos++
			s.space()
			if s.body[s.pos] == ']' {
				s.pos++
				if done, ok := pushValue(make([]any, 0), true); ok {
					return done
				}
				continue
			}
			stack = append(stack, frame{isObj: false, arr: make([]any, 0)})
		default:
			start := s.pos
			skipKnown(s)
			raw := s.body[start:s.pos]
			if treeOnly {
				keep := false
				var val any
				if len(stack) > 0 && stack[len(stack)-1].isObj && c == '"' && displayKey(nil, stack[len(stack)-1].key) {
					val = decodedString(raw)
					keep = true
				}
				if done, ok := pushValue(val, keep); ok {
					return done
				}
				continue
			}
			var val any
			switch c {
			case '"':
				val = decodedString(raw)
			case 'n':
				val = nil
			case 't':
				val = true
			case 'f':
				val = false
			default:
				val, _ = strconv.ParseFloat(string(raw), 64)
			}
			if done, ok := pushValue(val, true); ok {
				return done
			}
		}
	}
}

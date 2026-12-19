package cilane

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// A member span borrows the caller's body; it never owns a RawMessage copy. Only
// the fixed roster is retained. In particular labels has no per-element storage.
// Its elements are checked as the scanner encounters them, then copied directly
// to the final output by the compact writer, without decoding a second array.
type retainedObject struct {
	state   byte
	members [13][]byte
}

type retainedMembers struct {
	action     []byte
	repository retainedObject
	selected   retainedObject
	app        retainedObject
	badLabel   int
}

type member struct {
	source, wire string
	format       byte
}

var repositoryMembers = []member{{"id", "", 'i'}, {"full_name", "", 's'}}
var jobMembers = []member{
	{"id", "job_id", 'i'}, {"run_id", "run_id", 'n'}, {"run_attempt", "run_attempt", 'n'},
	{"check_run_url", "check_run_url", 's'}, {"status", "status", 's'}, {"conclusion", "conclusion", 's'},
	{"created_at", "created_at", 's'}, {"started_at", "started_at", 's'}, {"completed_at", "completed_at", 's'},
	{"runner_id", "runner_id", 'n'}, {"runner_name", "runner_name", 's'},
	{"runner_group_name", "runner_group_name", 's'}, {"labels", "labels", 'l'},
}
var runMembers = []member{
	{"id", "run_id", 'i'}, {"run_attempt", "run_attempt", 'n'}, {"path", "path", 's'},
	{"event", "event", 's'}, {"status", "status", 's'}, {"conclusion", "conclusion", 's'},
	{"run_started_at", "run_started_at", 's'}, {"updated_at", "updated_at", 's'},
}
var checkMembers = []member{
	{"id", "check_run_id", 'i'}, {"status", "status", 's'}, {"completed_at", "completed_at", 's'}, {"app", "app", 'o'},
}
var appMembers = []member{{"id", "id", 'n'}}

const (
	ignoredObject = iota
	bodyObject
	repositoryObject
	selectedObject
	appObject
	labelsArray
)

type memberScanner struct {
	body   []byte
	at     int
	kind   string
	roster []member
	out    retainedMembers
}

func scanMembers(kind string, body []byte, roster []member) (retainedMembers, error) {
	s := memberScanner{body: body, kind: kind, roster: roster}
	s.space()
	var root byte
	if s.at < len(body) {
		root = body[s.at]
	}
	ok := s.value(bodyObject, 0)
	s.space()
	if !ok || s.at != len(body) || root != '{' && root != 'n' {
		// The standard decoder owns the exact syntax/type diagnostics. This cold
		// path copies no source objects, including for a valid non-object root.
		type sourceBody struct{}
		var discard sourceBody
		if err := json.Unmarshal(body, &discard); err != nil {
			return retainedMembers{}, err
		}
	}
	return s.out, nil
}

func (s *memberScanner) space() {
	for s.at < len(s.body) {
		switch s.body[s.at] {
		case ' ', '\t', '\r', '\n':
			s.at++
		default:
			return
		}
	}
}

func (s *memberScanner) value(role, depth int) bool {
	s.space()
	if s.at == len(s.body) {
		return false
	}
	c := s.body[s.at]
	switch role {
	case repositoryObject:
		s.out.repository = retainedObject{state: c}
	case selectedObject:
		s.out.selected = retainedObject{state: c}
		s.out.app = retainedObject{}
		s.out.badLabel = -1
	case appObject:
		s.out.app = retainedObject{state: c}
	case labelsArray:
		s.out.badLabel = -1
	}
	switch c {
	case '{':
		if depth == 10000 {
			return false
		}
		s.at++
		s.space()
		if s.take('}') {
			return true
		}
		for {
			start := s.at
			if !s.string() {
				return false
			}
			key := s.body[start:s.at]
			s.space()
			if !s.take(':') {
				return false
			}
			s.space()
			index, child := s.member(role, key)
			start = s.at
			if !s.value(child, depth+1) {
				return false
			}
			if index >= 0 {
				raw := s.body[start:s.at]
				switch role {
				case bodyObject:
					if index == 0 {
						s.out.action = raw
					}
				case repositoryObject:
					s.out.repository.members[index] = raw
				case selectedObject:
					// app keeps only its state and its retained id, never its whole value.
					if child == appObject {
						raw = raw[:1]
					}
					s.out.selected.members[index] = raw
				case appObject:
					s.out.app.members[index] = raw
				}
			}
			s.space()
			if s.take('}') {
				return true
			}
			if !s.take(',') {
				return false
			}
			s.space()
		}
	case '[':
		if depth == 10000 {
			return false
		}
		s.at++
		s.space()
		if s.take(']') {
			return true
		}
		for index := 0; ; index++ {
			s.space()
			if s.at == len(s.body) {
				return false
			}
			if role == labelsArray && s.out.badLabel < 0 && s.body[s.at] != '"' && s.body[s.at] != 'n' {
				s.out.badLabel = index
			}
			if !s.value(ignoredObject, depth+1) {
				return false
			}
			s.space()
			if s.take(']') {
				return true
			}
			if !s.take(',') {
				return false
			}
		}
	case '"':
		return s.string()
	case 't':
		return s.literal("true")
	case 'f':
		return s.literal("false")
	case 'n':
		return s.literal("null")
	default:
		return s.number()
	}
}

func (s *memberScanner) member(role int, raw []byte) (int, int) {
	if role == ignoredObject || role == labelsArray {
		return -1, ignoredObject
	}
	// No retained name is longer than 17 characters. Even fully escaped keys
	// cannot match above this size, so a huge unknown key allocates nothing.
	if len(raw) > 17*6+2 {
		return -1, ignoredObject
	}
	key := raw[1 : len(raw)-1]
	var decoded [17 * utf8.UTFMax]byte
	if strings.ContainsRune(string(key), '\\') {
		unescaped := decoded[:0]
		for count := 0; len(key) > 0; count++ {
			if count == 17 {
				return -1, ignoredObject
			}
			r, size := jsonRune(key)
			unescaped = utf8.AppendRune(unescaped, r)
			key = key[size:]
		}
		key = unescaped
	}
	if role == bodyObject {
		switch {
		case strings.EqualFold(string(key), "action"):
			return 0, ignoredObject
		case strings.EqualFold(string(key), "repository"):
			return 1, repositoryObject
		case strings.EqualFold(string(key), s.kind):
			return 2, selectedObject
		}
		return -1, ignoredObject
	}
	var roster []member
	switch role {
	case repositoryObject:
		roster = repositoryMembers
	case selectedObject:
		roster = s.roster
	case appObject:
		roster = appMembers
	default:
		return -1, ignoredObject
	}
	for i, m := range roster {
		if strings.EqualFold(string(key), m.source) {
			child := ignoredObject
			if m.format == 'o' {
				child = appObject
			}
			if m.format == 'l' {
				child = labelsArray
			}
			return i, child
		}
	}
	return -1, ignoredObject
}

func (s *memberScanner) take(c byte) bool {
	if s.at < len(s.body) && s.body[s.at] == c {
		s.at++
		return true
	}
	return false
}
func (s *memberScanner) literal(text string) bool {
	if len(s.body)-s.at < len(text) || string(s.body[s.at:s.at+len(text)]) != text {
		return false
	}
	s.at += len(text)
	return true
}
func (s *memberScanner) string() bool {
	if !s.take('"') {
		return false
	}
	for s.at < len(s.body) {
		c := s.body[s.at]
		s.at++
		switch {
		case c == '"':
			return true
		case c < 0x20:
			return false
		case c == '\\':
			if s.at == len(s.body) {
				return false
			}
			c = s.body[s.at]
			s.at++
			switch c {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				for range 4 {
					if s.at == len(s.body) || !hexDigit(s.body[s.at]) {
						return false
					}
					s.at++
				}
			default:
				return false
			}
		}
	}
	return false
}
func hexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}
func (s *memberScanner) number() bool {
	s.take('-')
	if !s.take('0') {
		if s.at == len(s.body) || s.body[s.at] < '1' || s.body[s.at] > '9' {
			return false
		}
		for s.at < len(s.body) && s.body[s.at] >= '0' && s.body[s.at] <= '9' {
			s.at++
		}
	}
	if s.take('.') && !s.digits() {
		return false
	}
	if s.take('e') || s.take('E') {
		if !s.take('+') {
			s.take('-')
		}
		if !s.digits() {
			return false
		}
	}
	return true
}
func (s *memberScanner) digits() bool {
	start := s.at
	for s.at < len(s.body) && s.body[s.at] >= '0' && s.body[s.at] <= '9' {
		s.at++
	}
	return s.at != start
}

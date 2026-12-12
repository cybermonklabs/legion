// Package selective validates webhook JSON and decodes only the paths read by
// the processor's existing map-based mappers. Tables do not change admission.
package selective

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"unsafe"
)

const maxDepth = 10000

var errSyntax = errors.New("selective: invalid JSON")

type scanner struct {
	body                 []byte
	pos                  int
	rangeStart, rangeEnd int
}

func (s *scanner) space() {
	for s.pos < len(s.body) {
		switch s.body[s.pos] {
		case ' ', '\n', '\r', '\t':
			s.pos++
		default:
			return
		}
	}
}

// stringEnd validates a quoted string without decoding or allocating for it.
// Like encoding/json, syntax accepts invalid UTF-8 and unpaired surrogates.
func (s *scanner) stringEnd() bool {
	s.pos++
	for s.pos < len(s.body) {
		c := s.body[s.pos]
		s.pos++
		switch {
		case c == '"':
			return true
		case c < 0x20:
			return false
		case c == '\\':
			if s.pos == len(s.body) {
				return false
			}
			c = s.body[s.pos]
			s.pos++
			switch c {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				for range 4 {
					if s.pos == len(s.body) || !hexDigit(s.body[s.pos]) {
						return false
					}
					s.pos++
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
func digit(c byte) bool { return c >= '0' && c <= '9' }

func (s *scanner) number() bool {
	start := s.pos
	if s.body[s.pos] == '-' {
		s.pos++
	}
	if s.pos == len(s.body) {
		return false
	}
	integer := s.pos
	if s.body[s.pos] == '0' {
		s.pos++
	} else {
		if s.body[s.pos] < '1' || s.body[s.pos] > '9' {
			return false
		}
		for s.pos < len(s.body) && digit(s.body[s.pos]) {
			s.pos++
		}
	}
	integerDigits := s.pos - integer
	if s.pos < len(s.body) && s.body[s.pos] == '.' {
		s.pos++
		first := s.pos
		for s.pos < len(s.body) && digit(s.body[s.pos]) {
			s.pos++
		}
		if first == s.pos {
			return false
		}
	}
	exponent := false
	if s.pos < len(s.body) && (s.body[s.pos] == 'e' || s.body[s.pos] == 'E') {
		exponent = true
		s.pos++
		if s.pos < len(s.body) && (s.body[s.pos] == '+' || s.body[s.pos] == '-') {
			s.pos++
		}
		first := s.pos
		for s.pos < len(s.body) && digit(s.body[s.pos]) {
			s.pos++
		}
		if first == s.pos {
			return false
		}
	}
	// A mantissa below 10^308 cannot overflow without an exponent. ParseFloat
	// remains the authority at the boundary, including rounded overflow and zero
	// mantissas with enormous exponents. Ordinary discarded numeric tokens
	// allocate nothing.
	if s.rangeEnd == 0 && (exponent || integerDigits > 308) {
		// ParseFloat does not mutate or retain successful input, and clones it on
		// error. The scanner owns body throughout this temporary, read-only view.
		literal := unsafe.String(&s.body[start], s.pos-start)
		if _, err := strconv.ParseFloat(literal, 64); err != nil {
			s.rangeStart, s.rangeEnd = start, s.pos
		}
	}
	return true
}

// skip validates one complete value using a fixed stack, not recursion or a
// token stream. States are array-first, array-next, object-first, object-next,
// and completed-element. Thus even millions of empty objects allocate nothing.
func (s *scanner) skip(parentDepth int) bool {
	var stack [maxDepth]byte
	depth := 0
value:
	s.space()
	if s.pos == len(s.body) {
		return false
	}
	switch s.body[s.pos] {
	case '{', '[':
		if parentDepth+depth == maxDepth {
			return false
		}
		state := byte(0)
		if s.body[s.pos] == '{' {
			state = 2
		}
		stack[depth] = state
		depth++
		s.pos++
		goto container
	case '"':
		if !s.stringEnd() {
			return false
		}
	case 't', 'f', 'n':
		literal := "null"
		if s.body[s.pos] == 't' {
			literal = "true"
		} else if s.body[s.pos] == 'f' {
			literal = "false"
		}
		if len(s.body)-s.pos < len(literal) || string(s.body[s.pos:s.pos+len(literal)]) != literal {
			return false
		}
		s.pos += len(literal)
	default:
		if !s.number() {
			return false
		}
	}
completed:
	if depth == 0 {
		return true
	}
	s.space()
	if s.pos == len(s.body) {
		return false
	}
	if stack[depth-1] < 2 {
		switch s.body[s.pos] {
		case ']':
			depth--
			s.pos++
			goto completed
		case ',':
			s.pos++
			stack[depth-1] = 1
			goto value
		default:
			return false
		}
	}
	switch s.body[s.pos] {
	case '}':
		depth--
		s.pos++
		goto completed
	case ',':
		s.pos++
		stack[depth-1] = 3
		goto container
	default:
		return false
	}
container:
	s.space()
	if s.pos == len(s.body) {
		return false
	}
	switch stack[depth-1] {
	case 0:
		if s.body[s.pos] == ']' {
			depth--
			s.pos++
			goto completed
		}
		stack[depth-1] = 1
		goto value
	case 2:
		if s.body[s.pos] == '}' {
			depth--
			s.pos++
			goto completed
		}
	}
	if s.body[s.pos] != '"' || !s.stringEnd() {
		return false
	}
	s.space()
	if s.pos == len(s.body) || s.body[s.pos] != ':' {
		return false
	}
	s.pos++
	stack[depth-1] = 3
	goto value
}

// Scan succeeds exactly when json.Unmarshal(body, new(map[string]any)) does.
// It checks numbers even in discarded or overwritten members. Top-level null
// is valid, but all other non-object values are type errors. Successful scans
// allocate nothing, regardless of the number of tokens or nesting depth.
func Scan(body []byte) error {
	s := scanner{body: body}
	s.space()
	start := s.pos
	if !s.skip(0) {
		return syntaxError(body)
	}
	end := s.pos
	s.space()
	if s.pos != len(body) {
		return syntaxError(body)
	}
	if body[start] != '{' && body[start] != 'n' {
		kind := "number"
		switch body[start] {
		case '[':
			kind = "array"
		case '"':
			kind = "string"
		case 't', 'f':
			kind = "bool"
		}
		offset := end
		if kind == "array" {
			offset = start + 1
		}
		return &json.UnmarshalTypeError{Value: kind, Type: reflect.TypeFor[map[string]any](), Offset: int64(offset)}
	}
	if s.rangeEnd != 0 {
		return &json.UnmarshalTypeError{Value: "number " + string(body[s.rangeStart:s.rangeEnd]), Type: reflect.TypeFor[float64](), Offset: int64(s.rangeEnd)}
	}
	return nil
}

func syntaxError(body []byte) error {
	// Unmarshal validates syntax before touching its target. An empty struct
	// target cannot materialize a generic tree, even if the scanners disagree.
	// This error-only path preserves the standard library's diagnostics.
	var ignored struct{}
	if err := json.Unmarshal(body, &ignored); err != nil {
		return err
	}
	return errSyntax
}

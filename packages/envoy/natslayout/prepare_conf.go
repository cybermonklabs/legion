package natslayout

import (
	"bytes"
	"fmt"
	"strings"
)

// ConfAllowance names what PrepareConf resolves in memory where nats-server would read a file, for
// an include, or the process environment, for a variable. Includes holds the text of each file a
// top-level include may name, and Variables the one variable the value at a dotted path may be,
// each key of the path in lower case. IncludedVariables are the same for the text of an included file,
// which may be none of Variables.
type ConfAllowance struct {
	Includes          map[string]string
	Variables         map[string]ConfVariable
	IncludedVariables map[string]ConfVariable
}

// ConfVariable is a variable PrepareConf binds: Name as the text writes it after "$", and Value,
// the literal written in its place, which must be one value of the forms PrepareConf accepts.
type ConfVariable struct {
	Name, Value string
}

// ConfRefusal is PrepareConf's refusal: the construct it does not accept and the line that
// construct starts on, in the included file File names when File is not "". It holds nothing of
// the text itself.
type ConfRefusal struct {
	File      string
	Line      int
	Construct string
}

func (e *ConfRefusal) Error() string {
	if e.File != "" {
		return fmt.Sprintf("%s line %d: %s", e.File, e.Line, e.Construct)
	}
	return fmt.Sprintf("line %d: %s", e.Line, e.Construct)
}

// PrepareConf returns text that nats-server's conf.Parse reads, with no file and no environment,
// as it reads text itself with the allowance's files and variables in place, or refuses the text.
//
// It accepts only the forms the authorization renders and the bundled nats chart write (core's
// PyJSON and the chart's nats.formatConfig), because outside them nats-server's lexer
// (conf/lex.go at v2.15.4) ends a value or a comment where a reading of its own would not:
// lexNegNumber and lexFloat end a number at a '#' and lexTopValueEnd starts a comment there,
// lexComment ends a comment at a carriage return, and the include keyword (keyCheckKeyword) or a
// '$' value (isVariable, then parse.go's lookupVariable) has the parser read a file or the
// environment. The forms are:
//   - outside a string only spaces, tabs and line feeds separate tokens, and a comment, '#' or
//     "//", is a whole line after optional spaces and tabs;
//   - a key is a bare name of ASCII letters, digits and underscores, or a double-quoted string
//     with no backslash or control character, followed by ':', or by spaces and the '{' of a map;
//   - a value is a map, an array, a double-quoted string whose escapes are \", \\, \n, \r and \t,
//     an integer, a size (digits, one of k, m, g, t, p and e, then an optional i and b, in either
//     case), true, false or enabled, and nothing but a ',' or the end of its map or array follows
//     it on its line;
//   - the whole text may sit in one pair of braces, whose inside is its top level;
//   - an include is the lower-case keyword, a file the allowance names and an optional ';', alone
//     on a top-level line, and that file's text, which takes no include and only the variables that
//     the allowance binds in an included file, replaces it;
//   - a variable is the whole value at a key path the allowance binds, of the name it binds there,
//     and the bound literal replaces it.
//
// Everything else is refused, among it a carriage return anywhere, a single quote, a block string,
// any other '$' value, any other key spelled include in any case, and a key spelled as a bound
// variable, whose value nats-server would read in the variable's place.
func PrepareConf(text []byte, allow ConfAllowance) ([]byte, error) {
	s := &confScanner{text: text, allow: allow}
	for _, variables := range []map[string]ConfVariable{allow.Variables, allow.IncludedVariables} {
		for _, bound := range variables {
			s.bound = append(s.bound, bound.Name)
		}
	}
	if err := s.prepare(); err != nil {
		return nil, err
	}
	return s.output(), nil
}

type confPlace int

const (
	confTop confPlace = iota
	confBlock
	confMap
	confArray
)

var (
	includeKeyword = []byte("include")
	arrayElement   = []byte("[]")
)

type confScanner struct {
	text   []byte
	pos    int
	allow  ConfAllowance
	bound  []string
	file   string
	inline bool
	path   [][]byte
	out    []byte
	mark   int
	edited bool
}

func (s *confScanner) refuse(at int, construct string) error {
	return &ConfRefusal{File: s.file, Line: 1 + bytes.Count(s.text[:at], []byte{'\n'}), Construct: construct}
}

func (s *confScanner) replace(start, end int, with string) {
	s.out = append(s.out, s.text[s.mark:start]...)
	s.out = append(s.out, with...)
	s.mark, s.pos, s.edited = end, end, true
}

func (s *confScanner) output() []byte {
	if !s.edited {
		return s.text
	}
	return append(s.out, s.text[s.mark:]...)
}

func (s *confScanner) is(c byte) bool {
	return s.pos < len(s.text) && s.text[s.pos] == c
}

func (s *confScanner) spaces() {
	for s.is(' ') || s.is('\t') {
		s.pos++
	}
}

func (s *confScanner) comment() bool {
	return s.is('#') || s.is('/') && s.pos+1 < len(s.text) && s.text[s.pos+1] == '/'
}

func (s *confScanner) prepare() error {
	if at := bytes.IndexByte(s.text, '\r'); at >= 0 {
		return s.refuse(at, "a carriage return")
	}
	if err := s.blank(); err != nil {
		return err
	}
	if !s.is('{') {
		return s.entries(confTop, 0)
	}
	open := s.pos
	if s.inline {
		s.replace(s.pos, s.pos+1, "")
	} else {
		s.pos++
	}
	if err := s.entries(confBlock, open); err != nil {
		return err
	}
	if err := s.blank(); err != nil {
		return err
	}
	if s.pos < len(s.text) {
		return s.refuse(s.pos, "text after the closing brace")
	}
	return nil
}

func (s *confScanner) blank() error {
	for s.pos < len(s.text) {
		switch {
		case s.is(' ') || s.is('\t') || s.is('\n'):
			s.pos++
		case s.comment():
			for line := s.pos - 1; line >= 0 && s.text[line] != '\n'; line-- {
				if s.text[line] != ' ' && s.text[line] != '\t' {
					return s.refuse(s.pos, "a # or // after other text on its line")
				}
			}
			if end := bytes.IndexByte(s.text[s.pos:], '\n'); end >= 0 {
				s.pos += end
			} else {
				s.pos = len(s.text)
			}
		default:
			return nil
		}
	}
	return nil
}

func (s *confScanner) entries(place confPlace, open int) error {
	for {
		if err := s.blank(); err != nil {
			return err
		}
		if s.pos == len(s.text) {
			switch place {
			case confTop:
				return nil
			case confBlock:
				return s.refuse(open, "an unclosed brace")
			}
			return s.refuse(open, "an unclosed map")
		}
		if s.is('}') {
			switch {
			case place == confTop:
				return s.refuse(s.pos, "a closing brace with no opening brace")
			case place == confBlock && s.inline:
				s.replace(s.pos, s.pos+1, "")
			default:
				s.pos++
			}
			return nil
		}
		if err := s.entry(place); err != nil {
			return err
		}
	}
}

func (s *confScanner) entry(place confPlace) error {
	start := s.pos
	key, quoted, err := s.key()
	if err != nil {
		return err
	}
	if bytes.EqualFold(key, includeKeyword) {
		if quoted || !bytes.Equal(key, includeKeyword) || !s.is(' ') && !s.is('\t') {
			return s.refuse(start, "a key spelled include")
		}
		if place != confTop && place != confBlock {
			return s.refuse(start, "an include below the top level")
		}
		return s.include(start)
	}
	for _, name := range s.bound {
		if string(key) == name {
			return s.refuse(start, "a key spelled as a bound variable")
		}
	}
	separator := s.pos
	s.spaces()
	switch {
	case s.is(':'):
		s.pos++
		s.spaces()
	case s.pos > separator && s.is('{'):
	default:
		return s.refuse(start, "a key with no ': ' or ' {' after it")
	}
	s.path = append(s.path, key)
	err = s.value()
	s.path = s.path[:len(s.path)-1]
	if err != nil {
		return err
	}
	return s.valueEnd(place)
}

func (s *confScanner) key() ([]byte, bool, error) {
	start := s.pos
	switch s.text[s.pos] {
	case '"':
		for end := start + 1; end < len(s.text); end++ {
			switch c := s.text[end]; {
			case c == '"':
				s.pos = end + 1
				return s.text[start+1 : end], true, nil
			case c == '\\' || c < 0x20:
				return nil, false, s.refuse(start, "an escape or control character in a quoted key")
			}
		}
		return nil, false, s.refuse(start, "an unclosed quoted key")
	case '\'':
		return nil, false, s.refuse(start, "a single quote")
	}
	for s.pos < len(s.text) {
		c := s.text[s.pos]
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			break
		}
		s.pos++
	}
	if s.pos == start || s.pos < len(s.text) && !s.is(' ') && !s.is('\t') && !s.is(':') && !s.is('\n') {
		return nil, false, s.refuse(start, "a key that is not a bare name or a double-quoted string")
	}
	return s.text[start:s.pos], false, nil
}

func (s *confScanner) include(start int) error {
	s.spaces()
	name := s.pos
	for s.pos < len(s.text) && !s.is(' ') && !s.is('\t') && !s.is('\n') && !s.is(';') && !s.is('}') && !s.is('\'') {
		s.pos++
	}
	text, allowed := s.allow.Includes[string(s.text[name:s.pos])]
	if !allowed || s.pos == name {
		return s.refuse(start, "an include of a file the allowance does not name")
	}
	file := string(s.text[name:s.pos])
	if s.is(';') {
		s.pos++
	}
	s.spaces()
	if s.pos < len(s.text) && !s.is('\n') {
		return s.refuse(start, "text after an include on its line")
	}
	included := &confScanner{text: []byte(text), allow: ConfAllowance{Variables: s.allow.IncludedVariables}, bound: s.bound, file: file, inline: true}
	if err := included.prepare(); err != nil {
		return err
	}
	s.replace(start, s.pos, "\n"+string(included.output())+"\n")
	return nil
}

func (s *confScanner) value() error {
	start := s.pos
	if s.pos == len(s.text) || s.is('\n') {
		return s.refuse(start, "a key with no value on its line")
	}
	switch c := s.text[s.pos]; {
	case c == '{':
		s.pos++
		return s.entries(confMap, start)
	case c == '[':
		s.pos++
		return s.array(start)
	case c == '"':
		return s.str()
	case c == '\'':
		return s.refuse(start, "a single quote")
	case c == '(':
		return s.refuse(start, "a block string")
	case c == '$':
		return s.variable()
	case c == '-' || c >= '0' && c <= '9':
		return s.number()
	}
	for s.pos < len(s.text) && !s.is(' ') && !s.is('\t') && !s.is('\n') && !s.is(',') && !s.is(';') && !s.is(']') && !s.is('}') {
		s.pos++
	}
	switch string(s.text[start:s.pos]) {
	case "true", "false", "enabled":
		return nil
	}
	return s.refuse(start, "a raw value other than an integer, a size, true, false or enabled")
}

func (s *confScanner) valueEnd(place confPlace) error {
	s.spaces()
	switch {
	case s.pos == len(s.text) || s.is('\n'):
		return nil
	case s.is(','):
		s.pos++
		return nil
	case s.is('}') && (place == confMap || place == confBlock), s.is(']') && place == confArray:
		return nil
	case s.comment():
		return s.refuse(s.pos, "a # or // after other text on its line")
	}
	return s.refuse(s.pos, "text after a value on its line")
}

func (s *confScanner) array(open int) error {
	for {
		if err := s.blank(); err != nil {
			return err
		}
		switch {
		case s.pos == len(s.text):
			return s.refuse(open, "an unclosed array")
		case s.is(']'):
			s.pos++
			return nil
		case s.is(','):
			return s.refuse(s.pos, "a separator with no value before it")
		}
		s.path = append(s.path, arrayElement)
		err := s.value()
		s.path = s.path[:len(s.path)-1]
		if err != nil {
			return err
		}
		if err := s.valueEnd(confArray); err != nil {
			return err
		}
	}
}

func (s *confScanner) str() error {
	start := s.pos
	for s.pos++; s.pos < len(s.text); s.pos++ {
		switch c := s.text[s.pos]; {
		case c == '"':
			s.pos++
			return nil
		case c == '\\':
			s.pos++
			if s.pos == len(s.text) || strings.IndexByte(`"\nrt`, s.text[s.pos]) < 0 {
				return s.refuse(start, `an escape other than \", \\, \n, \r or \t`)
			}
		case c < 0x20:
			return s.refuse(start, "a control character in a string")
		}
	}
	return s.refuse(start, "an unclosed string")
}

func (s *confScanner) number() error {
	start := s.pos
	negative := s.is('-')
	if negative {
		s.pos++
	}
	digits := s.pos
	for s.pos < len(s.text) && s.text[s.pos] >= '0' && s.text[s.pos] <= '9' {
		s.pos++
	}
	if s.pos == digits {
		return s.refuse(start, "a raw value other than an integer, a size, true, false or enabled")
	}
	if !negative && s.pos < len(s.text) && strings.IndexByte("kKmMgGtTpPeE", s.text[s.pos]) >= 0 {
		s.pos++
		if s.is('i') || s.is('I') {
			s.pos++
		}
		if s.is('b') || s.is('B') {
			s.pos++
		}
	}
	if s.is(']') {
		return s.refuse(start, "a number directly before ]")
	}
	return nil
}

func (s *confScanner) variable() error {
	start := s.pos
	end := start + 1
	for end < len(s.text) && strings.IndexByte(" \t\n,;]}'\\", s.text[end]) < 0 {
		end++
	}
	path := strings.ToLower(string(bytes.Join(s.path, []byte{'.'})))
	bound, ok := s.allow.Variables[path]
	if !ok || string(s.text[start+1:end]) != bound.Name {
		return s.refuse(start, "a variable reference")
	}
	literal := &confScanner{text: []byte(bound.Value)}
	if literal.value() != nil || literal.pos != len(literal.text) {
		return s.refuse(start, "a binding that is not one literal value")
	}
	s.replace(start, end, bound.Value)
	return nil
}

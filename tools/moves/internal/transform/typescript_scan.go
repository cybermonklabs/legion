package transform

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/moves/internal/refuse"
)

// Specifier is one relative TypeScript or JavaScript module specifier found by ScanSpecifiers.
type Specifier struct {
	Start int    // byte offset of the literal token, opening quote included, in src
	End   int    // byte offset just past the closing quote in src
	Quote byte   // '\'', '"', or '`'
	Value string // decoded string value of the literal
	Text  string // raw source bytes of the literal token, quotes included
	Form  string // import, export, import-call, import-type, import-equals, require, new-url, or mock-module
}

// ScanSpecifiers scans a TypeScript or JavaScript source file and returns every relative module
// specifier of R1's forms in source order. path selects the dialect by its suffix (.tsx, .jsx,
// .js, .mjs, and .cjs allow JSX; .ts, .mts, and .cts do not). A file that cannot be read to its
// end (an unterminated comment, string, template literal or template substitution, or an unclosed
// bracket at end of file) is refused with a *refuse.Refusal of kind "unscanned-module".
func ScanSpecifiers(path string, src []byte) ([]Specifier, error) {
	s := &tsScanner{
		path:         path,
		src:          src,
		jsx:          isJSXPath(path),
		regexAllowed: true,
		stmtStart:    true,
	}
	if err := s.scan(); err != nil {
		return nil, err
	}
	return s.specs, nil
}

func isJSXPath(path string) bool {
	return strings.HasSuffix(path, ".tsx") ||
		strings.HasSuffix(path, ".jsx") ||
		strings.HasSuffix(path, ".js") ||
		strings.HasSuffix(path, ".mjs") ||
		strings.HasSuffix(path, ".cjs")
}

func isRelativeSpecifier(v string) bool {
	return v == "." || v == ".." || strings.HasPrefix(v, "./") || strings.HasPrefix(v, "../")
}

type tokKind uint8

const (
	tokEOF tokKind = iota
	tokIdent
	tokString
	tokNoSubTemplate
	tokTemplateHead
	tokTemplateMiddle
	tokTemplateTail
	tokNumber
	tokRegex
	tokLParen
	tokRParen
	tokLBrace
	tokRBrace
	tokLBracket
	tokRBracket
	tokDot
	tokQuestionDot
	tokSpread
	tokSemi
	tokComma
	tokColon
	tokQuestion
	tokEq
	tokArrow
	tokLT
	tokGT
	tokSlash
	tokStar
	tokBang
	tokPlusPlus
	tokMinusMinus
	tokOtherPunct
)

type tsToken struct {
	kind     tokKind
	start    int
	end      int
	quote    byte
	propName bool // preceded by '.' or '?.'
	newLine  bool // preceded by a line terminator
}

func (t tsToken) isWord(src []byte, word string) bool {
	return t.kind == tokIdent && !t.propName && t.end-t.start == len(word) && string(src[t.start:t.end]) == word
}

func (t tsToken) isIdentText(src []byte, word string) bool {
	return t.kind == tokIdent && t.end-t.start == len(word) && string(src[t.start:t.end]) == word
}

type bracketFrame struct {
	open           byte // '(', '[', '{', '$' (for ${)
	pos            int  // byte offset of opening delimiter
	parenHead      bool // for '(': opened after if/for/while/with or 'for await'
	braceBlock     bool // for '{': opened a block rather than an object literal
	isJSXExpr      bool // for '{': opened inside JSX
	typeBody       bool // interface / type-literal body
	ternaryDepth   int  // saved outer ternaryDepth
	prevInType     bool // saved outer inType
	prevTypeAngle  int  // saved outer typeAngleDepth
	prevTypeBody   bool // saved outer typeBody
	prevStmtStart  bool // saved outer stmtStart
	inParenOfType  bool // '(' inside a type expression
	braceClassBody bool // '{' opened a class body
}

type scannerState struct {
	pos            int
	regexAllowed   bool
	stmtStart      bool
	inType         bool
	typeAngleDepth int
	typeBody       bool
	classHead      bool
	typeHead       bool
	forAwait       bool
	prev           tsToken
	prevPrev       tsToken
	ternaryDepth   int
	specLen        int
	stackLen       int
}

type tsScanner struct {
	path           string
	src            []byte
	jsx            bool
	pos            int
	regexAllowed   bool
	stmtStart      bool
	inType         bool
	typeAngleDepth int
	typeBody       bool
	classHead      bool
	typeHead       bool
	forAwait       bool
	prev           tsToken
	prevPrev       tsToken
	ternaryDepth   int
	specs          []Specifier
	stack          []bracketFrame
	trialDepth     int
}

func (s *tsScanner) save() scannerState {
	return scannerState{
		pos:            s.pos,
		regexAllowed:   s.regexAllowed,
		stmtStart:      s.stmtStart,
		inType:         s.inType,
		typeAngleDepth: s.typeAngleDepth,
		typeBody:       s.typeBody,
		classHead:      s.classHead,
		typeHead:       s.typeHead,
		forAwait:       s.forAwait,
		prev:           s.prev,
		prevPrev:       s.prevPrev,
		ternaryDepth:   s.ternaryDepth,
		specLen:        len(s.specs),
		stackLen:       len(s.stack),
	}
}

func (s *tsScanner) restore(st scannerState) {
	s.pos = st.pos
	s.regexAllowed = st.regexAllowed
	s.stmtStart = st.stmtStart
	s.inType = st.inType
	s.typeAngleDepth = st.typeAngleDepth
	s.typeBody = st.typeBody
	s.classHead = st.classHead
	s.typeHead = st.typeHead
	s.forAwait = st.forAwait
	s.prev = st.prev
	s.prevPrev = st.prevPrev
	s.ternaryDepth = st.ternaryDepth
	s.specs = s.specs[:st.specLen]
	s.stack = s.stack[:st.stackLen]
}

func (s *tsScanner) refuseAt(pos int, what string) error {
	line := lineAt(s.src, pos)
	return &refuse.Refusal{
		Kind:    "unscanned-module",
		Subject: refuse.Path(s.path),
		Reason:  fmt.Sprintf("%s starting at line %d", what, line),
		Next:    fmt.Sprintf("fix the syntax error in %s and run the command again", refuse.Path(s.path)),
	}
}

func lineAt(src []byte, pos int) int {
	if pos > len(src) {
		pos = len(src)
	}
	line := 1
	for i := 0; i < pos; i++ {
		if src[i] == '\n' {
			line++
		} else if src[i] == '\r' {
			line++
			if i+1 < pos && src[i+1] == '\n' {
				i++
			}
		}
	}
	return line
}

func (s *tsScanner) scan() error {
	if len(s.src) >= 3 && s.src[0] == 0xEF && s.src[1] == 0xBB && s.src[2] == 0xBF {
		s.pos = 3
	}
	if s.pos+1 < len(s.src) && s.src[s.pos] == '#' && s.src[s.pos+1] == '!' {
		s.pos += 2
		for s.pos < len(s.src) && s.src[s.pos] != '\n' && s.src[s.pos] != '\r' {
			s.pos++
		}
	}
	if err := s.scanCode(false); err != nil {
		return err
	}
	if len(s.stack) > 0 {
		top := s.stack[len(s.stack)-1]
		if top.open == '$' {
			return s.refuseAt(top.pos, "unterminated template substitution")
		}
		return s.refuseAt(top.pos, fmt.Sprintf("unclosed %q", top.open))
	}
	return nil
}

var errJSXAbort = errors.New("jsx trial abort")

func (s *tsScanner) scanCode(stopOnJSXClose bool) error {
	targetDepth := len(s.stack) - 1
	for {
		tok, err := s.nextToken()
		if err != nil {
			return err
		}
		if tok.kind == tokEOF {
			if stopOnJSXClose {
				return errJSXAbort
			}
			return nil
		}

		// Try JSX on '<' in JSX-capable files where an expression can start.
		if tok.kind == tokLT && s.jsx && s.regexAllowed && !s.inType {
			if !s.isTSXGenericArrow(tok.end) {
				if s.tryScanJSX(tok.start) {
					s.prevPrev = s.prev
					s.prev = tsToken{kind: tokIdent, start: tok.start, end: s.pos}
					s.regexAllowed = false
					s.stmtStart = false
					continue
				}
			}
		}

		if tok.kind == tokRBrace && stopOnJSXClose && len(s.stack) == targetDepth+1 && s.stack[targetDepth].isJSXExpr {
			frame := s.stack[targetDepth]
			s.stack = s.stack[:targetDepth]
			s.inType = frame.prevInType
			s.typeAngleDepth = frame.prevTypeAngle
			s.typeBody = frame.prevTypeBody
			s.ternaryDepth = frame.ternaryDepth
			s.stmtStart = frame.prevStmtStart
			return nil
		}

		s.checkForms(tok)
		s.advanceState(tok)
	}
}

func (s *tsScanner) skipTrivia() (bool, error) {
	newline := false
	src := s.src
	n := len(src)
	for s.pos < n {
		c := src[s.pos]
		switch c {
		case ' ', '\t', '\v', '\f':
			s.pos++
		case '\n':
			newline = true
			s.pos++
		case '\r':
			newline = true
			s.pos++
			if s.pos < n && src[s.pos] == '\n' {
				s.pos++
			}
		case '/':
			if s.pos+1 < n && src[s.pos+1] == '/' {
				s.pos += 2
				for s.pos < n && src[s.pos] != '\n' && src[s.pos] != '\r' {
					if src[s.pos] == 0xE2 && s.pos+2 < n && src[s.pos+1] == 0x80 && (src[s.pos+2] == 0xA8 || src[s.pos+2] == 0xA9) {
						break
					}
					s.pos++
				}
			} else if s.pos+1 < n && src[s.pos+1] == '*' {
				start := s.pos
				s.pos += 2
				closed := false
				for s.pos+1 < n {
					if src[s.pos] == '\n' || src[s.pos] == '\r' {
						newline = true
					}
					if src[s.pos] == '*' && src[s.pos+1] == '/' {
						s.pos += 2
						closed = true
						break
					}
					s.pos++
				}
				if !closed {
					if s.trialDepth > 0 {
						return false, errJSXAbort
					}
					return false, s.refuseAt(start, "unterminated block comment")
				}
			} else {
				return newline, nil
			}
		default:
			if c >= 0x80 {
				r, size := utf8.DecodeRune(src[s.pos:])
				if isUnicodeSpace(r) {
					s.pos += size
					continue
				}
				if r == '\u2028' || r == '\u2029' {
					newline = true
					s.pos += size
					continue
				}
			}
			return newline, nil
		}
	}
	return newline, nil
}

func isUnicodeSpace(r rune) bool {
	return r == '\u00A0' || r == '\uFEFF' || r == '\u1680' ||
		(r >= '\u2000' && r <= '\u200A') || r == '\u202F' || r == '\u205F' || r == '\u3000'
}

func (s *tsScanner) nextToken() (tsToken, error) {
	newline, err := s.skipTrivia()
	if err != nil {
		return tsToken{}, err
	}
	n := len(s.src)
	if s.pos >= n {
		return tsToken{kind: tokEOF, start: s.pos, end: s.pos, newLine: newline}, nil
	}

	start := s.pos
	c := s.src[s.pos]
	propName := s.prev.kind == tokDot || s.prev.kind == tokQuestionDot

	if c == '\'' || c == '"' {
		return s.scanString(c, newline)
	}
	if c == '`' {
		return s.scanTemplate(true, newline)
	}
	if c == '}' && len(s.stack) > 0 && s.stack[len(s.stack)-1].open == '$' {
		frame := s.stack[len(s.stack)-1]
		s.stack = s.stack[:len(s.stack)-1]
		s.inType = frame.prevInType
		s.typeAngleDepth = frame.prevTypeAngle
		s.typeBody = frame.prevTypeBody
		s.ternaryDepth = frame.ternaryDepth
		s.stmtStart = frame.prevStmtStart
		return s.scanTemplate(false, newline)
	}
	if c == '/' {
		if s.regexAllowed {
			if tok, ok := s.tryScanRegex(newline); ok {
				return tok, nil
			}
		}
		s.pos++
		if s.pos < n && s.src[s.pos] == '=' {
			s.pos++
			return tsToken{kind: tokOtherPunct, start: start, end: s.pos, newLine: newline}, nil
		}
		return tsToken{kind: tokSlash, start: start, end: s.pos, newLine: newline}, nil
	}
	if (c >= '0' && c <= '9') || (c == '.' && s.pos+1 < n && s.src[s.pos+1] >= '0' && s.src[s.pos+1] <= '9') {
		s.scanNumber()
		return tsToken{kind: tokNumber, start: start, end: s.pos, newLine: newline}, nil
	}
	if c == '#' && s.pos+1 < n && isIdentStart(s.src, s.pos+1) {
		s.pos++
		s.scanIdent()
		return tsToken{kind: tokIdent, start: start, end: s.pos, propName: propName, newLine: newline}, nil
	}
	if isIdentStart(s.src, s.pos) {
		s.scanIdent()
		return tsToken{kind: tokIdent, start: start, end: s.pos, propName: propName, newLine: newline}, nil
	}
	return s.scanPunct(newline), nil
}

func (s *tsScanner) scanString(quote byte, newline bool) (tsToken, error) {
	start := s.pos
	s.pos++
	src := s.src
	n := len(src)
	for s.pos < n {
		c := src[s.pos]
		if c == quote {
			s.pos++
			return tsToken{kind: tokString, start: start, end: s.pos, quote: quote, newLine: newline}, nil
		}
		if c == '\\' {
			s.pos++
			if s.pos < n {
				if src[s.pos] == '\r' && s.pos+1 < n && src[s.pos+1] == '\n' {
					s.pos += 2
				} else {
					s.pos++
				}
			}
			continue
		}
		if c == '\n' || c == '\r' {
			if s.trialDepth > 0 {
				return tsToken{}, errJSXAbort
			}
			return tsToken{}, s.refuseAt(start, "unterminated string literal")
		}
		s.pos++
	}
	if s.trialDepth > 0 {
		return tsToken{}, errJSXAbort
	}
	return tsToken{}, s.refuseAt(start, "unterminated string literal")
}

func (s *tsScanner) scanTemplate(isStart bool, newline bool) (tsToken, error) {
	start := s.pos
	s.pos++ // skip '`' or '}'
	src := s.src
	n := len(src)
	for s.pos < n {
		c := src[s.pos]
		if c == '`' {
			s.pos++
			kind := tokNoSubTemplate
			if !isStart {
				kind = tokTemplateTail
			}
			return tsToken{kind: kind, start: start, end: s.pos, quote: '`', newLine: newline}, nil
		}
		if c == '\\' {
			s.pos++
			if s.pos < n {
				s.pos++
			}
			continue
		}
		if c == '$' && s.pos+1 < n && src[s.pos+1] == '{' {
			subPos := s.pos
			s.pos += 2
			s.stack = append(s.stack, bracketFrame{
				open:          '$',
				pos:           subPos,
				prevInType:    s.inType,
				prevTypeAngle: s.typeAngleDepth,
				prevTypeBody:  s.typeBody,
				ternaryDepth:  s.ternaryDepth,
				prevStmtStart: s.stmtStart,
			})
			kind := tokTemplateHead
			if !isStart {
				kind = tokTemplateMiddle
			}
			return tsToken{kind: kind, start: start, end: s.pos, quote: '`', newLine: newline}, nil
		}
		s.pos++
	}
	if s.trialDepth > 0 {
		return tsToken{}, errJSXAbort
	}
	return tsToken{}, s.refuseAt(start, "unterminated template literal")
}

func (s *tsScanner) tryScanRegex(newline bool) (tsToken, bool) {
	start := s.pos
	i := start + 1
	src := s.src
	n := len(src)
	inClass := false
	for i < n {
		c := src[i]
		if c == '\n' || c == '\r' {
			return tsToken{}, false
		}
		if c == 0xE2 && i+2 < n && src[i+1] == 0x80 && (src[i+2] == 0xA8 || src[i+2] == 0xA9) {
			return tsToken{}, false
		}
		if c == '\\' {
			i++
			if i >= n || src[i] == '\n' || src[i] == '\r' {
				return tsToken{}, false
			}
			i++
			continue
		}
		if c == '[' {
			inClass = true
			i++
			continue
		}
		if c == ']' && inClass {
			inClass = false
			i++
			continue
		}
		if c == '/' && !inClass {
			i++
			for i < n && ((src[i] >= 'a' && src[i] <= 'z') || (src[i] >= 'A' && src[i] <= 'Z')) {
				i++
			}
			s.pos = i
			return tsToken{kind: tokRegex, start: start, end: i, newLine: newline}, true
		}
		i++
	}
	return tsToken{}, false
}

func (s *tsScanner) scanNumber() {
	src := s.src
	n := len(src)
	if src[s.pos] == '0' && s.pos+1 < n {
		next := src[s.pos+1]
		if next == 'x' || next == 'X' || next == 'b' || next == 'B' || next == 'o' || next == 'O' {
			s.pos += 2
			for s.pos < n && (isHexDigit(src[s.pos]) || src[s.pos] == '_') {
				s.pos++
			}
			if s.pos < n && src[s.pos] == 'n' {
				s.pos++
			}
			return
		}
	}
	for s.pos < n && ((src[s.pos] >= '0' && src[s.pos] <= '9') || src[s.pos] == '_') {
		s.pos++
	}
	if s.pos < n && src[s.pos] == '.' {
		s.pos++
		for s.pos < n && ((src[s.pos] >= '0' && src[s.pos] <= '9') || src[s.pos] == '_') {
			s.pos++
		}
	}
	if s.pos < n && (src[s.pos] == 'e' || src[s.pos] == 'E') {
		s.pos++
		if s.pos < n && (src[s.pos] == '+' || src[s.pos] == '-') {
			s.pos++
		}
		for s.pos < n && ((src[s.pos] >= '0' && src[s.pos] <= '9') || src[s.pos] == '_') {
			s.pos++
		}
	}
	if s.pos < n && src[s.pos] == 'n' {
		s.pos++
	}
}

func (s *tsScanner) scanIdent() {
	src := s.src
	n := len(src)
	for s.pos < n {
		c := src[s.pos]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$' {
			s.pos++
		} else if c == '\\' && s.pos+1 < n && src[s.pos+1] == 'u' {
			s.pos += 2
			if s.pos < n && src[s.pos] == '{' {
				s.pos++
				for s.pos < n && src[s.pos] != '}' {
					s.pos++
				}
				if s.pos < n {
					s.pos++
				}
			} else {
				for range 4 {
					if s.pos >= n {
						break
					}
					s.pos++
				}
			}
		} else if c >= 0x80 {
			r, size := utf8.DecodeRune(src[s.pos:])
			if isUnicodeSpace(r) || r == '\u2028' || r == '\u2029' {
				break
			}
			s.pos += size
		} else {
			break
		}
	}
}

func isIdentStart(src []byte, pos int) bool {
	if pos >= len(src) {
		return false
	}
	c := src[pos]
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$' {
		return true
	}
	if c == '\\' && pos+1 < len(src) && src[pos+1] == 'u' {
		return true
	}
	if c >= 0x80 {
		r, _ := utf8.DecodeRune(src[pos:])
		return !isUnicodeSpace(r) && r != '\u2028' && r != '\u2029'
	}
	return false
}

func (s *tsScanner) scanPunct(newline bool) tsToken {
	start := s.pos
	src := s.src
	n := len(src)
	c := src[s.pos]
	s.pos++
	kind := tokOtherPunct

	switch c {
	case '(':
		kind = tokLParen
	case ')':
		kind = tokRParen
	case '{':
		kind = tokLBrace
	case '}':
		kind = tokRBrace
	case '[':
		kind = tokLBracket
	case ']':
		kind = tokRBracket
	case ';':
		kind = tokSemi
	case ',':
		kind = tokComma
	case ':':
		kind = tokColon
	case '.':
		if s.pos+1 < n && src[s.pos] == '.' && src[s.pos+1] == '.' {
			s.pos += 2
			kind = tokSpread
		} else {
			kind = tokDot
		}
	case '?':
		if s.pos < n && src[s.pos] == '.' && (s.pos+1 >= n || src[s.pos+1] < '0' || src[s.pos+1] > '9') {
			s.pos++
			kind = tokQuestionDot
		} else if s.pos < n && src[s.pos] == '?' {
			s.pos++
			if s.pos < n && src[s.pos] == '=' {
				s.pos++
			}
		} else {
			kind = tokQuestion
		}
	case '=':
		if s.pos < n && src[s.pos] == '>' {
			s.pos++
			kind = tokArrow
		} else if s.pos < n && src[s.pos] == '=' {
			s.pos++
			if s.pos < n && src[s.pos] == '=' {
				s.pos++
			}
		} else {
			kind = tokEq
		}
	case '!':
		if s.pos < n && src[s.pos] == '=' {
			s.pos++
			if s.pos < n && src[s.pos] == '=' {
				s.pos++
			}
		} else {
			kind = tokBang
		}
	case '<':
		if s.pos < n && src[s.pos] == '=' {
			s.pos++
		} else if s.pos < n && src[s.pos] == '<' {
			s.pos++
			if s.pos < n && src[s.pos] == '=' {
				s.pos++
			}
		} else {
			kind = tokLT
		}
	case '>':
		if s.inType || s.typeAngleDepth > 0 {
			kind = tokGT
		} else if s.pos < n && src[s.pos] == '=' {
			s.pos++
		} else if s.pos < n && src[s.pos] == '>' {
			s.pos++
			if s.pos < n && src[s.pos] == '>' {
				s.pos++
			}
			if s.pos < n && src[s.pos] == '=' {
				s.pos++
			}
		} else {
			kind = tokGT
		}
	case '*':
		if s.pos < n && src[s.pos] == '*' {
			s.pos++
			if s.pos < n && src[s.pos] == '=' {
				s.pos++
			}
		} else if s.pos < n && src[s.pos] == '=' {
			s.pos++
		} else {
			kind = tokStar
		}
	case '+':
		if s.pos < n && src[s.pos] == '+' {
			s.pos++
			kind = tokPlusPlus
		} else if s.pos < n && src[s.pos] == '=' {
			s.pos++
		}
	case '-':
		if s.pos < n && src[s.pos] == '-' {
			s.pos++
			kind = tokMinusMinus
		} else if s.pos < n && src[s.pos] == '=' {
			s.pos++
		}
	case '&', '|':
		if s.pos < n && src[s.pos] == c {
			s.pos++
			if s.pos < n && src[s.pos] == '=' {
				s.pos++
			}
		} else if s.pos < n && src[s.pos] == '=' {
			s.pos++
		}
	case '%', '^':
		if s.pos < n && src[s.pos] == '=' {
			s.pos++
		}
	}
	return tsToken{kind: kind, start: start, end: s.pos, newLine: newline}
}

// isTSXGenericArrow implements TypeScript 5.9.3's TSX lookahead after '<' (typescript.js:36125-36143).
func (s *tsScanner) isTSXGenericArrow(afterLT int) bool {
	p := tsLookahead{src: s.src, pos: afterLT}
	first, ok := p.next()
	if !ok || first.kind != tokIdent {
		return false
	}
	if first.isIdentText(s.src, "const") {
		name, ok := p.next()
		if !ok || name.kind != tokIdent {
			return false
		}
	}
	third, ok := p.next()
	if !ok {
		return false
	}
	if third.kind == tokComma || third.kind == tokEq {
		return true
	}
	if third.isIdentText(s.src, "extends") {
		fourth, ok := p.next()
		if !ok {
			return false
		}
		return fourth.kind != tokEq && fourth.kind != tokGT && fourth.kind != tokSlash
	}
	return false
}

type tsLookahead struct {
	src []byte
	pos int
}

func (p *tsLookahead) next() (tsToken, bool) {
	tmp := tsScanner{src: p.src, pos: p.pos, trialDepth: 1}
	tok, err := tmp.nextToken()
	if err != nil {
		return tsToken{}, false
	}
	p.pos = tmp.pos
	return tok, true
}

func (s *tsScanner) tryScanJSX(ltPos int) bool {
	saved := s.save()
	s.pos = ltPos
	s.trialDepth++
	err := s.scanJSXElement()
	s.trialDepth--
	if err == nil {
		return true
	}
	s.restore(saved)
	return false
}

func (s *tsScanner) scanJSXElement() error {
	var elemStack []string
	if err := s.scanJSXOpeningTag(&elemStack); err != nil {
		return err
	}
	src := s.src
	n := len(src)
	for len(elemStack) > 0 {
		if s.pos >= n {
			return errJSXAbort
		}
		c := src[s.pos]
		if c == '}' || c == '>' {
			return errJSXAbort
		}
		if c == '{' {
			if err := s.scanJSXExprContainer(); err != nil {
				return err
			}
			continue
		}
		if c == '<' {
			if s.pos+1 < n && src[s.pos+1] == '/' {
				if err := s.scanJSXClosingTag(&elemStack); err != nil {
					return err
				}
			} else {
				if err := s.scanJSXOpeningTag(&elemStack); err != nil {
					return err
				}
			}
			continue
		}
		s.pos++
	}
	return nil
}

func (s *tsScanner) scanJSXExprContainer() error {
	openPos := s.pos
	s.pos++ // skip '{'
	s.stack = append(s.stack, bracketFrame{
		open:          '{',
		pos:           openPos,
		isJSXExpr:     true,
		prevInType:    s.inType,
		prevTypeAngle: s.typeAngleDepth,
		prevTypeBody:  s.typeBody,
		ternaryDepth:  s.ternaryDepth,
		prevStmtStart: s.stmtStart,
	})
	s.inType = false
	s.typeAngleDepth = 0
	s.typeBody = false
	s.ternaryDepth = 0
	s.regexAllowed = true
	s.stmtStart = false
	s.prev = tsToken{kind: tokLBrace, start: openPos, end: openPos + 1}
	return s.scanCode(true)
}

func (s *tsScanner) scanJSXOpeningTag(elemStack *[]string) error {
	src := s.src
	n := len(src)
	if s.pos >= n || src[s.pos] != '<' {
		return errJSXAbort
	}
	s.pos++
	if _, err := s.skipTrivia(); err != nil {
		return errJSXAbort
	}
	if s.pos < n && src[s.pos] == '>' {
		s.pos++
		*elemStack = append(*elemStack, "")
		return nil
	}
	tagName, ok := s.readJSXTagName()
	if !ok {
		return errJSXAbort
	}
	if _, err := s.skipTrivia(); err != nil {
		return errJSXAbort
	}
	if s.pos < n && src[s.pos] == '<' {
		if err := s.scanJSXTypeArguments(); err != nil {
			return err
		}
	}
	for {
		if _, err := s.skipTrivia(); err != nil {
			return errJSXAbort
		}
		if s.pos >= n {
			return errJSXAbort
		}
		c := src[s.pos]
		if c == '>' {
			s.pos++
			*elemStack = append(*elemStack, tagName)
			return nil
		}
		if c == '/' {
			if s.pos+1 < n && src[s.pos+1] == '>' {
				s.pos += 2
				return nil
			}
			return errJSXAbort
		}
		if c == '{' {
			if err := s.scanJSXExprContainer(); err != nil {
				return err
			}
			continue
		}
		if !s.readJSXAttrName() {
			return errJSXAbort
		}
		if _, err := s.skipTrivia(); err != nil {
			return errJSXAbort
		}
		if s.pos < n && src[s.pos] == '=' {
			s.pos++
			if _, err := s.skipTrivia(); err != nil {
				return errJSXAbort
			}
			if s.pos >= n {
				return errJSXAbort
			}
			vc := src[s.pos]
			if vc == '"' || vc == '\'' {
				s.pos++
				for s.pos < n && src[s.pos] != vc {
					s.pos++
				}
				if s.pos >= n {
					return errJSXAbort
				}
				s.pos++
			} else if vc == '{' {
				if err := s.scanJSXExprContainer(); err != nil {
					return err
				}
			} else if vc == '<' {
				if err := s.scanJSXElement(); err != nil {
					return err
				}
			} else {
				return errJSXAbort
			}
		}
	}
}

func (s *tsScanner) scanJSXClosingTag(elemStack *[]string) error {
	src := s.src
	n := len(src)
	if s.pos+1 >= n || src[s.pos] != '<' || src[s.pos+1] != '/' {
		return errJSXAbort
	}
	s.pos += 2
	if _, err := s.skipTrivia(); err != nil {
		return errJSXAbort
	}
	want := (*elemStack)[len(*elemStack)-1]
	if want == "" {
		if s.pos >= n || src[s.pos] != '>' {
			return errJSXAbort
		}
		s.pos++
		*elemStack = (*elemStack)[:len(*elemStack)-1]
		return nil
	}
	got, ok := s.readJSXTagName()
	if !ok || got != want {
		return errJSXAbort
	}
	if _, err := s.skipTrivia(); err != nil {
		return errJSXAbort
	}
	if s.pos >= n || src[s.pos] != '>' {
		return errJSXAbort
	}
	s.pos++
	*elemStack = (*elemStack)[:len(*elemStack)-1]
	return nil
}

func (s *tsScanner) readJSXIdent() (string, bool) {
	if !isIdentStart(s.src, s.pos) {
		return "", false
	}
	start := s.pos
	src := s.src
	n := len(src)
	for s.pos < n {
		c := src[s.pos]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$' || c == '-' {
			s.pos++
		} else if c >= 0x80 {
			r, size := utf8.DecodeRune(src[s.pos:])
			if isUnicodeSpace(r) || r == '\u2028' || r == '\u2029' {
				break
			}
			s.pos += size
		} else {
			break
		}
	}
	return string(src[start:s.pos]), true
}

func (s *tsScanner) readJSXTagName() (string, bool) {
	first, ok := s.readJSXIdent()
	if !ok {
		return "", false
	}
	var b strings.Builder
	b.WriteString(first)
	src := s.src
	n := len(src)
	if s.pos < n && src[s.pos] == ':' {
		s.pos++
		rest, ok := s.readJSXIdent()
		if !ok {
			return "", false
		}
		b.WriteByte(':')
		b.WriteString(rest)
		return b.String(), true
	}
	for {
		save := s.pos
		if _, err := s.skipTrivia(); err != nil {
			s.pos = save
			break
		}
		if s.pos >= n || src[s.pos] != '.' {
			s.pos = save
			break
		}
		s.pos++
		if _, err := s.skipTrivia(); err != nil {
			return "", false
		}
		part, ok := s.readJSXIdent()
		if !ok {
			return "", false
		}
		b.WriteByte('.')
		b.WriteString(part)
	}
	return b.String(), true
}

func (s *tsScanner) readJSXAttrName() bool {
	if _, ok := s.readJSXIdent(); !ok {
		return false
	}
	if s.pos < len(s.src) && s.src[s.pos] == ':' {
		s.pos++
		if _, ok := s.readJSXIdent(); !ok {
			return false
		}
	}
	return true
}

func (s *tsScanner) scanJSXTypeArguments() error {
	if s.pos >= len(s.src) || s.src[s.pos] != '<' {
		return errJSXAbort
	}
	savedInType := s.inType
	savedAngle := s.typeAngleDepth
	s.inType = true
	s.typeAngleDepth = 1
	s.pos++
	depth := 1
	baseStack := len(s.stack)
	for depth > 0 {
		tok, err := s.nextToken()
		if err != nil || tok.kind == tokEOF {
			return errJSXAbort
		}
		s.checkForms(tok)
		switch tok.kind {
		case tokLT:
			if len(s.stack) == baseStack {
				depth++
				s.typeAngleDepth++
			}
		case tokGT:
			if len(s.stack) == baseStack {
				depth--
				s.typeAngleDepth--
				if depth == 0 {
					s.inType = savedInType
					s.typeAngleDepth = savedAngle
					return nil
				}
			}
		case tokLParen, tokLBracket, tokLBrace:
			s.advanceState(tok)
			continue
		case tokRParen, tokRBracket, tokRBrace:
			if len(s.stack) <= baseStack {
				return errJSXAbort
			}
			s.advanceState(tok)
			continue
		}
		s.prevPrev = s.prev
		s.prev = tok
	}
	s.inType = savedInType
	s.typeAngleDepth = savedAngle
	return nil
}

func (s *tsScanner) checkForms(tok tsToken) {
	if tok.kind != tokIdent || tok.propName {
		return
	}
	switch string(s.src[tok.start:tok.end]) {
	case "import":
		s.matchImport(tok)
	case "export":
		s.matchExport(tok)
	case "require":
		s.matchRequire(tok)
	case "new":
		s.matchNewURL(tok)
	case "mock":
		s.matchMockModule(tok)
	}
}

func (s *tsScanner) recordLiteral(lit tsToken, form string) {
	if lit.kind != tokString && lit.kind != tokNoSubTemplate {
		return
	}
	raw := s.src[lit.start:lit.end]
	var val string
	if lit.kind == tokString {
		val = decodeStringLiteral(raw)
	} else {
		val = decodeTemplateLiteral(raw)
	}
	if !isRelativeSpecifier(val) {
		return
	}
	if n := len(s.specs); n > 0 && s.specs[n-1].Start == lit.start && s.specs[n-1].End == lit.end {
		return
	}
	s.specs = append(s.specs, Specifier{
		Start: lit.start,
		End:   lit.end,
		Quote: lit.quote,
		Value: val,
		Text:  string(raw),
		Form:  form,
	})
}

func (s *tsScanner) matchImport(tok tsToken) {
	p := tsLookahead{src: s.src, pos: tok.end}
	t1, ok := p.next()
	if !ok {
		return
	}
	if t1.kind == tokString {
		s.recordLiteral(t1, "import")
		return
	}
	if t1.kind == tokLParen {
		arg, ok := p.next()
		if !ok || (arg.kind != tokString && arg.kind != tokNoSubTemplate) {
			return
		}
		after, ok := p.next()
		if !ok || (after.kind != tokRParen && after.kind != tokComma) {
			return
		}
		form := "import-call"
		if s.inType || s.typeAngleDepth > 0 {
			form = "import-type"
		}
		s.recordLiteral(arg, form)
		return
	}
	if t1.kind == tokDot || t1.kind == tokColon || t1.kind == tokSemi || t1.kind == tokEOF {
		return
	}

	cur := t1
	if cur.isIdentText(s.src, "type") || cur.isIdentText(s.src, "defer") {
		pSave := p
		t2, ok := p.next()
		if !ok {
			return
		}
		if (t2.kind == tokIdent || t2.kind == tokStar || t2.kind == tokLBrace) && !t2.isIdentText(s.src, "from") {
			cur = t2
		} else {
			p = pSave
		}
	}

	if cur.kind == tokIdent {
		pSave := p
		t2, ok := p.next()
		if ok && t2.kind == tokEq {
			req, ok := p.next()
			if ok && req.isIdentText(s.src, "require") {
				lp, ok := p.next()
				if ok && lp.kind == tokLParen {
					lit, ok := p.next()
					if ok && (lit.kind == tokString || lit.kind == tokNoSubTemplate) {
						rp, ok := p.next()
						if ok && rp.kind == tokRParen {
							s.recordLiteral(lit, "import-equals")
						}
					}
				}
			}
			return
		}
		p = pSave
	}

	if cur.kind == tokIdent {
		next, ok := p.next()
		if !ok {
			return
		}
		if next.isIdentText(s.src, "from") {
			lit, ok := p.next()
			if ok && lit.kind == tokString {
				s.recordLiteral(lit, "import")
			}
			return
		}
		if next.kind != tokComma {
			return
		}
		cur, ok = p.next()
		if !ok {
			return
		}
	}

	if cur.kind == tokStar {
		asTok, ok := p.next()
		if !ok || !asTok.isIdentText(s.src, "as") {
			return
		}
		nsTok, ok := p.next()
		if !ok || nsTok.kind != tokIdent {
			return
		}
		fromTok, ok := p.next()
		if !ok || !fromTok.isIdentText(s.src, "from") {
			return
		}
		lit, ok := p.next()
		if ok && lit.kind == tokString {
			s.recordLiteral(lit, "import")
		}
		return
	}

	if cur.kind == tokLBrace {
		if !skipBalancedBraces(&p) {
			return
		}
		fromTok, ok := p.next()
		if !ok || !fromTok.isIdentText(s.src, "from") {
			return
		}
		lit, ok := p.next()
		if ok && lit.kind == tokString {
			s.recordLiteral(lit, "import")
		}
	}
}

func (s *tsScanner) matchExport(tok tsToken) {
	p := tsLookahead{src: s.src, pos: tok.end}
	cur, ok := p.next()
	if !ok {
		return
	}
	if cur.isIdentText(s.src, "type") {
		cur, ok = p.next()
		if !ok {
			return
		}
	}
	if cur.kind == tokStar {
		next, ok := p.next()
		if !ok {
			return
		}
		if next.isIdentText(s.src, "as") {
			ns, ok := p.next()
			if !ok || (ns.kind != tokIdent && ns.kind != tokString) {
				return
			}
			next, ok = p.next()
			if !ok {
				return
			}
		}
		if !next.isIdentText(s.src, "from") {
			return
		}
		lit, ok := p.next()
		if ok && lit.kind == tokString {
			s.recordLiteral(lit, "export")
		}
		return
	}
	if cur.kind == tokLBrace {
		if !skipBalancedBraces(&p) {
			return
		}
		fromTok, ok := p.next()
		if !ok || !fromTok.isIdentText(s.src, "from") {
			return
		}
		lit, ok := p.next()
		if ok && lit.kind == tokString {
			s.recordLiteral(lit, "export")
		}
	}
}

func skipBalancedBraces(p *tsLookahead) bool {
	depth := 1
	for depth > 0 {
		t, ok := p.next()
		if !ok || t.kind == tokEOF {
			return false
		}
		if t.kind == tokLBrace {
			depth++
		} else if t.kind == tokRBrace {
			depth--
		}
	}
	return true
}

func (s *tsScanner) matchRequire(tok tsToken) {
	if s.prev.isWord(s.src, "new") || s.prev.isWord(s.src, "function") {
		return
	}
	p := tsLookahead{src: s.src, pos: tok.end}
	lp, ok := p.next()
	if !ok || lp.kind != tokLParen {
		return
	}
	arg, ok := p.next()
	if !ok || (arg.kind != tokString && arg.kind != tokNoSubTemplate) {
		return
	}
	after, ok := p.next()
	if !ok || (after.kind != tokRParen && after.kind != tokComma) {
		return
	}
	s.recordLiteral(arg, "require")
}

func (s *tsScanner) matchNewURL(tok tsToken) {
	p := tsLookahead{src: s.src, pos: tok.end}
	urlTok, ok := p.next()
	if !ok || !urlTok.isIdentText(s.src, "URL") {
		return
	}
	lp, ok := p.next()
	if !ok || lp.kind != tokLParen {
		return
	}
	arg1, ok := p.next()
	if !ok || (arg1.kind != tokString && arg1.kind != tokNoSubTemplate) {
		return
	}
	comma, ok := p.next()
	if !ok || comma.kind != tokComma {
		return
	}
	tImp, ok := p.next()
	if !ok || !tImp.isIdentText(s.src, "import") {
		return
	}
	tDot1, ok := p.next()
	if !ok || tDot1.kind != tokDot {
		return
	}
	tMeta, ok := p.next()
	if !ok || !tMeta.isIdentText(s.src, "meta") {
		return
	}
	tDot2, ok := p.next()
	if !ok || tDot2.kind != tokDot {
		return
	}
	tURL, ok := p.next()
	if !ok || !tURL.isIdentText(s.src, "url") {
		return
	}
	endTok, ok := p.next()
	if !ok {
		return
	}
	if endTok.kind == tokComma {
		endTok, ok = p.next()
		if !ok {
			return
		}
	}
	if endTok.kind != tokRParen {
		return
	}
	s.recordLiteral(arg1, "new-url")
}

func (s *tsScanner) matchMockModule(tok tsToken) {
	if s.prev.isWord(s.src, "new") || s.prev.isWord(s.src, "function") {
		return
	}
	p := tsLookahead{src: s.src, pos: tok.end}
	dot, ok := p.next()
	if !ok || dot.kind != tokDot {
		return
	}
	mod, ok := p.next()
	if !ok || !mod.isIdentText(s.src, "module") {
		return
	}
	lp, ok := p.next()
	if !ok || lp.kind != tokLParen {
		return
	}
	arg, ok := p.next()
	if !ok || (arg.kind != tokString && arg.kind != tokNoSubTemplate) {
		return
	}
	after, ok := p.next()
	if !ok || (after.kind != tokRParen && after.kind != tokComma) {
		return
	}
	s.recordLiteral(arg, "mock-module")
}

func (s *tsScanner) advanceState(tok tsToken) {
	prev := s.prev
	prevPrev := s.prevPrev

	if tok.isWord(s.src, "await") && prev.isWord(s.src, "for") {
		s.forAwait = true
	} else if tok.kind != tokLParen {
		s.forAwait = false
	}

	if s.inType && s.typeAngleDepth == 0 {
		switch tok.kind {
		case tokSemi:
			s.inType = false
		case tokEq:
			if !s.typeHead {
				s.inType = false
			}
		case tokComma:
			if len(s.stack) > 0 && s.stack[len(s.stack)-1].open == '(' && !s.stack[len(s.stack)-1].inParenOfType {
				s.inType = false
			} else if len(s.stack) == 0 {
				s.inType = false
			}
		case tokIdent:
			if tok.newLine && !s.typeBody && prev.kind != tokOtherPunct && prev.kind != tokColon &&
				prev.kind != tokEq && prev.kind != tokArrow && prev.kind != tokComma &&
				prev.kind != tokQuestion && !prev.isWord(s.src, "extends") && !prev.isWord(s.src, "typeof") &&
				!prev.isWord(s.src, "keyof") && !prev.isWord(s.src, "readonly") && !prev.isWord(s.src, "infer") &&
				!prev.isWord(s.src, "as") && !prev.isWord(s.src, "satisfies") &&
				!tok.isWord(s.src, "extends") && !tok.isWord(s.src, "is") {
				if isStatementStartKeyword(s.src, tok) {
					s.inType = false
				}
			}
		}
	}

	switch tok.kind {
	case tokLParen:
		parenHead := s.forAwait ||
			prev.isWord(s.src, "if") ||
			prev.isWord(s.src, "for") ||
			prev.isWord(s.src, "while") ||
			prev.isWord(s.src, "with")
		s.forAwait = false
		s.stack = append(s.stack, bracketFrame{
			open:          '(',
			pos:           tok.start,
			parenHead:     parenHead,
			prevInType:    s.inType,
			prevTypeAngle: s.typeAngleDepth,
			prevTypeBody:  s.typeBody,
			ternaryDepth:  s.ternaryDepth,
			prevStmtStart: s.stmtStart,
			inParenOfType: s.inType,
		})
		s.ternaryDepth = 0
		if !s.inType {
			s.typeAngleDepth = 0
			s.typeBody = false
		}
		s.regexAllowed = true
		s.stmtStart = false

	case tokRParen:
		if len(s.stack) > 0 && s.stack[len(s.stack)-1].open == '(' {
			frame := s.stack[len(s.stack)-1]
			s.stack = s.stack[:len(s.stack)-1]
			s.regexAllowed = frame.parenHead
			s.inType = frame.prevInType
			s.typeAngleDepth = frame.prevTypeAngle
			s.typeBody = frame.prevTypeBody
			s.ternaryDepth = frame.ternaryDepth
			s.stmtStart = frame.parenHead
		} else {
			s.regexAllowed = false
			s.stmtStart = false
		}

	case tokLBracket:
		s.stack = append(s.stack, bracketFrame{
			open:          '[',
			pos:           tok.start,
			prevInType:    s.inType,
			prevTypeAngle: s.typeAngleDepth,
			prevTypeBody:  s.typeBody,
			ternaryDepth:  s.ternaryDepth,
			prevStmtStart: s.stmtStart,
		})
		s.ternaryDepth = 0
		s.regexAllowed = true
		s.stmtStart = false

	case tokRBracket:
		if len(s.stack) > 0 && s.stack[len(s.stack)-1].open == '[' {
			frame := s.stack[len(s.stack)-1]
			s.stack = s.stack[:len(s.stack)-1]
			s.inType = frame.prevInType
			s.typeAngleDepth = frame.prevTypeAngle
			s.typeBody = frame.prevTypeBody
			s.ternaryDepth = frame.ternaryDepth
			s.stmtStart = false
		}
		s.regexAllowed = false

	case tokLBrace:
		braceBlock := s.isBraceBlock(prev, prevPrev)
		isClassBody := s.classHead
		isTypeBody := !isClassBody && (s.typeHead || s.inType)
		if isClassBody {
			s.inType = false
		}
		if s.inType && !s.typeHead && s.typeAngleDepth == 0 && prev.kind != tokEq && prev.kind != tokColon &&
			prev.kind != tokOtherPunct && prev.kind != tokArrow && prev.kind != tokComma &&
			prev.kind != tokLParen && prev.kind != tokLBracket && prev.kind != tokLT &&
			!prev.isWord(s.src, "extends") && !prev.isWord(s.src, "as") && !prev.isWord(s.src, "satisfies") {
			s.inType = false
			isTypeBody = false
			braceBlock = true
		}
		s.stack = append(s.stack, bracketFrame{
			open:           '{',
			pos:            tok.start,
			braceBlock:     braceBlock,
			prevInType:     s.inType,
			prevTypeAngle:  s.typeAngleDepth,
			prevTypeBody:   s.typeBody,
			ternaryDepth:   s.ternaryDepth,
			prevStmtStart:  s.stmtStart,
			typeBody:       isTypeBody,
			braceClassBody: isClassBody,
		})
		s.classHead = false
		s.typeHead = false
		s.ternaryDepth = 0
		s.typeAngleDepth = 0
		s.typeBody = isTypeBody
		s.inType = isTypeBody
		s.regexAllowed = true
		s.stmtStart = braceBlock

	case tokRBrace:
		if len(s.stack) > 0 && s.stack[len(s.stack)-1].open == '{' {
			frame := s.stack[len(s.stack)-1]
			s.stack = s.stack[:len(s.stack)-1]
			s.regexAllowed = frame.braceBlock
			s.inType = frame.prevInType
			s.typeAngleDepth = frame.prevTypeAngle
			s.typeBody = frame.prevTypeBody
			s.ternaryDepth = frame.ternaryDepth
			s.stmtStart = frame.braceBlock || frame.braceClassBody
		} else {
			s.regexAllowed = false
			s.stmtStart = false
		}

	case tokTemplateHead, tokTemplateMiddle:
		s.inType = false
		s.typeAngleDepth = 0
		s.typeBody = false
		s.ternaryDepth = 0
		s.regexAllowed = true
		s.stmtStart = false

	case tokTemplateTail, tokNoSubTemplate, tokString, tokNumber, tokRegex:
		s.regexAllowed = false
		s.stmtStart = false

	case tokQuestion:
		if !s.inType && !s.isOptionalMarker(tok.end) {
			s.ternaryDepth++
		}
		s.regexAllowed = true
		s.stmtStart = false

	case tokColon:
		if s.ternaryDepth > 0 && !s.inType {
			s.ternaryDepth--
		} else if !s.inType && s.isTypeAnnotationColon(prev) {
			s.inType = true
		}
		s.regexAllowed = true
		s.stmtStart = false

	case tokArrow:
		if s.inType && prev.kind != tokRParen && !s.isInsideTypeContext() {
			s.inType = false
		}
		s.regexAllowed = true
		s.stmtStart = false

	case tokEq:
		if s.typeHead {
			s.typeHead = false
			s.inType = true
		}
		s.regexAllowed = true
		s.stmtStart = false

	case tokLT:
		if s.inType || s.typeHead || s.classHead || s.typeAngleDepth > 0 ||
			(!s.regexAllowed && s.looksLikeGenericCallTypeArgs(tok.end)) {
			s.typeAngleDepth++
		}
		s.regexAllowed = true
		s.stmtStart = false
	case tokGT:
		if s.typeAngleDepth > 0 {
			s.typeAngleDepth--
		}
		s.regexAllowed = true
		s.stmtStart = false

	case tokSemi:
		s.classHead = false
		s.typeHead = false
		s.inType = false
		s.typeAngleDepth = 0
		s.ternaryDepth = 0
		s.regexAllowed = true
		s.stmtStart = true

	case tokBang, tokPlusPlus, tokMinusMinus:
		s.stmtStart = false

	case tokIdent:
		if !tok.propName {
			word := string(s.src[tok.start:tok.end])
			switch word {
			case "class":
				s.classHead = true
			case "implements":
				if s.classHead {
					s.inType = true
				}
			case "interface":
				if s.stmtStart || prev.isWord(s.src, "export") || prev.isWord(s.src, "declare") {
					s.typeHead = true
				}
			case "type":
				if (s.stmtStart || prev.isWord(s.src, "export") || prev.isWord(s.src, "declare")) && s.looksLikeTypeAlias(tok.end) {
					s.typeHead = true
				}
			case "as", "satisfies":
				if !s.inType && prev.kind != tokStar && !s.isImportExportAs() {
					s.inType = true
				}
			}
			s.regexAllowed = isExpressionKeyword(word)
			s.stmtStart = word == "else" || word == "do" || word == "try" || word == "finally" || word == "export" || word == "default"
		} else {
			s.regexAllowed = false
			s.stmtStart = false
		}

	default:
		s.regexAllowed = tok.kind != tokDot && tok.kind != tokQuestionDot
		s.stmtStart = false
	}

	s.prevPrev = prev
	s.prev = tok
}

func (s *tsScanner) isBraceBlock(prev, prevPrev tsToken) bool {
	if s.classHead || s.typeHead || s.stmtStart {
		return true
	}
	switch prev.kind {
	case tokEOF, tokSemi, tokRParen, tokArrow, tokRBrace:
		return true
	case tokLBrace, tokColon:
		return len(s.stack) == 0 || s.stack[len(s.stack)-1].braceBlock
	case tokIdent:
		if prev.propName {
			return false
		}
		switch string(s.src[prev.start:prev.end]) {
		case "else", "try", "finally", "catch", "do", "static", "get", "set":
			return true
		}
		return prevPrev.isWord(s.src, "class") || prevPrev.isWord(s.src, "extends") ||
			prevPrev.isWord(s.src, "implements") || prevPrev.isWord(s.src, "namespace") ||
			prevPrev.isWord(s.src, "module") || prevPrev.isWord(s.src, "enum") ||
			prevPrev.isWord(s.src, "interface")
	default:
		return false
	}
}

func (s *tsScanner) isOptionalMarker(afterQ int) bool {
	p := tsLookahead{src: s.src, pos: afterQ}
	next, ok := p.next()
	if !ok {
		return false
	}
	return next.kind == tokColon || next.kind == tokComma || next.kind == tokRParen || next.kind == tokEq || next.kind == tokSemi
}

func (s *tsScanner) isTypeAnnotationColon(prev tsToken) bool {
	if len(s.stack) > 0 {
		top := s.stack[len(s.stack)-1]
		if top.open == '{' && !top.braceBlock && !top.typeBody && !top.braceClassBody {
			return false
		}
	}
	if prev.isWord(s.src, "default") {
		return false
	}
	if prev.kind == tokRParen || prev.kind == tokQuestion || prev.kind == tokRBracket || prev.kind == tokRBrace {
		return true
	}
	if prev.kind == tokIdent {
		if len(s.stack) > 0 {
			top := s.stack[len(s.stack)-1]
			if top.open == '(' || top.typeBody || top.braceClassBody {
				return true
			}
		}
		if s.prevPrev.isWord(s.src, "const") || s.prevPrev.isWord(s.src, "let") || s.prevPrev.isWord(s.src, "var") {
			return true
		}
	}
	return false
}

func (s *tsScanner) isInsideTypeContext() bool {
	for i := len(s.stack) - 1; i >= 0; i-- {
		if s.stack[i].typeBody || s.stack[i].inParenOfType {
			return true
		}
	}
	return false
}

func (s *tsScanner) looksLikeTypeAlias(afterType int) bool {
	p := tsLookahead{src: s.src, pos: afterType}
	name, ok := p.next()
	if !ok || name.kind != tokIdent {
		return false
	}
	next, ok := p.next()
	if !ok {
		return false
	}
	return next.kind == tokEq || next.kind == tokLT
}

func (s *tsScanner) looksLikeGenericCallTypeArgs(afterLT int) bool {
	tmp := tsScanner{src: s.src, pos: afterLT, inType: true, typeAngleDepth: 1, trialDepth: 1}
	angleDepth := 1
	bracketDepth := 0
	for angleDepth > 0 {
		tok, err := tmp.nextToken()
		if err != nil || tok.kind == tokEOF {
			return false
		}
		switch tok.kind {
		case tokLParen, tokLBracket, tokLBrace:
			bracketDepth++
		case tokRParen, tokRBracket, tokRBrace:
			if bracketDepth == 0 {
				return false
			}
			bracketDepth--
		case tokLT:
			if bracketDepth == 0 {
				angleDepth++
				tmp.typeAngleDepth++
			}
		case tokGT:
			if bracketDepth == 0 {
				angleDepth--
				tmp.typeAngleDepth--
			}
		case tokSemi:
			if bracketDepth == 0 {
				return false
			}
		case tokOtherPunct:
			if bracketDepth == 0 {
				raw := string(s.src[tok.start:tok.end])
				if raw != "|" && raw != "&" && raw != "-" {
					return false
				}
			}
		}
	}
	next, err := tmp.nextToken()
	if err != nil {
		return false
	}
	return next.kind == tokLParen || next.kind == tokNoSubTemplate || next.kind == tokTemplateHead
}

func (s *tsScanner) isImportExportAs() bool {
	return len(s.stack) == 1 && s.stack[0].open == '{' && !s.stack[0].braceBlock
}

func isExpressionKeyword(word string) bool {
	switch word {
	case "return", "throw", "typeof", "void", "yield", "await", "delete",
		"in", "instanceof", "new", "do", "else", "case", "break", "continue", "debugger":
		return true
	}
	return false
}

func isStatementStartKeyword(src []byte, tok tsToken) bool {
	if tok.kind != tokIdent || tok.propName {
		return false
	}
	switch string(src[tok.start:tok.end]) {
	case "const", "let", "var", "function", "class", "import", "export", "return",
		"if", "for", "while", "switch", "try", "throw", "async", "declare", "interface", "type", "enum":
		return true
	}
	return false
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func hexVal(c byte) (rune, bool) {
	switch {
	case c >= '0' && c <= '9':
		return rune(c - '0'), true
	case c >= 'a' && c <= 'f':
		return rune(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return rune(c-'A') + 10, true
	default:
		return 0, false
	}
}

func decodeStringLiteral(raw []byte) string {
	if len(raw) < 2 {
		return ""
	}
	return decodeJSStringBody(raw[1:len(raw)-1], false)
}

func decodeTemplateLiteral(raw []byte) string {
	if len(raw) < 2 {
		return ""
	}
	return decodeJSStringBody(raw[1:len(raw)-1], true)
}

func decodeJSStringBody(body []byte, isTemplate bool) string {
	var b strings.Builder
	b.Grow(len(body))
	n := len(body)
	for i := 0; i < n; {
		c := body[i]
		if isTemplate && c == '\r' {
			b.WriteByte('\n')
			i++
			if i < n && body[i] == '\n' {
				i++
			}
			continue
		}
		if c != '\\' {
			b.WriteByte(c)
			i++
			continue
		}
		i++
		if i >= n {
			break
		}
		esc := body[i]
		i++
		switch esc {
		case '\n':
		case '\r':
			if i < n && body[i] == '\n' {
				i++
			}
		case 0xE2:
			if i+1 < n && body[i] == 0x80 && (body[i+1] == 0xA8 || body[i+1] == 0xA9) {
				i += 2
			} else {
				b.WriteByte(esc)
			}
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'v':
			b.WriteByte('\v')
		case '0':
			if !isTemplate && i < n && body[i] >= '0' && body[i] <= '7' {
				v := 0
				for range 2 {
					if i >= n || body[i] < '0' || body[i] > '7' {
						break
					}
					nv := v*8 + int(body[i]-'0')
					if nv > 255 {
						break
					}
					v = nv
					i++
				}
				b.WriteRune(rune(v))
			} else {
				b.WriteByte(0)
			}
		case '1', '2', '3', '4', '5', '6', '7':
			if !isTemplate {
				v := int(esc - '0')
				for range 2 {
					if i >= n || body[i] < '0' || body[i] > '7' {
						break
					}
					nv := v*8 + int(body[i]-'0')
					if nv > 255 {
						break
					}
					v = nv
					i++
				}
				b.WriteRune(rune(v))
			} else {
				b.WriteByte(esc)
			}
		case 'x':
			if i+1 < n {
				h1, ok1 := hexVal(body[i])
				h2, ok2 := hexVal(body[i+1])
				if ok1 && ok2 {
					b.WriteRune(h1<<4 | h2)
					i += 2
					continue
				}
			}
			b.WriteByte('x')
		case 'u':
			if i < n && body[i] == '{' {
				j := i + 1
				var cp rune
				ok := false
				for j < n && body[j] != '}' {
					hv, hok := hexVal(body[j])
					if !hok {
						ok = false
						break
					}
					cp = cp<<4 | hv
					ok = true
					j++
				}
				if ok && j < n && body[j] == '}' {
					b.WriteRune(cp)
					i = j + 1
					continue
				}
			} else if i+3 < n {
				r1, ok1 := parseHex4(body[i : i+4])
				if ok1 {
					i += 4
					if r1 >= 0xD800 && r1 <= 0xDBFF && i+5 < n && body[i] == '\\' && body[i+1] == 'u' {
						if r2, ok2 := parseHex4(body[i+2 : i+6]); ok2 && r2 >= 0xDC00 && r2 <= 0xDFFF {
							b.WriteRune(utf16.DecodeRune(r1, r2))
							i += 6
							continue
						}
					}
					b.WriteRune(r1)
					continue
				}
			}
			b.WriteByte('u')
		default:
			b.WriteByte(esc)
		}
	}
	return b.String()
}

func parseHex4(b []byte) (rune, bool) {
	var r rune
	for i := range 4 {
		h, ok := hexVal(b[i])
		if !ok {
			return 0, false
		}
		r = r<<4 | h
	}
	return r, true
}

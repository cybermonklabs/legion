package transform

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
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
	s := newTSScanner(path, src)
	if err := s.scan(); err != nil {
		return nil, err
	}
	// A matcher may record a call's argument before the import types in the call's type
	// arguments (require<typeof import("./a")>("./b")), and two matchers may record one
	// literal: the specifiers go out in source order, each once.
	slices.SortStableFunc(s.specs, func(a, b Specifier) int { return cmp.Compare(a.Start, b.Start) })
	return slices.CompactFunc(s.specs, func(a, b Specifier) bool { return a.Start == b.Start && a.End == b.End }), nil
}

func newTSScanner(path string, src []byte) *tsScanner {
	return &tsScanner{
		tsState: tsState{regexAllowed: true, stmtStart: true},
		path:    path,
		src:     src,
		jsx:     isJSXPath(path),
		js:      isJSPath(path),
	}
}

func isJSXPath(path string) bool {
	return strings.HasSuffix(path, ".tsx") || isJSPath(path)
}

// isJSPath reports whether path is a JavaScript file, in which TypeScript reads no type arguments
// in an expression.
func isJSPath(path string) bool {
	return strings.HasSuffix(path, ".jsx") ||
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
	open             byte // '(', '[', '{', '$' (for ${)
	pos              int  // byte offset of opening delimiter
	parenHead        bool // for '(': opened after if/for/while/with or 'for await'
	fnParams         bool // for '(': opened the parameters of a function expression
	braceBlock       bool // for '{': opened a block rather than an object literal
	exprBody         bool // for '{': opened the body of a function or class expression
	isJSXExpr        bool // for '{': opened inside JSX
	typeBody         bool // interface / type-literal body
	prevTernaryDepth int  // saved outer ternaryDepth
	prevInType       bool // saved outer inType
	prevTypeAngle    int  // saved outer typeAngleDepth
	prevStmtStart    bool // saved outer stmtStart
	prevClassHead    bool // saved outer classHead
	prevClassExpr    bool // saved outer classExpr
	prevTypeHead     bool // saved outer typeHead
	inParenOfType    bool // '(' inside a type expression
	braceClassBody   bool // '{' opened a class body
}

// tsState is the scanner's position and the state it reads the next token in, which a trial
// scan of JSX saves and restores.
type tsState struct {
	pos            int
	regexAllowed   bool
	stmtStart      bool
	inType         bool
	typeExpr       bool // the type read at its level is that of an as or satisfies expression
	condPending    int  // conditional types of that type whose extends is read and ? is not
	condOpen       int  // conditional types of that type whose ? is read and : is not
	typeAngleDepth int
	classHead      bool
	classExpr      bool // the class whose head is read is a class expression
	nsHead         bool // a namespace's or module's name is read, up to its body's "{"
	decorDepth     int  // 1 + the bracket depth of the decorators read before a class or member, or 0
	decorExpr      bool // those decorators were read where an operand goes
	operandAngle   int  // 1 + the bracket depth of a "<" read where an operand goes, or 0
	memberStar     int  // end of the * that starts a generator member, or 0
	fnHead         bool // a function's head is read, up to its parameters' "("
	fnExpr         bool // that function is an expression
	fnBody         bool // a function expression's parameters are read, and its body's "{" is not
	declEnd        int  // end of the token that ends the import or export declaration read
	attrsAt        int  // 1 + the offset of the "{" of that declaration's import attributes, or 0
	typeHead       bool
	forAwait       bool
	prev           tsToken
	prevPrev       tsToken
	ternaryDepth   int
}

type scannerState struct {
	tsState
	specLen  int
	stackLen int
}

type tsScanner struct {
	tsState
	path       string
	src        []byte
	jsx        bool
	js         bool
	specs      []Specifier
	stack      []bracketFrame
	trialDepth int
	// jsxFailed holds the offset of each "<" whose JSX trial failed, which a restore keeps, so
	// that no "<" starts a second failed trial; jsxTrials counts the trials started.
	jsxFailed map[int]bool
	jsxTrials int
}

func (s *tsScanner) save() scannerState {
	return scannerState{s.tsState, len(s.specs), len(s.stack)}
}

func (s *tsScanner) restore(st scannerState) {
	s.tsState = st.tsState
	s.specs = s.specs[:st.specLen]
	s.stack = s.stack[:st.stackLen]
}

// push opens the bracket frame f, saving in it the outer state its closing bracket restores. A
// class's, an interface's or a type alias's head goes on after a bracket in it, which it does
// not hold the body of.
func (s *tsScanner) push(f bracketFrame) {
	f.prevInType = s.inType
	f.prevTypeAngle = s.typeAngleDepth
	f.prevTernaryDepth = s.ternaryDepth
	f.prevStmtStart = s.stmtStart
	f.prevClassHead = s.classHead
	f.prevClassExpr = s.classExpr
	f.prevTypeHead = s.typeHead
	s.classHead = false
	s.classExpr = false
	s.typeHead = false
	s.stack = append(s.stack, f)
}

// pop closes the innermost bracket frame and restores the outer state it saved; each caller sets
// regexAllowed and stmtStart itself.
func (s *tsScanner) pop() bracketFrame {
	f := s.stack[len(s.stack)-1]
	s.stack = s.stack[:len(s.stack)-1]
	s.inType = f.prevInType
	s.typeAngleDepth = f.prevTypeAngle
	s.ternaryDepth = f.prevTernaryDepth
	s.classHead = f.prevClassHead
	s.classExpr = f.prevClassExpr
	s.typeHead = f.prevTypeHead
	return f
}

// unterminated is the refusal of what, a comment or token starting at start that does not end;
// inside a trial scan of JSX it aborts the trial instead.
func (s *tsScanner) unterminated(start int, what string) error {
	if s.trialDepth > 0 {
		return errJSXAbort
	}
	return s.refuseAt(start, "unterminated "+what)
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
		switch src[i] {
		case '\n':
			line++
		case '\r':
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

		// Try JSX on '<' in JSX-capable files where an expression can start, which no type is.
		if tok.kind == tokLT && s.jsx && s.regexAllowed && !s.inType && s.typeAngleDepth == 0 {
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
			s.stmtStart = s.pop().prevStmtStart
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
					return false, s.unterminated(start, "block comment")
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

// isUnicodeSpace reports whether r, a rune of U+0080 or above, is white space on a line, as
// TypeScript 5.9.3's isWhiteSpaceSingleLine reads it.
func isUnicodeSpace(r rune) bool {
	switch {
	case r == '\u0085', r == '\u00A0', r == '\u1680', r >= '\u2000' && r <= '\u200B',
		r == '\u202F', r == '\u205F', r == '\u3000', r == '\uFEFF':
		return true
	}
	return false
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
	if newline {
		s.endTypeAtLineBreak()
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
		s.stmtStart = s.pop().prevStmtStart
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
			return tsToken{}, s.unterminated(start, "string literal")
		}
		s.pos++
	}
	return tsToken{}, s.unterminated(start, "string literal")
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
			s.push(bracketFrame{open: '$', pos: subPos})
			kind := tokTemplateHead
			if !isStart {
				kind = tokTemplateMiddle
			}
			return tsToken{kind: kind, start: start, end: s.pos, quote: '`', newLine: newline}, nil
		}
		s.pos++
	}
	return tsToken{}, s.unterminated(start, "template literal")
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
			for s.pos < n {
				if _, hex := hexVal(src[s.pos]); !hex && src[s.pos] != '_' {
					break
				}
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
		// In a type, and where type arguments start with a function type's own type
		// parameters (f<<T>() => T>()), "<<" is two "<", as TypeScript reads it again
		// (reScanLessThanToken).
		switch {
		case s.pos < n && src[s.pos] == '=':
			s.pos++
		case s.pos < n && src[s.pos] == '<' && !s.inType && s.typeAngleDepth == 0 &&
			(s.regexAllowed || s.js || !s.looksLikeGenericCallTypeArgs(s.pos)):
			s.pos++
			if s.pos < n && src[s.pos] == '=' {
				s.pos++
			}
		default:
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
	tmp := tsScanner{tsState: tsState{pos: p.pos}, src: p.src, trialDepth: 1}
	tok, err := tmp.nextToken()
	if err != nil {
		return tsToken{}, false
	}
	p.pos = tmp.pos
	return tok, true
}

func (s *tsScanner) tryScanJSX(ltPos int) bool {
	// A "<" whose trial failed is read as an operator again with no second trial: so each "<"
	// starts at most one failed trial, and nested malformed JSX costs one trial per "<" rather
	// than one for each way the scan comes back to it.
	if s.jsxFailed[ltPos] {
		return false
	}
	s.jsxTrials++
	saved := s.save()
	s.pos = ltPos
	s.trialDepth++
	err := s.scanJSXElement()
	s.trialDepth--
	if err == nil {
		return true
	}
	s.restore(saved)
	if s.jsxFailed == nil {
		s.jsxFailed = map[int]bool{}
	}
	s.jsxFailed[ltPos] = true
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
	s.push(bracketFrame{open: '{', pos: openPos, isJSXExpr: true})
	s.inType = false
	s.typeAngleDepth = 0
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
			// TypeScript reads "/" and ">" as two tokens, with trivia between them: <a / >.
			s.pos++
			if _, err := s.skipTrivia(); err != nil {
				return errJSXAbort
			}
			if s.pos < n && src[s.pos] == '>' {
				s.pos++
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
			switch vc := src[s.pos]; vc {
			case '"', '\'':
				s.pos++
				for s.pos < n && src[s.pos] != vc {
					s.pos++
				}
				if s.pos >= n {
					return errJSXAbort
				}
				s.pos++
			case '{':
				if err := s.scanJSXExprContainer(); err != nil {
					return err
				}
			case '<':
				if err := s.scanJSXElement(); err != nil {
					return err
				}
			default:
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
	for {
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
	// A string or no-substitution template token holds both its quotes.
	val := decodeJSStringBody(raw[1:len(raw)-1], lit.kind == tokNoSubTemplate)
	if !isRelativeSpecifier(val) {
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

// recordCallArgument records the first argument of a call whose "(" p has read, where it is a
// string or a no-substitution template followed by ")" or ",".
func (s *tsScanner) recordCallArgument(p *tsLookahead, form string) {
	arg, ok := p.next()
	if !ok || (arg.kind != tokString && arg.kind != tokNoSubTemplate) {
		return
	}
	after, ok := p.next()
	if !ok || (after.kind != tokRParen && after.kind != tokComma) {
		return
	}
	s.recordLiteral(arg, form)
}

// recordFromLiteral records the string of `from "s"`, where those are the next two tokens of p.
func (s *tsScanner) recordFromLiteral(p *tsLookahead, form string) {
	from, ok := p.next()
	if !ok || !from.isIdentText(s.src, "from") {
		return
	}
	if lit, ok := p.next(); ok && lit.kind == tokString {
		s.recordModuleSpecifier(lit, form)
	}
}

// recordModuleSpecifier records lit, the module specifier of an import or export declaration,
// and notes where the declaration, so the statement, ends: at lit, or at the "}" that closes the
// "{" of the import attributes, with { … } or assert { … } on lit's line, which TypeScript 5.9.3
// reads as part of the declaration (tryParseImportAttributes, typescript.js:38641).
func (s *tsScanner) recordModuleSpecifier(lit tsToken, form string) {
	s.declEnd = lit.end
	p := tsLookahead{src: s.src, pos: lit.end}
	if kw, ok := p.next(); ok && !kw.newLine && (kw.isIdentText(s.src, "with") || kw.isIdentText(s.src, "assert")) {
		if lb, ok := p.next(); ok && lb.kind == tokLBrace {
			s.declEnd = 0
			s.attrsAt = lb.start + 1
		}
	}
	s.recordLiteral(lit, form)
}

// recordImportEquals records the string of `import n = require("s")`, where p has read the "=",
// and notes where the declaration ends: at that ")", or at the last name of `import n = a.b`.
func (s *tsScanner) recordImportEquals(p *tsLookahead) {
	name, ok := p.next()
	if !ok || name.kind != tokIdent {
		return
	}
	next, ok := p.next()
	if !ok {
		return
	}
	if next.kind == tokLParen && name.isIdentText(s.src, "require") {
		lit, ok := p.next()
		if !ok || (lit.kind != tokString && lit.kind != tokNoSubTemplate) {
			return
		}
		if rp, ok := p.next(); ok && rp.kind == tokRParen {
			s.declEnd = rp.end
			s.recordLiteral(lit, "import-equals")
		}
		return
	}
	end := name.end
	for next.kind == tokDot {
		part, ok := p.next()
		if !ok || part.kind != tokIdent {
			return
		}
		end = part.end
		if next, ok = p.next(); !ok {
			break
		}
	}
	s.declEnd = end
}

func (s *tsScanner) matchImport(tok tsToken) {
	p := tsLookahead{src: s.src, pos: tok.end}
	t1, ok := p.next()
	if !ok {
		return
	}
	if t1.kind == tokString {
		s.recordModuleSpecifier(t1, "import")
		return
	}
	if t1.kind == tokLParen {
		form := "import-call"
		if s.inType || s.typeAngleDepth > 0 {
			form = "import-type"
		}
		s.recordCallArgument(&p, form)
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
		if t2, ok := p.next(); ok && t2.kind == tokEq {
			s.recordImportEquals(&p)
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
				s.recordModuleSpecifier(lit, "import")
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
		s.recordFromLiteral(&p, "import")
		return
	}

	if cur.kind == tokLBrace {
		if !skipBalancedBraces(&p) {
			return
		}
		s.recordFromLiteral(&p, "import")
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
			s.recordModuleSpecifier(lit, "export")
		}
		return
	}
	if cur.kind == tokLBrace {
		if !skipBalancedBraces(&p) {
			return
		}
		s.recordFromLiteral(&p, "export")
	}
}

func skipBalancedBraces(p *tsLookahead) bool {
	depth := 1
	for depth > 0 {
		t, ok := p.next()
		if !ok || t.kind == tokEOF {
			return false
		}
		switch t.kind {
		case tokLBrace:
			depth++
		case tokRBrace:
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
	if !s.callParen(&p) {
		return
	}
	s.recordCallArgument(&p, "require")
}

func (s *tsScanner) matchNewURL(tok tsToken) {
	p := tsLookahead{src: s.src, pos: tok.end}
	urlTok, ok := p.next()
	if !ok || !urlTok.isIdentText(s.src, "URL") {
		return
	}
	if !s.callParen(&p) {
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
	if !s.callParen(&p) {
		return
	}
	s.recordCallArgument(&p, "mock-module")
}

// callParen reads with p the "(" of a call, after the type arguments a TypeScript file may give
// the callee first: require<T>("./a") calls require with "./a".
func (s *tsScanner) callParen(p *tsLookahead) bool {
	t, ok := p.next()
	if ok && t.kind == tokLT && !s.js {
		if t, ok = s.skipTypeArguments(t.end); ok {
			p.pos = t.end
		}
	}
	return ok && t.kind == tokLParen
}

func (s *tsScanner) advanceState(tok tsToken) {
	prev := s.prev
	prevPrev := s.prevPrev

	if tok.isWord(s.src, "await") && prev.isWord(s.src, "for") {
		s.forAwait = true
	} else if tok.kind != tokLParen {
		s.forAwait = false
	}

	// A function's head holds a "*", its name and its type parameters before the "(" of its
	// parameters, and only its return type comes between their ")" and its body's "{".
	if s.fnHead && !s.inAnyType() && tok.kind != tokIdent && tok.kind != tokStar && tok.kind != tokLT && tok.kind != tokGT && tok.kind != tokLParen {
		s.fnHead = false
	}
	if s.fnBody && !s.inType && tok.kind != tokColon && tok.kind != tokLBrace {
		s.fnBody = false
	}
	// A namespace's or module's name, dotted or a string, comes before its body's "{".
	if s.nsHead && tok.kind != tokIdent && tok.kind != tokDot && tok.kind != tokString && tok.kind != tokLBrace {
		s.nsHead = false
	}
	// Decorators, each an @ before a name, a member access or a call, come before a class or a
	// member at their bracket's depth.
	if s.decorDepth > 0 {
		depth := len(s.stack) + 1
		if depth < s.decorDepth || (depth == s.decorDepth && tok.kind != tokIdent && tok.kind != tokDot && tok.kind != tokLParen && !isDecoratorAt(s.src, tok)) {
			s.decorDepth = 0
		}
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
			// A "," ends a type that started in its bracket, which holds a list of parameters,
			// elements or properties rather than the type.
			if s.atTypeLevel() {
				s.inType = false
			}
		default:
			// An operator after a type, other than | and &, ends the type: the expression goes
			// on with it.
			if s.atTypeLevel() && completesType(s.src, prev) && s.isExpressionOperator(tok) {
				s.inType = false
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
		fnParams := false
		if !s.inAnyType() {
			fnParams = s.fnHead && s.fnExpr
			s.fnHead = false
		}
		// A "(" in a type, also in a type list, opens a parenthesized or function type.
		s.push(bracketFrame{open: '(', pos: tok.start, parenHead: parenHead, fnParams: fnParams, inParenOfType: s.inAnyType()})
		s.ternaryDepth = 0
		if !s.inAnyType() {
			s.typeAngleDepth = 0
		}
		s.regexAllowed = true
		s.stmtStart = false

	case tokRParen:
		if len(s.stack) > 0 && s.stack[len(s.stack)-1].open == '(' {
			frame := s.pop()
			s.regexAllowed = frame.parenHead
			s.stmtStart = frame.parenHead
			if frame.fnParams {
				s.fnBody = true
			}
		} else {
			s.regexAllowed = false
			s.stmtStart = false
		}

	case tokLBracket:
		s.push(bracketFrame{open: '[', pos: tok.start})
		s.ternaryDepth = 0
		s.regexAllowed = true
		s.stmtStart = false

	case tokRBracket:
		if len(s.stack) > 0 && s.stack[len(s.stack)-1].open == '[' {
			s.pop()
			s.stmtStart = false
		}
		s.regexAllowed = false

	case tokLBrace:
		// A "{" in a type list of a class's, an interface's or a type alias's head opens an
		// object type, not the body.
		braceBlock := s.isBraceBlock(prev, prevPrev)
		isClassBody := s.classHead && s.typeAngleDepth == 0
		isTypeBody := !isClassBody && (s.typeHead || s.inAnyType())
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
		exprBody := (isClassBody && s.classExpr) || (s.fnBody && !isTypeBody)
		if !isTypeBody {
			s.fnBody = false
		}
		if s.typeAngleDepth == 0 {
			s.classHead = false
			s.classExpr = false
			s.nsHead = false
			s.typeHead = false
		}
		s.push(bracketFrame{open: '{', pos: tok.start, braceBlock: braceBlock, exprBody: exprBody, typeBody: isTypeBody, braceClassBody: isClassBody})
		s.ternaryDepth = 0
		s.typeAngleDepth = 0
		s.inType = isTypeBody
		s.regexAllowed = true
		s.stmtStart = braceBlock

	case tokRBrace:
		if len(s.stack) > 0 && s.stack[len(s.stack)-1].open == '{' {
			// The "}" of a function or class expression ends an expression, after which a "/"
			// divides; that of another block ends a statement.
			frame := s.pop()
			if frame.pos+1 == s.attrsAt {
				s.declEnd = tok.end
				s.attrsAt = 0
			}
			s.regexAllowed = frame.braceBlock && !frame.exprBody
			s.stmtStart = (frame.braceBlock || frame.braceClassBody) && !frame.exprBody
		} else {
			s.regexAllowed = false
			s.stmtStart = false
		}

	case tokTemplateHead, tokTemplateMiddle:
		// The substitution of a template literal type holds a type; that of a template, an
		// expression.
		if !s.inAnyType() {
			s.inType = false
			s.typeAngleDepth = 0
		}
		s.ternaryDepth = 0
		s.regexAllowed = true
		s.stmtStart = false

	case tokTemplateTail, tokNoSubTemplate, tokString, tokNumber, tokRegex:
		s.regexAllowed = false
		s.stmtStart = false

	case tokQuestion:
		switch {
		case s.atTypeLevel() && s.condPending > 0:
			// The ? of a conditional type.
			s.condPending--
			s.condOpen++
		case s.inType && !s.atTypeLevel(), s.isOptionalMarker(tok.end):
		default:
			// A ternary's ?, which ends a type before it.
			s.inType = false
			s.ternaryDepth++
		}
		s.regexAllowed = true
		s.stmtStart = false

	case tokColon:
		stmtStart := false
		switch {
		case s.atTypeLevel() && s.condOpen > 0:
			// The : of a conditional type.
			s.condOpen--
		case s.atTypeLevel() && s.ternaryDepth > 0:
			// A ternary's :, which ends the type before it.
			s.inType = false
			s.ternaryDepth--
		case s.inType && !s.atTypeLevel():
		case s.ternaryDepth > 0:
			s.ternaryDepth--
		case !s.inType && s.isTypeAnnotationColon(prev):
			s.enterType(false)
		default:
			// The : of a case, a label or a property, which ends a type before it; in a block a
			// statement follows it.
			s.inType = false
			stmtStart = len(s.stack) == 0 || s.stack[len(s.stack)-1].braceBlock
		}
		s.regexAllowed = true
		s.stmtStart = stmtStart

	case tokArrow:
		if s.inType && prev.kind != tokRParen && !s.isInsideTypeContext() {
			s.inType = false
		}
		s.regexAllowed = true
		s.stmtStart = false

	case tokEq:
		// The "=" of a type alias, not that of a default in its type parameters.
		if s.typeHead && s.typeAngleDepth == 0 {
			s.typeHead = false
			s.enterType(false)
		}
		s.regexAllowed = true
		s.stmtStart = false

	case tokLT:
		// Where an operand goes, a "<" opens a type assertion's type or a generic arrow's type
		// parameters: always in a TypeScript file, and where TypeScript's TSX lookahead says so
		// in a JSX-capable one (a "<" that opens JSX is read before this).
		operand := s.regexAllowed && !s.inType && s.typeAngleDepth == 0 && (!s.jsx || s.isTSXGenericArrow(tok.end))
		// TypeScript reads type parameters in every dialect: after a function's or a method's
		// name, and after the async of an arrow that its TSX lookahead takes in a JSX-capable
		// file. It reads type arguments in an expression only in a TypeScript file.
		params := s.fnHead || s.isMemberName(prev, prevPrev) ||
			(s.jsx && prev.isWord(s.src, "async") && !tok.newLine && s.isTSXGenericArrow(tok.end))
		if s.inType || s.typeHead || s.classHead || s.typeAngleDepth > 0 || operand || params ||
			(!s.regexAllowed && s.looksLikeGenericCallTypeArgs(tok.end)) {
			if operand {
				s.operandAngle = len(s.stack) + 1
			}
			s.typeAngleDepth++
		}
		s.regexAllowed = true
		s.stmtStart = false
	case tokGT:
		// A ">" that closes type arguments ends a type or a callee, after which a "/" divides;
		// one that closes a type assertion's type comes before its operand.
		closes := s.typeAngleDepth > 0
		operand := false
		if closes {
			s.typeAngleDepth--
			if s.typeAngleDepth == 0 && s.operandAngle == len(s.stack)+1 {
				operand = true
				s.operandAngle = 0
			}
		}
		s.regexAllowed = !closes || operand
		s.stmtStart = false
	case tokSemi:
		s.classHead = false
		s.classExpr = false
		s.typeHead = false
		s.inType = false
		s.typeAngleDepth = 0
		s.operandAngle = 0
		s.ternaryDepth = 0
		s.regexAllowed = true
		s.stmtStart = true

	case tokBang, tokPlusPlus, tokMinusMinus:
		s.stmtStart = false

	case tokStar:
		// The * of a generator member, whose name may come before type parameters.
		if s.startsMember(prev, tok) {
			s.memberStar = tok.end
		}
		s.regexAllowed = true
		s.stmtStart = false

	case tokIdent:
		if !tok.propName {
			word := string(s.src[tok.start:tok.end])
			regexAllowed := isExpressionKeyword(word)
			stmtStart := word == "else" || word == "do" || word == "try" || word == "finally" || word == "export"
			switch word {
			case "async":
				// The modifier of a function on its line: the function is read where async is.
				if s.isAsyncFunction(tok.end) {
					regexAllowed, stmtStart = s.regexAllowed, s.stmtStart
				}
			case "function", "class":
				// Read where an operand goes, it is an expression, whose "}" ends an expression;
				// after export default it is a declaration. A decorated class is read where its
				// first decorator is. In a type, as a member's name ({ class: a < b }), and
				// before a token no head begins with, the word is a name.
				if s.inAnyType() || s.startsMember(prev, tok) || !s.beginsHead(word, tok.end) {
					break
				}
				exportDefault := prev.isWord(s.src, "default") || (prev.isWord(s.src, "async") && prevPrev.isWord(s.src, "default"))
				expr := s.regexAllowed && !s.stmtStart && !exportDefault
				if word == "class" {
					if s.decorDepth == len(s.stack)+1 {
						expr = s.decorExpr
						s.decorDepth = 0
					}
					s.classHead = true
					s.classExpr = expr
				} else {
					s.fnHead = true
					s.fnExpr = expr
				}
			case "namespace", "module":
				// A declaration, where a name or a string follows on its line.
				s.nsHead = s.isModuleName(tok.end)
			case "implements":
				if s.classHead {
					s.enterType(false)
				}
			case "interface":
				// A declaration starts a statement, also on a line after one with no ";".
				if (s.stmtStart || tok.newLine || prev.isWord(s.src, "export") || prev.isWord(s.src, "declare") || prev.isWord(s.src, "default")) && s.nextIsName(tok.end) {
					s.typeHead = true
				}
			case "type":
				if (s.stmtStart || tok.newLine || prev.isWord(s.src, "export") || prev.isWord(s.src, "declare")) && s.looksLikeTypeAlias(tok.end) {
					s.typeHead = true
				}
			case "as", "satisfies":
				// It starts a type, also after the type of an as or satisfies before it.
				if (!s.inType || (s.atTypeLevel() && completesType(s.src, prev))) && prev.kind != tokStar && !s.isImportExportAs() {
					s.enterType(true)
				}
			case "extends":
				// At a type's level it starts a conditional type. In a conditional type's extends
				// clause, that of an infer is the infer's constraint (infer U extends B); elsewhere
				// TypeScript reads it as a conditional type's.
				if s.atTypeLevel() && (s.condPending == 0 || !prevPrev.isWord(s.src, "infer")) {
					s.condPending++
				}
			case "default":
				// After export, an expression follows, but for the declarations above; in a
				// switch, a ":".
				if prev.isWord(s.src, "export") {
					regexAllowed = true
				} else {
					stmtStart = true
				}
			case "of":
				// The of of a for head, after its binding, goes before an expression.
				regexAllowed = s.isForOf(prev)
			}
			s.regexAllowed = regexAllowed
			s.stmtStart = stmtStart
		} else {
			s.regexAllowed = false
			s.stmtStart = false
		}

	default:
		if s.decorDepth == 0 && isDecoratorAt(s.src, tok) {
			// The first of a run of decorators: the class after them is read where it is.
			s.decorDepth = len(s.stack) + 1
			s.decorExpr = s.regexAllowed && !s.stmtStart && !prev.isWord(s.src, "default")
		}
		s.regexAllowed = tok.kind != tokDot && tok.kind != tokQuestionDot
		s.stmtStart = false
	}

	// The token that ends an import or export declaration ends the statement.
	if tok.end == s.declEnd {
		s.regexAllowed = true
		s.stmtStart = true
	}

	s.prevPrev = prev
	s.prev = tok
}

func (s *tsScanner) isBraceBlock(prev, prevPrev tsToken) bool {
	// A "{" in a type list opens an object type.
	if s.typeAngleDepth > 0 {
		return false
	}
	if s.classHead || s.typeHead || s.nsHead || s.stmtStart {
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
			prevPrev.isWord(s.src, "implements") || prevPrev.isWord(s.src, "enum") ||
			prevPrev.isWord(s.src, "interface") || prevPrev.isWord(s.src, "declare")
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
		// In an object literal, only the ")" of a method's or an arrow's parameters comes before
		// the ":" of a type (its return type); every other ":" is a property's.
		if top.open == '{' && !top.braceBlock && !top.typeBody && !top.braceClassBody {
			return prev.kind == tokRParen
		}
	}
	if prev.isWord(s.src, "default") {
		return false
	}
	// A "!" before ":" is that of a definite assignment (let x!: T).
	if prev.kind == tokRParen || prev.kind == tokQuestion || prev.kind == tokRBracket || prev.kind == tokRBrace || prev.kind == tokBang {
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
		// In a block, a name after "," before ":" is a declarator of a declaration list
		// (let a: A, b: B).
		if s.prevPrev.kind == tokComma && (len(s.stack) == 0 || s.stack[len(s.stack)-1].braceBlock) {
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

// beginsHead reports whether the token after the class or function that ends at pos can begin
// its head: a name, "<", or a class's "{" or a function's "*" or "(". A ":", ",", "}", "?" or
// "=" after it makes the word a property's name.
func (s *tsScanner) beginsHead(word string, pos int) bool {
	p := tsLookahead{src: s.src, pos: pos}
	next, ok := p.next()
	if !ok {
		return false
	}
	switch next.kind {
	case tokIdent, tokLT:
		return true
	case tokLBrace:
		return word == "class"
	case tokStar, tokLParen:
		return word == "function"
	}
	return false
}

// isModuleName reports whether a name or a string follows the namespace or module that ends at
// pos on its line, so it declares one (TypeScript 5.9.3's
// nextTokenIsIdentifierOrStringLiteralOnSameLine).
func (s *tsScanner) isModuleName(pos int) bool {
	p := tsLookahead{src: s.src, pos: pos}
	name, ok := p.next()
	return ok && !name.newLine && (name.kind == tokIdent || name.kind == tokString)
}

// isDecoratorAt reports whether tok is the @ of a decorator.
func isDecoratorAt(src []byte, tok tsToken) bool {
	return tok.kind == tokOtherPunct && tok.end-tok.start == 1 && src[tok.start] == '@'
}

// nextIsName reports whether a name follows pos, as that of an interface declaration does.
func (s *tsScanner) nextIsName(pos int) bool {
	p := tsLookahead{src: s.src, pos: pos}
	name, ok := p.next()
	return ok && name.kind == tokIdent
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

// looksLikeGenericCallTypeArgs reports whether the "<" just before afterLT opens the type
// arguments of an expression, as TypeScript 5.9.3 reads them in a TypeScript file
// (parseTypeArgumentsInExpression, typescript.js:37000).
func (s *tsScanner) looksLikeGenericCallTypeArgs(afterLT int) bool {
	if s.js {
		return false
	}
	next, ok := s.skipTypeArguments(afterLT)
	return ok && canFollowTypeArguments(s.src, next)
}

// skipTypeArguments reads a type argument list from afterLT, just past its "<", to the ">" that
// closes it, and returns the token after that ">". ok is false where a token that no type
// argument list holds comes first, and where the ">" starts ">=", which TypeScript reads again
// as an operator.
func (s *tsScanner) skipTypeArguments(afterLT int) (tsToken, bool) {
	tmp := tsScanner{tsState: tsState{pos: afterLT, inType: true, typeAngleDepth: 1}, src: s.src, trialDepth: 1}
	angleDepth := 1
	bracketDepth := 0
	for angleDepth > 0 {
		tok, err := tmp.nextToken()
		if err != nil || tok.kind == tokEOF {
			return tsToken{}, false
		}
		switch tok.kind {
		case tokLParen, tokLBracket, tokLBrace:
			bracketDepth++
		case tokRParen, tokRBracket, tokRBrace:
			if bracketDepth == 0 {
				return tsToken{}, false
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
				return tsToken{}, false
			}
		case tokOtherPunct:
			if bracketDepth == 0 {
				raw := string(s.src[tok.start:tok.end])
				if raw != "|" && raw != "&" && raw != "-" {
					return tsToken{}, false
				}
			}
		}
	}
	if tmp.pos < len(s.src) && s.src[tmp.pos] == '=' {
		return tsToken{}, false
	}
	next, err := tmp.nextToken()
	if err != nil {
		return tsToken{}, false
	}
	return next, true
}

// canFollowTypeArguments reports whether next, the token after a type argument list, keeps the
// list one, as TypeScript 5.9.3 decides (canFollowTypeArgumentsInExpression, typescript.js:37015):
// a call's "(" or template does, as does a line break, a binary operator or a token that starts
// no expression; "<", ">", "+" and "-" do not.
func canFollowTypeArguments(src []byte, next tsToken) bool {
	switch next.kind {
	case tokLParen, tokNoSubTemplate, tokTemplateHead:
		return true
	case tokLT, tokGT:
		return false
	}
	raw := string(src[next.start:next.end])
	if raw == "+" || raw == "-" {
		return false
	}
	if next.newLine {
		return true
	}
	switch next.kind {
	case tokIdent:
		return next.isWord(src, "in") || next.isWord(src, "instanceof") || next.isWord(src, "as") || next.isWord(src, "satisfies")
	case tokString, tokNumber, tokLBrace, tokLBracket, tokBang, tokPlusPlus, tokMinusMinus:
		return false
	case tokOtherPunct:
		return raw != "~" && raw != "@"
	}
	return true
}

// inAnyType reports whether the scanner reads a type: at a type's own level or in a type list,
// type arguments or parameters, or an assertion's type, whose "(", "{" and template
// substitutions open types too.
func (s *tsScanner) inAnyType() bool {
	return s.inType || s.typeAngleDepth > 0
}

// isMemberName reports whether prev, the token before a "<", is the name of a class member or
// an object literal's method, whose "<" opens type parameters.
func (s *tsScanner) isMemberName(prev, prevPrev tsToken) bool {
	if prev.kind != tokIdent || prev.propName {
		return false
	}
	return s.startsMember(prevPrev, prev) || (prevPrev.kind == tokStar && prevPrev.end == s.memberStar)
}

// startsMember reports whether tok, after before, starts a class member or an object literal's
// member: after the bracket or the member before it, or after a modifier.
func (s *tsScanner) startsMember(before, tok tsToken) bool {
	if len(s.stack) == 0 {
		return false
	}
	top := s.stack[len(s.stack)-1]
	classBody := top.braceClassBody
	if !classBody && (top.open != '{' || top.braceBlock || top.typeBody || top.isJSXExpr) {
		return false
	}
	switch before.kind {
	case tokLBrace:
		return true
	case tokComma:
		return !classBody
	case tokSemi, tokRBrace:
		return classBody
	case tokIdent:
		switch string(s.src[before.start:before.end]) {
		case "static", "async", "public", "private", "protected", "readonly", "override", "abstract", "declare", "accessor":
			return !before.propName
		}
	}
	return classBody && tok.newLine
}

// atTypeLevel reports whether the scanner reads a type at that type's own level: the type of an
// annotation, a type alias, an implements clause, or an as or satisfies expression, which
// started in the innermost open bracket or outside every bracket, so the declaration or the
// expression goes on after it. Type arguments, and a bracket that a type opened (a tuple, an
// object type, a parenthesized or function type), are not that level.
func (s *tsScanner) atTypeLevel() bool {
	if !s.inType || s.typeAngleDepth > 0 {
		return false
	}
	if len(s.stack) == 0 {
		return true
	}
	top := s.stack[len(s.stack)-1]
	return !top.prevInType && !top.typeBody
}

// enterType starts a type at the current level: expr says whether it is the type of an as or
// satisfies expression, which goes on with an operator after the type, rather than that of a
// declaration, after which a line break can end the statement.
func (s *tsScanner) enterType(expr bool) {
	s.inType = true
	s.typeExpr = expr
	s.condPending = 0
	s.condOpen = 0
}

// completesType reports whether a type can end at tok: a name, other than a word that takes a
// type after it, a literal, a closing bracket, or the ">" of type arguments. asserts is a name
// here: TypeScript reads `asserts x` only where x is on asserts's line.
func completesType(src []byte, tok tsToken) bool {
	switch tok.kind {
	case tokIdent:
		if tok.propName {
			return true
		}
		switch string(src[tok.start:tok.end]) {
		case "keyof", "typeof", "readonly", "infer", "unique", "is", "extends", "new",
			"abstract", "as", "satisfies", "implements":
			return false
		}
		return true
	case tokString, tokNumber, tokNoSubTemplate, tokTemplateTail, tokRParen, tokRBracket, tokRBrace, tokGT:
		return true
	}
	return false
}

// isExpressionOperator reports whether tok is a binary operator that no type holds: every one but
// | and &, with in and instanceof.
func (s *tsScanner) isExpressionOperator(tok tsToken) bool {
	switch tok.kind {
	case tokSlash, tokStar, tokGT:
		return true
	case tokOtherPunct:
		raw := string(s.src[tok.start:tok.end])
		return raw != "|" && raw != "&"
	case tokIdent:
		return tok.isWord(s.src, "in") || tok.isWord(s.src, "instanceof")
	}
	return false
}

// endTypeAtLineBreak ends, before the token after a line break is read, the type read at its own
// level where the type can end at the token before the line break and the token after it does
// not go on with the type: TypeScript reads no type arguments, array type, extends clause or type
// predicate across a line break. After the type of a declaration that token starts a statement;
// after the type of an as or satisfies expression, a name, a literal or an opening bracket starts
// one, and an operator goes on with the expression.
func (s *tsScanner) endTypeAtLineBreak() {
	if !s.atTypeLevel() || !completesType(s.src, s.prev) {
		return
	}
	c := s.src[s.pos]
	if s.typeExpr {
		switch c {
		case '(', '[', '{', '"', '\'', '`', '@', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		default:
			if !isIdentStart(s.src, s.pos) {
				return
			}
		}
		s.inType = false
		s.stmtStart = true
		return
	}
	switch c {
	case '|', '&', '.', '?', ':', '=', ',', ';', ')', ']', '}', '>':
		return
	}
	s.inType = false
	s.regexAllowed = true
	s.stmtStart = true
}

// isAsyncFunction reports whether the async that ends at afterAsync is the modifier of a function,
// which follows it on its line.
func (s *tsScanner) isAsyncFunction(afterAsync int) bool {
	p := tsLookahead{src: s.src, pos: afterAsync}
	next, ok := p.next()
	return ok && !next.newLine && next.isIdentText(s.src, "function")
}

// isForOf reports whether an of after prev is the of of a for head: the innermost bracket is the
// head's "(", and prev ends the binding before it.
func (s *tsScanner) isForOf(prev tsToken) bool {
	if len(s.stack) == 0 {
		return false
	}
	top := s.stack[len(s.stack)-1]
	if top.open != '(' || !top.parenHead {
		return false
	}
	switch prev.kind {
	case tokRBracket, tokRBrace:
		return true
	case tokIdent:
		return !prev.isWord(s.src, "const") && !prev.isWord(s.src, "let") && !prev.isWord(s.src, "var") && !prev.isWord(s.src, "using")
	}
	return false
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
				var r rune
				r, i = legacyOctal(body, i, 0)
				b.WriteRune(r)
			} else {
				b.WriteByte(0)
			}
		case '1', '2', '3', '4', '5', '6', '7':
			if !isTemplate {
				var r rune
				r, i = legacyOctal(body, i, int(esc-'0'))
				b.WriteRune(r)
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

// legacyOctal reads the rest of a legacy octal escape whose digits so far have the value v: up to
// two more octal digits from body[i], while the value stays at most 255. It returns the escape's
// rune and the index after its last digit.
func legacyOctal(body []byte, i, v int) (rune, int) {
	for range 2 {
		if i >= len(body) || body[i] < '0' || body[i] > '7' {
			break
		}
		nv := v*8 + int(body[i]-'0')
		if nv > 255 {
			break
		}
		v = nv
		i++
	}
	return rune(v), i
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

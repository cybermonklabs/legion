package transform

import "unicode/utf8"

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
					if isLineSeparatorAt(src, s.pos) {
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
				if isLineSeparator(r) {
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

// isLineSeparator reports whether r is U+2028 or U+2029, which end a line as "\n" does.
func isLineSeparator(r rune) bool {
	return r == '\u2028' || r == '\u2029'
}

// isLineSeparatorAt reports whether src holds U+2028 or U+2029 at i, in UTF-8.
func isLineSeparatorAt(src []byte, i int) bool {
	return i+2 < len(src) && src[i] == 0xE2 && src[i+1] == 0x80 && (src[i+2] == 0xA8 || src[i+2] == 0xA9)
}

// isASCIILetter reports whether c is an ASCII letter.
func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// isASCIINameStart reports whether c is an ASCII character a name starts with.
func isASCIINameStart(c byte) bool {
	return isASCIILetter(c) || c == '_' || c == '$'
}

// isASCIINamePart reports whether c is an ASCII character a name goes on with.
func isASCIINamePart(c byte) bool {
	return isASCIINameStart(c) || (c >= '0' && c <= '9')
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
		if isLineSeparatorAt(src, i) {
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
			for i < n && isASCIILetter(src[i]) {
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
		if isASCIINamePart(c) {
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
			if isUnicodeSpace(r) || isLineSeparator(r) {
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
	if isASCIINameStart(c) {
		return true
	}
	if c == '\\' && pos+1 < len(src) && src[pos+1] == 'u' {
		return true
	}
	if c >= 0x80 {
		r, _ := utf8.DecodeRune(src[pos:])
		return !isUnicodeSpace(r) && !isLineSeparator(r)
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

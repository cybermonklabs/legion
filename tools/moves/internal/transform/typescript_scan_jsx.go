package transform

import (
	"errors"
	"strings"
	"unicode/utf8"
)

var errJSXAbort = errors.New("jsx trial abort")

// isTSXGenericArrow implements TypeScript 5.9.3's TSX lookahead after '<', in
// isParenthesizedArrowFunctionExpressionWorker.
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
		if isASCIINamePart(c) || c == '-' {
			s.pos++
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

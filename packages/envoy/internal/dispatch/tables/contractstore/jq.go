package contractstore

import "strings"

// jqTexts reads the strings of a jq program. The program runs no SQL, but what it prints can be a
// statement, and \(…) puts any value into a string.
func jqTexts(text string) []sourceText {
	lexer := &jqLexer{text: text, line: 1}
	for lexer.at < len(text) {
		lexer.next()
	}
	return joinSums(lexer.tokens, lexer.texts)
}

type jqLexer struct {
	text     string
	at, line int
	texts    []sourceText
	tokens   []sourceToken
}

func (l *jqLexer) next() {
	switch char := l.text[l.at]; {
	case char == '#':
		for l.at < len(l.text) && l.text[l.at] != '\n' {
			l.at++
		}
	case char == '"':
		l.string()
	default:
		if char == '\n' {
			l.line++
		}
		if strings.IndexByte(" \t\r\n", char) < 0 {
			l.tokens = append(l.tokens, sourceToken{value: string(char), line: l.line})
		}
		l.at++
	}
}

func (l *jqLexer) string() {
	held := sourceText{line: l.line}
	var written strings.Builder
	for l.at++; l.at < len(l.text) && l.text[l.at] != '"'; l.at++ {
		switch {
		case strings.HasPrefix(l.text[l.at:], `\(`):
			start := l.at + 2
			inner := &jqLexer{text: l.text, at: start, line: l.line}
			for depth := 1; inner.at < len(l.text); {
				if char := l.text[inner.at]; char == '(' {
					depth++
				} else if char == ')' {
					if depth--; depth == 0 {
						break
					}
				}
				inner.next()
			}
			held.holes = append(held.holes, sourceHole{name: l.text[start:min(inner.at, len(l.text))]})
			written.WriteByte(hole)
			l.texts = append(l.texts, joinSums(inner.tokens, inner.texts)...)
			l.at, l.line = inner.at, inner.line
		case l.text[l.at] == '\\' && l.at+1 < len(l.text):
			l.at++
			written.WriteString(unescaped(l.text[l.at]))
		default:
			if l.text[l.at] == '\n' {
				l.line++
			}
			written.WriteByte(l.text[l.at])
		}
	}
	l.at++
	held.text = written.String()
	l.texts = append(l.texts, held)
	l.tokens = append(l.tokens, sourceToken{value: held.text, text: len(l.texts) - 1, line: held.line, string: true})
}

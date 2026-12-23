package api

import (
	"iter"
	"regexp"
	"strings"
)

var (
	// dollarTag opens a dollar-quoted string: $$ or $tag$, a tag being an identifier, whose bytes
	// at or above 0x80 count as letters, as Postgres's scanner counts them (dolq_start, dolq_cont);
	// $1 is a parameter, not a quote.
	dollarTag = regexp.MustCompile(`^\$(?:(?:[A-Za-z_]|[^\x00-\x7F])(?:[A-Za-z_0-9]|[^\x00-\x7F])*)?\$`)
	// plainIdentifier is a quoted identifier's text that names what the bare word would.
	plainIdentifier = regexp.MustCompile(`^(?:[A-Za-z_]|[^\x00-\x7F])(?:[A-Za-z_0-9$]|[^\x00-\x7F])*$`)
)

// identifierByte reports whether b can continue an identifier, a byte at or above 0x80 among
// them as Postgres's scanner reads it (ident_cont), so that a name, an E before a quote or a $
// before a tag or a parameter's digits is read as part of the identifier it touches.
func identifierByte(b byte) bool {
	return b == '_' || b == '$' || b >= 0x80 || (b >= '0' && b <= '9') || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

// standalone reports whether code[start:end] is a whole token: no identifier byte touches it on
// the left, or on the right when the match ends in an identifier byte.
func standalone(code string, start, end int) bool {
	if start > 0 && identifierByte(code[start-1]) {
		return false
	}
	return end >= len(code) || !identifierByte(code[end-1]) || !identifierByte(code[end])
}

// sqlSpanKind is what one span of a SQL text is to Postgres's lexer (sqlSpans).
type sqlSpanKind int

const (
	// sqlCodeSpan is text the lexer reads as tokens: names, numbers, operators, parameters and the
	// white space between them.
	sqlCodeSpan sqlSpanKind = iota
	// sqlLineComment runs from `--` to the line's end, its newline left to the code after it.
	sqlLineComment
	// sqlBlockComment is `/* */`, nested.
	sqlBlockComment
	// sqlString is a string literal: an ordinary one, whose doubled quote is one quote, an
	// E-prefixed one, its E included, whose backslash escapes, and a dollar-quoted one of any tag.
	sqlString
	// sqlQuotedIdentifier is a name in double quotes, whose doubled quote is one quote.
	sqlQuotedIdentifier
)

// sqlSpan is one span of a SQL text: a run of code, or one comment, string literal or quoted
// identifier whole, with its quotes or delimiters. One the text does not close runs to its end.
type sqlSpan struct {
	kind sqlSpanKind
	text string
}

// sqlSpans yields src as Postgres's lexer reads it, in order: each comment, string literal and
// quoted identifier whole, and each run of code between them. The spans' texts joined are src.
// maskSQL masks every span but code, and searchSplitWrittenIn writes values in for the parameters
// of code alone, so a quote inside a comment or a dollar inside a literal hides or names nothing.
func sqlSpans(src string) iter.Seq[sqlSpan] {
	return func(yield func(sqlSpan) bool) {
		codeFrom := 0 // where the run of code being read begins
		for i := 0; i < len(src); {
			start, end := i, i
			var kind sqlSpanKind
			switch rest := src[i:]; {
			case strings.HasPrefix(rest, "--"):
				kind, end = sqlLineComment, len(src)
				if newline := strings.IndexByte(rest, '\n'); newline >= 0 {
					end = i + newline
				}
			case strings.HasPrefix(rest, "/*"):
				kind = sqlBlockComment
				for depth := 0; end < len(src); {
					switch {
					case strings.HasPrefix(src[end:], "/*"):
						depth, end = depth+1, end+2
					case strings.HasPrefix(src[end:], "*/"):
						depth, end = depth-1, end+2
					default:
						end++
					}
					if depth == 0 {
						break
					}
				}
			case src[i] == '\'':
				// An E that no identifier byte precedes opens an escape string with the quote.
				escapes := i > 0 && (src[i-1] == 'E' || src[i-1] == 'e') && (i == 1 || !identifierByte(src[i-2]))
				if escapes {
					start = i - 1
				}
				kind, end = sqlString, spanQuotedEnd(src, i, escapes)
			case src[i] == '"':
				kind, end = sqlQuotedIdentifier, spanQuotedEnd(src, i, false)
			case src[i] == '$' && (i == 0 || !identifierByte(src[i-1])) && dollarTag.MatchString(rest):
				tag := dollarTag.FindString(rest)
				kind, end = sqlString, len(src)
				if close := strings.Index(rest[len(tag):], tag); close >= 0 {
					end = i + len(tag) + close + len(tag)
				}
			default:
				i++
				continue
			}
			if start > codeFrom && !yield(sqlSpan{sqlCodeSpan, src[codeFrom:start]}) {
				return
			}
			if !yield(sqlSpan{kind, src[start:end]}) {
				return
			}
			i, codeFrom = end, end
		}
		if codeFrom < len(src) {
			yield(sqlSpan{sqlCodeSpan, src[codeFrom:]})
		}
	}
}

// spanQuotedEnd answers the index just past the quote that closes the one at open in src, or
// len(src) when none closes it. A doubled quote is one quote of the text, and where escapes a
// backslash takes the byte after it.
func spanQuotedEnd(src string, open int, escapes bool) int {
	quote := src[open]
	for i := open + 1; i < len(src); i++ {
		switch {
		case escapes && src[i] == '\\':
			i++
		case src[i] == quote && i+1 < len(src) && src[i+1] == quote:
			i++
		case src[i] == quote:
			return i + 1
		}
	}
	return len(src)
}

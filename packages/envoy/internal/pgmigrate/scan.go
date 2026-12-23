package pgmigrate

import (
	"fmt"
	"slices"
	"strings"
)

func nonTransactionalHeader(sql string) bool {
	line, _, _ := strings.Cut(sql, "\n")
	return strings.TrimSuffix(line, "\r") == nonTransactionalMarker
}

const nonTransactionalMarker = directivePrefix + "non-transactional"

func misplacedMarker(name, sql string, header int) error {
	return scanSQL(sql, func(token sqlToken) error {
		if token.kind != sqlComment {
			return nil
		}
		text := strings.TrimSuffix(sql[token.start:token.end], "\r")
		if token.start != 0 && text == nonTransactionalMarker {
			return fmt.Errorf(
				"migration %s line %d: the %s marker is read on the first line alone, so this file would run in a transaction: put the marker on its first line, and any replaces line after it",
				name, 1+strings.Count(sql[:token.start], "\n"), nonTransactionalMarker)
		}
		if directive, ok := baselineDirectiveAt(text); ok {
			if line := 1 + strings.Count(sql[:token.start], "\n"); line > header {
				return fmt.Errorf(
					"migration %s line %d: %s is read only in a baseline's header, its first line's %s, the from and release lines after it and the covers lines right after those",
					name, line, directive, baselineMarker)
			}
		}
		return nil
	})
}

type sqlTokenKind int

const (
	sqlSpace sqlTokenKind = iota
	sqlComment
	sqlString
	sqlDollarString
	sqlUnicodeEscape
	sqlQuotedIdentifier
	sqlWord
	sqlNumber
	sqlParam
	sqlOther
)

func (k sqlTokenKind) opaque() bool {
	switch k {
	case sqlString, sqlDollarString, sqlUnicodeEscape, sqlComment:
		return true
	}
	return false
}

type sqlToken struct {
	kind       sqlTokenKind
	start, end int
	identifier string
}

func scanSQL(text string, visit func(sqlToken) error) error {
	var failure error
	lexSQL(text, true, func(token sqlToken) {
		if failure == nil {
			failure = visit(token)
		}
	}, nil)
	return failure
}

// MigrationToken is one non-trivia span from the migration lexer. Identifier is its SQL name
// when the token is a word or quoted identifier. Word reports whether it can be a keyword.
type MigrationToken struct {
	Start, End                 int
	Identifier                 string
	Word, String, DollarString bool
}

// MigrationTokens reads tokens with standard_conforming_strings on. Unlike scanSQL, it reports
// the first lexical refusal: callers deriving facts from a migration must not use a partial read.
func MigrationTokens(text string) ([]MigrationToken, error) {
	var tokens []MigrationToken
	at := lexSQL(text, true, func(t sqlToken) {
		if t.kind == sqlSpace || t.kind == sqlComment {
			return
		}
		token := MigrationToken{Start: t.start, End: t.end}
		switch t.kind {
		case sqlWord:
			token.Word = true
			token.Identifier = strings.ToLower(text[t.start:t.end])
		case sqlQuotedIdentifier:
			token.Identifier = t.identifier
		case sqlString:
			token.String = true
		case sqlUnicodeEscape:
			token.String = text[t.start+2] == '\''
		case sqlDollarString:
			token.String, token.DollarString = true, true
		}
		tokens = append(tokens, token)
	}, nil)
	if at >= 0 {
		return nil, fmt.Errorf("cannot read SQL token at byte %d", at)
	}
	return tokens, nil
}

// WithoutComments is text with each comment blanked: every byte of it becomes a space but a line
// break, which stays, so an offset into the answer is the same offset into text, a line is the
// same line, and a comment between two words still parts them, as it does for Postgres. Comments
// are found as Postgres reads text with standard_conforming_strings on, the setting a pgx
// statement and a migration are sent under: a -- comment runs to a newline or a carriage return,
// a /* */ comment nests, and none starts inside a string, a quoted identifier or a dollar quote,
// whose tag takes bytes 0x80-0xff as scan.l's ident_start does. A dollar quote's body is read the
// same way, since a function's or a DO block's body is SQL or PL/pgSQL, whose comments these are;
// its own strings and dollar quotes stay whole, as PL/pgSQL reads them: a dollar quote inside a
// body is a string, even one the body EXECUTEs as SQL, so a -- in it is string text and a word in
// it stays visible. Every other byte is kept. A reader that matches words in a statement reads it
// through this, so a comment hides no word and a comment's text is none.
func WithoutComments(text string) string {
	out := []byte(text)
	blankComments(text, out, 0, false)
	return string(out)
}

func blankComments(text string, out []byte, at int, body bool) {
	lexSQL(text, true, func(token sqlToken) {
		switch token.kind {
		case sqlComment:
			for i := token.start; i < token.end; i++ {
				if c := text[i]; c != '\n' && c != '\r' {
					out[at+i] = ' '
				}
			}
		case sqlDollarString:
			if body {
				return
			}
			quoted := text[token.start:token.end]
			tag := quoted[:strings.IndexByte(quoted[1:], '$')+2]
			inner := quoted[len(tag):]
			if len(inner) >= len(tag) && strings.HasSuffix(inner, tag) {
				inner = inner[:len(inner)-len(tag)]
			}
			blankComments(inner, out, at+token.start+len(tag), true)
		}
	}, nil)
}

// Statements is text split at each semicolon that stands outside a string, a quoted identifier, a
// dollar quote and a comment, as scan.l reads them with standard_conforming_strings on. It knows
// no grammar, so the semicolons inside a BEGIN ATOMIC body split it too. Each statement is trimmed,
// with its comments blanked as WithoutComments blanks them, and one that holds nothing else is
// left out.
func Statements(text string) []string {
	blanked := WithoutComments(text)
	var statements []string
	from := 0
	cut := func(to int) {
		if statement := strings.TrimSpace(blanked[from:to]); statement != "" {
			statements = append(statements, statement)
		}
	}
	lexSQL(text, true, func(token sqlToken) {
		if token.kind == sqlOther && text[token.start:token.end] == ";" {
			cut(token.start)
			from = token.end
		}
	}, nil)
	cut(len(text))
	return statements
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

func isIdentStart(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_' || c >= 0x80
}

func isIdentCont(c byte) bool { return isIdentStart(c) || isDigit(c) || c == '$' }

type reading struct {
	tokens  []sqlToken
	failure int
}

func readingOf(text string, standardConformingStrings bool) reading {
	return readingWith(text, standardConformingStrings, nil)
}

func readingWith(text string, standardConformingStrings bool, hooks *lexHooks) reading {
	var r reading
	r.failure = lexSQL(text, standardConformingStrings, func(token sqlToken) {
		r.tokens = append(r.tokens, token)
	}, hooks)
	return r
}

func hiddenSpans(text string, onFailure int, off reading) []sqlToken {
	var spans []sqlToken
	for _, token := range off.tokens {
		if token.kind.opaque() {
			spans = append(spans, token)
		}
	}
	for _, failure := range [2]int{onFailure, off.failure} {
		if failure >= 0 {
			spans = append(spans, sqlToken{kind: sqlString, start: failure, end: len(text)})
		}
	}
	slices.SortStableFunc(spans, func(a, b sqlToken) int { return a.start - b.start })
	merged := spans[:0]
	for _, span := range spans {
		if last := len(merged) - 1; last >= 0 && span.start < merged[last].end {
			if span.end > merged[last].end {
				merged[last].end = span.end
			}
			if span.kind != sqlComment {
				merged[last].kind = span.kind
			}
			continue
		}
		merged = append(merged, span)
	}
	return merged
}

func redactedQuery(text string) string {
	return redactReadings(text, readingOf(text, true), readingOf(text, false))
}

func redactedQueryWith(text string, hooks *lexHooks) string {
	return redactReadings(text, readingWith(text, true, hooks), readingWith(text, false, hooks))
}

func redactReadings(text string, on, off reading) string {
	spans := hiddenSpans(text, on.failure, off)
	var out strings.Builder
	space := false
	covered := 0
	at := 0
	for _, token := range on.tokens {
		if token.start < covered {
			continue
		}
		for at < len(spans) && spans[at].end <= token.start {
			at++
		}
		hidden := at < len(spans) && spans[at].start < token.end
		hiddenValue := hidden && spans[at].kind != sqlComment
		switch {
		case !hiddenValue && (token.kind == sqlSpace || token.kind == sqlComment):
			space = true
		default:
			if space && out.Len() > 0 {
				out.WriteByte(' ')
			}
			space = false
			switch {
			case hidden:
				out.WriteByte('?')
				covered = max(spans[at].end, token.end)
			case token.kind == sqlString, token.kind == sqlDollarString, token.kind == sqlUnicodeEscape, token.kind == sqlNumber:
				out.WriteByte('?')
			default:
				out.WriteString(text[token.start:token.end])
			}
		}
	}
	return out.String()
}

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

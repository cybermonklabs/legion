package pgmigrate

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

func nonTransactionalHeader(sql string) bool { return headerLine(sql) == nonTransactionalMarker }

func headerLine(sql string) string {
	line, _, _ := strings.Cut(sql, "\n")
	return strings.TrimSuffix(line, "\r")
}

const directivePrefix = "-- pgmigrate:"

const nonTransactionalMarker = directivePrefix + "non-transactional"

// OneQueryMarker is the first line of a migration that a runner applies with ExecOneQuery.
const OneQueryMarker = directivePrefix + "one-query"

func misplacedMarker(name, sql string, header int) error {
	body := sql
	for range header {
		_, body, _ = strings.Cut(body, "\n")
	}
	if !strings.Contains(body, directivePrefix) {
		return nil
	}
	return scanSQL(sql, func(token sqlToken) error {
		if token.kind != sqlComment {
			return nil
		}
		text := strings.TrimSuffix(sql[token.start:token.end], "\r")
		if token.start != 0 && text == nonTransactionalMarker {
			return fmt.Errorf(
				"migration %s line %d: the %s marker is read on the first line alone, so this file would run in a transaction: put the marker on its first line, and any replaces line after it",
				name, lineOf(sql, token.start), nonTransactionalMarker)
		}
		if token.start != 0 && text == OneQueryMarker {
			return fmt.Errorf(
				"migration %s line %d: the %s marker is read on the first line alone, so this file would hold its locks over several trips: put the marker on its first line, and any replaces line after it",
				name, lineOf(sql, token.start), OneQueryMarker)
		}
		if directive, ok := baselineDirectiveAt(text); ok {
			if line := lineOf(sql, token.start); line > header {
				return fmt.Errorf(
					"migration %s line %d: %s is read only in a baseline's header, its first line's %s, the from and release lines after it and the covers lines right after those",
					name, line, directive, baselineMarker)
			}
		}
		return nil
	})
}

func lineOf(sql string, offset int) int {
	return 1 + strings.Count(sql[:offset], "\n")
}

const statementTimeoutMarker = "pgmigrate:statement-timeout"

var statementTimeoutForm = regexp.MustCompile(`^-- pgmigrate:statement-timeout (\S+)$`)

var errFirstStatement = errors.New("the migration's first statement")

func statementTimeoutDeclaration(name, sql string) (time.Duration, int, error) {
	if !containsMarkerFold(sql, statementTimeoutMarker) {
		return 0, 0, nil
	}
	var declared time.Duration
	declaredLine := 0
	var problems []error
	_ = scanSQL(sql, func(token sqlToken) error {
		switch token.kind {
		case sqlSpace:
			return nil
		case sqlComment:
		default:
			return errFirstStatement
		}
		text := strings.TrimSuffix(sql[token.start:token.end], "\r")
		if !isMarkerComment(text, statementTimeoutMarker) {
			return nil
		}
		line := lineOf(sql, token.start)
		match := statementTimeoutForm.FindStringSubmatch(text)
		if match == nil || token.start > 0 && sql[token.start-1] != '\n' {
			problems = append(problems, fmt.Errorf(
				"migration %s line %d: %q is not a statement timeout declaration: write it alone on its line, before the migration's first statement, as -- %s <Go duration>, such as 20m",
				name, line, text, statementTimeoutMarker))
			return nil
		}
		bound, err := time.ParseDuration(match[1])
		if err != nil || bound <= 0 || !pinnable(bound) {
			problems = append(problems, fmt.Errorf(
				"migration %s line %d declares the statement timeout %q, which is not a positive Go duration that Postgres takes whole as a statement_timeout: write a whole number of milliseconds from 1ms to %dms, such as 90s or 20m",
				name, line, match[1], maxLockTimeout.Milliseconds()))
			return nil
		}
		if declaredLine != 0 {
			problems = append(problems, fmt.Errorf(
				"migration %s declares its statement timeout on line %d and again on line %d: declare it once",
				name, declaredLine, line))
			return nil
		}
		declared, declaredLine = bound, line
		return nil
	})
	if len(problems) > 0 {
		return 0, 0, errors.Join(problems...)
	}
	return declared, declaredLine, nil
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
	return withoutSQLText(text, false)
}

// WithoutCommentsAndStrings blanks comments and single-quoted strings while
// retaining SQL in dollar-quoted bodies for statement inspection.
func WithoutCommentsAndStrings(text string) string {
	return withoutSQLText(text, true)
}

func withoutSQLText(text string, stringsToo bool) string {
	out := []byte(text)
	blankSQLText(text, out, 0, false, stringsToo)
	return string(out)
}

func blankSQLText(text string, out []byte, at int, body, stringsToo bool) {
	lexSQL(text, true, func(token sqlToken) {
		switch token.kind {
		case sqlComment, sqlString:
			if token.kind == sqlString && !stringsToo {
				return
			}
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
			blankSQLText(inner, out, at+token.start+len(tag), true, stringsToo)
		}
	}, nil)
}

// Statements is the statements of text as psql sends them, each without the comments around and
// inside it, but with the comments of a dollar-quoted body, which are the body's own text.
func Statements(text string) []string {
	out := []byte(text)
	blankSQLText(text, out, 0, true, false)
	blanked := string(out)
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

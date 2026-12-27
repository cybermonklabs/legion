package pgmigrate

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/pglex"
)

func nonTransactionalHeader(sql string) bool {
	line, _, _ := strings.Cut(sql, "\n")
	return strings.TrimSuffix(line, "\r") == nonTransactionalMarker
}

const nonTransactionalMarker = directivePrefix + "non-transactional"

func misplacedMarker(name, sql string, header int) error {
	return pglex.Scan(sql, func(token pglex.Lexeme) error {
		if token.Kind != pglex.Comment {
			return nil
		}
		text := strings.TrimSuffix(sql[token.Start:token.End], "\r")
		if token.Start != 0 && text == nonTransactionalMarker {
			return fmt.Errorf(
				"migration %s line %d: the %s marker is read on the first line alone, so this file would run in a transaction: put the marker on its first line, and any replaces line after it",
				name, lineOf(sql, token.Start), nonTransactionalMarker)
		}
		if directive, ok := baselineDirectiveAt(text); ok {
			if line := lineOf(sql, token.Start); line > header {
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
	if !containsFold(sql, statementTimeoutMarker) {
		return 0, 0, nil
	}
	var declared time.Duration
	declaredLine := 0
	var problems []error
	_ = pglex.Scan(sql, func(token pglex.Lexeme) error {
		switch token.Kind {
		case pglex.Space:
			return nil
		case pglex.Comment:
		default:
			return errFirstStatement
		}
		text := strings.TrimSuffix(sql[token.Start:token.End], "\r")
		if !isMarkerComment(text, statementTimeoutMarker) {
			return nil
		}
		line := lineOf(sql, token.Start)
		match := statementTimeoutForm.FindStringSubmatch(text)
		if match == nil || token.Start > 0 && sql[token.Start-1] != '\n' {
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

type reading struct {
	tokens  []pglex.Lexeme
	failure int
}

func readingOf(text string, standardConformingStrings bool) reading {
	var r reading
	r.failure = pglex.Lex(text, standardConformingStrings, func(token pglex.Lexeme) {
		r.tokens = append(r.tokens, token)
	})
	return r
}

func hiddenSpans(text string, onFailure int, off reading) []pglex.Lexeme {
	var spans []pglex.Lexeme
	for _, token := range off.tokens {
		if token.Kind.Opaque() {
			spans = append(spans, token)
		}
	}
	for _, failure := range [2]int{onFailure, off.failure} {
		if failure >= 0 {
			spans = append(spans, pglex.Lexeme{Kind: pglex.String, Start: failure, End: len(text)})
		}
	}
	slices.SortStableFunc(spans, func(a, b pglex.Lexeme) int { return a.Start - b.Start })
	merged := spans[:0]
	for _, span := range spans {
		if last := len(merged) - 1; last >= 0 && span.Start < merged[last].End {
			if span.End > merged[last].End {
				merged[last].End = span.End
			}
			if span.Kind != pglex.Comment {
				merged[last].Kind = span.Kind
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

func redactReadings(text string, on, off reading) string {
	spans := hiddenSpans(text, on.failure, off)
	var out strings.Builder
	space := false
	covered := 0
	at := 0
	for _, token := range on.tokens {
		if token.Start < covered {
			continue
		}
		for at < len(spans) && spans[at].End <= token.Start {
			at++
		}
		hidden := at < len(spans) && spans[at].Start < token.End
		hiddenValue := hidden && spans[at].Kind != pglex.Comment
		switch {
		case !hiddenValue && (token.Kind == pglex.Space || token.Kind == pglex.Comment):
			space = true
		default:
			if space && out.Len() > 0 {
				out.WriteByte(' ')
			}
			space = false
			switch {
			case hidden:
				out.WriteByte('?')
				covered = max(spans[at].End, token.End)
			case token.Kind == pglex.String, token.Kind == pglex.DollarString, token.Kind == pglex.UnicodeEscape, token.Kind == pglex.Number:
				out.WriteByte('?')
			default:
				out.WriteString(text[token.Start:token.End])
			}
		}
	}
	return out.String()
}

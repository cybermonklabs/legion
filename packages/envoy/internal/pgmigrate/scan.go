package pgmigrate

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// nonTransactionalHeader is deliberately an exact first-line marker, not a word found in a
// function body or a later comment. The loader validates the statement before accepting it.
func nonTransactionalHeader(sql string) bool {
	line, _, _ := strings.Cut(sql, "\n")
	return strings.TrimSuffix(line, "\r") == nonTransactionalMarker
}

// nonTransactionalMarker is the first-line marker nonTransactionalHeader reads, a directive line
// (directivePrefix).
const nonTransactionalMarker = directivePrefix + "non-transactional"

// misplacedMarker refuses a migration name of text sql that holds the non-transactional marker as
// a comment of its own anywhere but its first line, naming the line: the author meant the marker,
// and nonTransactionalHeader reads the first line alone, so the file would run in a transaction,
// which a CREATE INDEX CONCURRENTLY it holds then fails on a fresh database with an error that
// names neither the marker nor the line above it. A replaces line written above the marker is the
// usual way to get there. The marker's words inside a literal, or as part of a longer comment, are
// text and declare nothing.
//
// It refuses as well a baseline's directive (baselineDirectives) as a comment of its own on any line
// but the first header lines of sql, its baseline header where it is a baseline (readBaseline), none
// of an ordinary file: the header is read from the top alone, so a covers line written further down
// would cover nothing while its author believes it does, and an ordinary file that names a commit
// or a covered file is no baseline.
func misplacedMarker(name, sql string, header int) error {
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

// lineOf is the line of sql, counted from 1, that the byte at offset is on.
func lineOf(sql string, offset int) int {
	return 1 + strings.Count(sql[:offset], "\n")
}

// statementTimeoutMarker opens a migration's declaration of its own statement bound
// (statementTimeoutDeclaration). A -- comment whose text, after its two dashes and any space,
// begins with it in any case reads as a declaration, so a misspelt one is refused and not read as
// prose.
const statementTimeoutMarker = "pgmigrate:statement-timeout"

// statementTimeoutForm is the one form a declaration takes: the comment alone on its line, from the
// line's first byte, naming one Go duration.
var statementTimeoutForm = regexp.MustCompile(`^-- pgmigrate:statement-timeout (\S+)$`)

// errFirstStatement ends statementTimeoutDeclaration's reading at the migration's first statement.
var errFirstStatement = errors.New("the migration's first statement")

// statementTimeoutDeclaration reads the statement bound that the migration name, of text sql,
// declares (Migration.StatementTimeout): a -- comment of statementTimeoutForm before the
// migration's first statement, after its header's other comments, a non-transactional marker and
// replaces lines included, such as -- pgmigrate:statement-timeout 20m. It reads the text as
// Postgres reads it (scanSQL) and stops at the first token that is neither space nor a comment,
// so a comment of that form after the first statement, or inside a literal or a function's body,
// declares nothing. It refuses, naming the file and the line, a comment that reads as a
// declaration but is not of that form; a value that is not a positive Go duration Postgres takes
// whole as a statement_timeout (pinnable: a whole number of milliseconds up to 2147483647 ms, so
// no bound is rounded, and none to 0, which turns the bound off); and a second declaration. It
// answers the bound and the line that declares it, and zero for both where the file declares none.
func statementTimeoutDeclaration(name, sql string) (time.Duration, int, error) {
	if !containsFold(sql, statementTimeoutMarker) {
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

// The scanner here reads SQL text as Postgres 18 reads it. It does not reason about the grammar:
// scanl.go is a transcription of src/backend/parser/scan.l, rule by rule and state by state, and
// everything in this file is a reader of the tokens that transcription hands out. A reading takes
// one standard_conforming_strings, because a backslash inside a plain literal, and inside the
// N'…' that is one under another name, escapes the byte after it only when the setting is off,
// and because U&'…' is refused outright when it is off. The readers of this repository's own
// migration files (readMigration, misplacedMarker, readReplaces) ask for the setting on, the
// default, since those files are written with it on. redactedQuery, which reads another session's
// query text and is told neither setting, reads that text whole under both.

// sqlTokenKind is the kind of one token scanSQL reads.
type sqlTokenKind int

const (
	sqlSpace            sqlTokenKind = iota // one byte of scan.l's {space}
	sqlComment                              // {whitespace}'s -- comment, or an <xc> /* */, which nests
	sqlString                               // '…', E'…', B'…', X'…' and the '…' an N takes the setting of
	sqlDollarString                         // $$…$$ or $tag$…$tag$
	sqlUnicodeEscape                        // U&'…' or U&"…"
	sqlQuotedIdentifier                     // "…"
	sqlWord                                 // {identifier}: a keyword or an identifier
	sqlNumber                               // {decinteger}, {hexinteger}, {numeric}, {real} and their kin
	sqlParam                                // {param}: $1
	sqlOther                                // {self}, {operator} and anything else one byte wide
)

// opaque reports whether a token of kind k holds bytes its reading does not read as structure: a
// string, dollar-quoted or Unicode-escaped literal, or a comment.
func (k sqlTokenKind) opaque() bool {
	switch k {
	case sqlString, sqlDollarString, sqlUnicodeEscape, sqlComment:
		return true
	}
	return false
}

// sqlToken is one token scanSQL reads.
type sqlToken struct {
	kind       sqlTokenKind
	start, end int
	// identifier is a quoted name with its doubled quotes decoded, for the concurrent-index
	// scanner. Empty for every other token kind.
	identifier string
}

// scanSQL reads text token by token as Postgres reads it with standard_conforming_strings on,
// calling visit with each token. It returns the first error visit returns and calls visit no
// further after one. Where scan.l would refuse the text - an unterminated literal, trailing
// junk after a number - the tokens carry on, the readers of a migration wanting what is there
// rather than Postgres's refusal; redactedQuery, which is shown texts Postgres
// has refused, reads the refusal with lexSQL instead.
func scanSQL(text string, visit func(sqlToken) error) error {
	var failure error
	lexSQL(text, true, func(token sqlToken) {
		if failure == nil {
			failure = visit(token)
		}
	}, nil)
	return failure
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

// blankComments blanks, in out at offset at, each comment of text, and when text is not a body
// itself, each comment of the body of each dollar quote in it, as WithoutComments says.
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
				// A dollar quote inside a body is a string to PL/pgSQL, kept whole.
				return
			}
			quoted := text[token.start:token.end]
			tag := quoted[:strings.IndexByte(quoted[1:], '$')+2]
			inner := quoted[len(tag):]
			// An unterminated quote runs to the end of text, with no closing tag to leave out.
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

// isDigit is scan.l's decdigit, [0-9].
func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// isIdentStart is scan.l's ident_start, [A-Za-z\200-\377_], which also starts a dollar-quote tag.
func isIdentStart(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_' || c >= 0x80
}

// isIdentCont is scan.l's ident_cont, [A-Za-z\200-\377_0-9\$].
func isIdentCont(c byte) bool { return isIdentStart(c) || isDigit(c) || c == '$' }

// reading is how scanl.go's transcription reads one text at one standard_conforming_strings:
// every token lexSQL hands out, in order, and the byte scan.l refused the text on, or -1.
type reading struct {
	tokens  []sqlToken
	failure int
}

// readingOf is text's reading at standardConformingStrings.
func readingOf(text string, standardConformingStrings bool) reading {
	return readingWith(text, standardConformingStrings, nil)
}

// readingWith is readingOf with hooks told the reading's work (lexHooks), nil but in the lexing
// tests.
func readingWith(text string, standardConformingStrings bool, hooks *lexHooks) reading {
	var r reading
	r.failure = lexSQL(text, standardConformingStrings, func(token sqlToken) {
		r.tokens = append(r.tokens, token)
	}, hooks)
	return r
}

// hiddenSpans returns, in order and merged where they overlap, the spans of text that off, its
// reading with standard_conforming_strings off, does not read as structure: a string,
// dollar-quoted or Unicode-escaped literal, or a comment. That is the reading in which a
// backslash inside a plain literal escapes the byte after it, so that a backslash before a quote
// carries that literal on to the next quote and moves where every literal after it starts - and
// where every comment after it starts with them, since a -- or a /* inside what the other reading
// is reading as a literal opens a comment here, and a comment's text can hold anything.
//
// The tail of a reading scan.l refuses is a span of its own, of either reading: from the byte
// scan.l raised its error on to the end of the text. Postgres read no further, so there are no
// tokens of its there to call structure, and the text that follows is whatever the session was
// about to have read - which is why it is covered rather than printed. onFailure is where the
// default reading was refused, or -1. The spans are copied into a slice of hiddenSpans' own and
// merged there, so off's tokens stay as they were for a caller that reads them after.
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
	// Only spans that overlap are merged, so that the loop below always has one span to ask
	// about and a comment which merely touches a literal stays the comment it is.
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

// redactedQuery is a session's query text with its literals, numbers and comments taken out, for a
// report read more widely than the database: each string literal, dollar-quoted literal and
// Unicode-escaped literal or identifier becomes ?, and so does each number, which scan.l reads
// whole with everything that belongs to it (1.5e3, 0x1F), but for a parameter's number ($1);
// each comment becomes one space, and each run of space one space. Keywords, identifiers, quoted
// identifiers, operators and punctuation stay, so the statement's shape and the names it touches
// can be read. A text cut short mid-literal, as pg_stat_activity cuts one at
// track_activity_query_size, loses the rest of that literal with it, since an unterminated
// literal takes the rest of the text.
//
// The holder session owns standard_conforming_strings and its query text does not carry it, so no
// one reading of that text can be trusted: a backslash before a closing quote ends the literal
// under the default reading, the setting on, and carries it on to the next quote under the other,
// which moves where the next literal of the statement starts, and with it where a comment opened
// in the bytes between them starts. A reading chosen literal by literal would therefore resume
// inside a literal or a comment of the reading Postgres used, and print its bytes. So the whole
// text is read twice instead, once at each setting (readingOf): the tokens are the default
// reading's, as they always were, and the spans held against them are the other reading's
// (hiddenSpans).
//
// The rule its loop (redactReadings) holds is that a byte is printed only where both readings
// read it as structure, which is to say outside every literal and every comment of either. The
// default reading's own literals and numbers each print one ?, its own comments and space one
// space; and a token any part of which the other reading holds inside a literal or a comment
// prints one ? standing for that whole span, after which every token starting before the span's
// end prints nothing. The one number printed as itself is a parameter's, which {param} reads as
// one token that holds no value a row could have put there. What is left to print is structure,
// or a name - a word, a quoted identifier - which is a name under both readings and which this
// report keeps on purpose.
//
// Which of ? and one space a disagreement becomes follows from what each reading saw. The other
// reading holding the bytes inside a literal makes them ?, a literal being where a value is, even
// where this reading reads space or a comment there. The other reading holding them inside a
// comment makes them ? only where this reading would have printed them: over this reading's own
// space or comment it hides nothing that was going to be printed, and those bytes stay the one
// space they have always been, so a comment both readings read as a comment collapses as it did
// before.
//
// A text Postgres refuses is not a text this report may skip: a session that errors inside a
// transaction keeps every lock it took before the error, sits idle in transaction (aborted), and
// pg_stat_activity holds its statement word for word, which is exactly the session a migration
// queues behind. Where scan.l raised its error, Postgres read no further, so from that byte on
// the text is covered by one ? rather than printed, under either reading: where the lexer cannot
// go on the report becomes more conservative, never less.
//
// That rule is the lexer's alone. A refusal the parser raises and the lexer does not - 1..10
// outside a PL/pgSQL for loop, a comma where a name was wanted - moves nothing, because where
// every literal and every comment of a text begins and ends is the lexer's and does not depend
// on the parser reaching it: the rule above, that a byte is printed only where both readings
// read it as structure, survives a parse error untouched. Hiding from a parse error instead
// would need a parser in here, which is a second thing to get wrong. A text such as
// select 1..e'…' '…\' , ' SECRET ' is therefore not hidden by its refusal: PostgreSQL refuses it
// at the .. , which is the parser's refusal and not the lexer's, and what keeps its secret is
// scanl.go reading the number as {numericfail} does - throwing the dots back and returning the
// number - rather than running a number over the dots and the e.
//
// Two properties follow. A query whose literals hold no backslash, and which neither reading is
// refused, is redacted byte for byte as the default reading alone redacts it, because the two
// readings then agree on where every literal and every comment ends. A query whose literal holds
// one can lose shape - a comma, a whole literal, or a comment's one space, swallowed into the
// single ? that covers the other reading's longer literal or the comment that literal's end
// opens - and loses no value.
func redactedQuery(text string) string {
	return redactReadings(text, readingOf(text, true), readingOf(text, false))
}

// redactedQueryWith is redactedQuery with hooks told the work of both its readings (lexHooks),
// nil but in the lexing tests.
func redactedQueryWith(text string, hooks *lexHooks) string {
	return redactReadings(text, readingWith(text, true, hooks), readingWith(text, false, hooks))
}

// redactReadings is redactedQuery's loop over the two readings of text: on, at
// standard_conforming_strings on, and off, at off. It changes neither reading, so a caller that
// reads both for itself as well (the two legs of redaction_differential_test.go) hands the same two
// here, and lexes the text once at each setting.
func redactReadings(text string, on, off reading) string {
	spans := hiddenSpans(text, on.failure, off)
	var out strings.Builder
	space := false
	covered := 0 // the end of the text the ? last written stands for
	at := 0      // the first span of the other reading that can still reach a token
	for _, token := range on.tokens {
		if token.start < covered {
			// This token's bytes sit inside a ? already written, so it prints nothing at all.
			continue
		}
		for at < len(spans) && spans[at].end <= token.start {
			at++
		}
		// Whether the other reading holds any of this token's bytes inside a literal or a
		// comment, and whether that span is a literal, which is where a value can be.
		hidden := at < len(spans) && spans[at].start < token.end
		hiddenValue := hidden && spans[at].kind != sqlComment
		switch {
		case !hiddenValue && (token.kind == sqlSpace || token.kind == sqlComment):
			// This reading prints none of these bytes itself, so a comment of the other reading
			// over them hides nothing that was going to be printed: they are the one space they
			// are when the two readings agree.
			space = true
		default:
			if space && out.Len() > 0 {
				out.WriteByte(' ')
			}
			space = false
			switch {
			case hidden:
				// The other reading holds these bytes inside a literal or a comment, or neither
				// reading holds any token there because scan.l stopped: one ? stands for all of
				// that span, and every token starting before its end prints nothing.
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

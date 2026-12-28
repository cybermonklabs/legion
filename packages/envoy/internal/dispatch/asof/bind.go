package asof

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const refusedStatementLength = 80

// Through is the last time a statement reads events of, for an argument of a function that searches public.events:
// Bind writes the cut in its place, and no time ends the read of a statement it does not bind. The events shadow still
// decides which events a bound statement reads, so the argument only keeps the function from finding those after the cut.
const Through = `('infinity'::timestamptz /* the cut */)`

// ListAsks is part of a statement that reads many asks at a cut. Bind then finds the past states of the asks whose ids
// the SQL array ids (text[]) holds in one call, where the asks shadow makes one call for each ask that it reads. The
// rows are the same whatever ids holds: an ask that it leaves out takes a call of its own. ids names each table by its
// schema, and can read the parameters of the statement and, in a WITH RECURSIVE statement, a member that reads no ask.
func ListAsks(ids string) string { return listedAsks.start + ids + listEnd }

// ListComments is ListAsks for the comments, and for the replies that settled a delivery. Its ids can read the asks
// shadow, by the name asks, where the statement names asks too.
func ListComments(ids string) string { return listedComments.start + ids + listEnd }

type RefusedError struct {
	Statement string
	Reason    string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("asof: a read at a cut does not run %q: %s", e.Statement, e.Reason)
}

// CutArgument is the timestamp a statement gives a function that reads history itself. It is null
// in a read of the present, and Bind writes the cut in its place.
const CutArgument = "nullif('dispatch_read_cut', 'dispatch_read_cut')::timestamptz"

// Bind puts the shadows at cut (Shadows) of the tables that sql names in front of sql, so that
// each of those tables reads as it stood at the cut.
//
//   - A table is named by a word of sql in any case, or by a quoted identifier in the table's own
//     case. A column, an alias or a schema-qualified name (public.events) of the same name names
//     the table too: the statement then does not read that shadow, which costs only its parse. A
//     table that sql reads only inside a function or a view is not named, and reads as it is now.
//   - The shadows keep the order of the shadows list, whatever order sql names them in.
//   - A statement that names no shadowed table gets no WITH list: Bind returns it with the cut in
//     place of each CutArgument, and otherwise unchanged.
//   - Leading whitespace and comments stay where they are, in front of the WITH list.
//   - A statement with its own leading WITH or WITH RECURSIVE list gets the shadows as the first
//     members of that list, and RECURSIVE stays. Its own members can then read the shadows.
//   - A statement whose first word is set, show, savepoint, release or rollback reads and sets no
//     table. Bind returns it unchanged: a WITH list in front of it is a syntax error. Bind refuses
//     those of them that can take a read out of its read-only transaction (below).
//
// Bind refuses, with a *RefusedError, a statement whose first word after its WITH list is not
// select, values, table or "(", a statement whose own WITH list holds an insert, update, delete
// or merge, a string that holds more than one statement, whether or not it names a shadowed
// table, and a statement that holds a U&"..." identifier, whose escapes can spell the name of any
// table. The decorator (Decorate) runs each read at a cut in a read-only transaction. A statement
// that Bind passes unchanged can take a read out of that transaction, so Bind refuses these too:
//
//   - A set statement whose next word, after any session or local, is transaction or
//     characteristics. As a transaction's first statement, set transaction read write makes the
//     transaction read-write, and so does set session characteristics as transaction read write
//     for the session's next transactions. Bind refuses each of these forms, whatever modes it
//     names: a list of modes can hold read write after other modes.
//   - A set statement that names the parameter transaction_read_only or
//     default_transaction_read_only. PostgreSQL matches a parameter's name in any case, so Bind
//     matches a word or a quoted identifier in any case.
//   - A rollback that does not roll back to a savepoint. It ends the transaction, and the
//     statements after it run outside it. Only rollback [work | transaction] to [savepoint] name
//     passes.
//
// Other settings pass, such as set local statement_timeout = '15s', and so do savepoint and
// release; pgmigrate.LeavesReadOnly gives the reason of each refusal above. Keywords are
// case-insensitive. Bind reads sql through internal/pgmigrate's transcription of PostgreSQL's
// lexer, scan.l (pgmigrate.Tokens), with standard_conforming_strings on, the default: a string
// literal, a quoted identifier and a dollar-quoted body are each one token and a comment is
// none, so a word inside any of them is not SQL to Bind and names no table. Bind refuses a text
// that scan.l refuses, such as a literal or a comment it does not close, $1events or e'\uD800',
// rather than send it unbound, and the refusal names the byte of sql where scan.l refuses it.
func Bind(sql string, cut Cut) (string, error) {
	sql = strings.ReplaceAll(sql, CutArgument, cut.Literal())
	r := reader{sql: sql, tokens: pgmigrate.Tokens(sql)}
	first := r.next()
	head := r.head(first)
	if reason := r.single(); reason != "" {
		return "", refuse(sql, first, reason)
	}
	if at := r.tokens.FailAt(); at >= 0 {
		return "", refuse(sql, first, fmt.Sprintf("PostgreSQL's lexer refuses it at byte %d of its text", at))
	}
	if first.Kind == pgmigrate.TokenEnd {
		return sql, nil
	}
	if r.tokens.UnicodeIdentifier() {
		return "", refuse(sql, first, `it holds a U&"..." identifier, whose escapes can spell the name of any table`)
	}
	if !head.with && head.main.Kind == pgmigrate.TokenWord && passes(sql[head.main.Start:head.main.End]) {
		if reason := pgmigrate.LeavesReadOnly(sql[head.main.Start:]); reason != "" {
			return "", refuse(sql, first, reason)
		}
		return sql, nil
	}
	if head.write != "" {
		return "", refuse(sql, first, "its WITH list holds a data-modifying "+head.write)
	}
	if !head.reads(sql) {
		return "", refuse(sql, first, head.notARead(sql))
	}
	sql = bindRankRevisionCut(sql, cut)
	if r.named == ([len(shadows)]bool{}) {
		return sql, nil
	}
	list := shadowList(cut, &r.named, sql)
	var bound string
	if head.with {
		bound = sql[:head.headerEnd] + " " + list + "," + sql[head.headerEnd:]
	} else {
		bound = sql[:first.Start] + "with " + list + "\n" + sql[first.Start:]
	}
	return strings.ReplaceAll(bound, Through, cut.Literal()), nil
}

func bindRankRevisionCut(sql string, cut Cut) string {
	const expression = "nullif('dispatch_rank_revision_cut', 'dispatch_rank_revision_cut')::timestamptz"
	if !strings.Contains(sql, expression) {
		return sql
	}
	tokens := pgmigrate.Tokens(sql)
	var bound strings.Builder
	literal := ""
	copied := 0
	for t := tokens.Next(); t.Kind != pgmigrate.TokenEnd; t = tokens.Next() {
		if t.Kind != pgmigrate.TokenWord || t.End-t.Start != len("nullif") || !strings.HasPrefix(sql[t.Start:], expression) {
			continue
		}
		start, end := t.Start, t.Start+len(expression)
		for t.End < end {
			t = tokens.Next()
		}
		if t.End != end {
			continue
		}
		if literal == "" {
			literal = cut.Literal()
		}
		bound.WriteString(sql[copied:start])
		bound.WriteString(literal)
		copied = end
	}
	if copied == 0 {
		return sql
	}
	bound.WriteString(sql[copied:])
	return bound.String()
}

func passes(word string) bool {
	for _, keyword := range [...]string{"set", "show", "savepoint", "release", "rollback"} {
		if strings.EqualFold(word, keyword) {
			return true
		}
	}
	return false
}

func refuse(sql string, first pgmigrate.Token, reason string) *RefusedError {
	statement := sql[first.Start:]
	characters := 0
	for index := range statement {
		if characters == refusedStatementLength {
			statement = statement[:index]
			break
		}
		characters++
	}
	return &RefusedError{Statement: statement, Reason: reason}
}

type statementHead struct {
	with      bool
	headerEnd int
	main      pgmigrate.Token
	write     string
}

func (h statementHead) reads(sql string) bool {
	switch h.main.Kind {
	case pgmigrate.TokenOpen:
		return true
	case pgmigrate.TokenWord:
		word := sql[h.main.Start:h.main.End]
		return strings.EqualFold(word, "select") || strings.EqualFold(word, "values") || strings.EqualFold(word, "table")
	}
	return false
}

func (h statementHead) notARead(sql string) string {
	word := "nothing"
	if h.main.Kind != pgmigrate.TokenEnd {
		word = strings.ToLower(sql[h.main.Start:h.main.End])
	}
	if h.with {
		return "after its WITH list it goes on with " + word + ", not with select, values, table or ("
	}
	return "it begins with " + word + ", not with select, values, table or ("
}

type reader struct {
	sql    string
	tokens pgmigrate.TokenReader
	named  [len(shadows)]bool
}

func (r *reader) next() pgmigrate.Token {
	t := r.tokens.Next()
	index := -1
	switch t.Kind {
	case pgmigrate.TokenWord:
		index = shadowNamed(r.sql[t.Start:t.End], false)
	case pgmigrate.TokenQuoted:
		index = shadowNamed(t.Identifier, true)
	}
	if index >= 0 {
		r.named[index] = true
	}
	return t
}

func (r *reader) head(first pgmigrate.Token) statementHead {
	if !r.isWord(first, "with") {
		return statementHead{main: first}
	}
	head := statementHead{with: true, headerEnd: first.End}
	t := r.next()
	if r.isWord(t, "recursive") {
		head.headerEnd = t.End
		t = r.next()
	}
	for {
		if t.Kind != pgmigrate.TokenWord && t.Kind != pgmigrate.TokenQuoted {
			head.main = t
			return head
		}
		t = r.next()
		if t.Kind == pgmigrate.TokenOpen {
			r.skipTo(t.Depth)
			t = r.next()
		}
		if !r.isWord(t, "as") {
			head.main = t
			return head
		}
		t = r.next()
		if r.isWord(t, "not") {
			t = r.next()
		}
		if r.isWord(t, "materialized") {
			t = r.next()
		}
		if t.Kind != pgmigrate.TokenOpen {
			head.main = t
			return head
		}
		member := r.head(r.next())
		if head.write == "" {
			head.write = member.write
		}
		if member.main.Kind == pgmigrate.TokenWord && head.write == "" {
			word := r.sql[member.main.Start:member.main.End]
			for _, keyword := range [...]string{"insert", "update", "delete", "merge"} {
				if strings.EqualFold(word, keyword) {
					head.write = keyword
				}
			}
		}
		if member.main.Kind != pgmigrate.TokenClose || member.main.Depth != t.Depth {
			r.skipTo(t.Depth)
		}
		t = r.next()
		if r.isWord(t, "search") {
			r.next()
			r.next()
			r.next()
			r.columns()
			r.next()
			t = r.next()
		}
		if r.isWord(t, "cycle") {
			r.columns()
			r.next()
			t = r.next()
			if r.isWord(t, "to") {
				for t.Kind != pgmigrate.TokenEnd && !r.isWord(t, "using") {
					t = r.next()
				}
			}
			r.next()
			t = r.next()
		}
		if t.Kind != pgmigrate.TokenComma {
			head.main = t
			return head
		}
		t = r.next()
	}
}

func (r *reader) columns() {
	r.next()
	for r.next().Kind == pgmigrate.TokenComma {
		r.next()
	}
}

func (r *reader) skipTo(depth int) {
	for {
		t := r.next()
		if t.Kind == pgmigrate.TokenEnd || (t.Kind == pgmigrate.TokenClose && t.Depth == depth) {
			return
		}
	}
}

func (r *reader) single() string {
	for t := r.next(); t.Kind != pgmigrate.TokenEnd; t = r.next() {
		if t.Kind != pgmigrate.TokenSemicolon {
			continue
		}
		t = r.next()
		for t.Kind == pgmigrate.TokenSemicolon {
			t = r.next()
		}
		if t.Kind != pgmigrate.TokenEnd {
			return "it holds more than one statement"
		}
		return ""
	}
	return ""
}

func (r *reader) isWord(t pgmigrate.Token, keyword string) bool {
	return t.Kind == pgmigrate.TokenWord && strings.EqualFold(r.sql[t.Start:t.End], keyword)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

package asof

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// refusedStatementLength is how many characters of a refused statement RefusedError names.
const refusedStatementLength = 80

// RefusedError is a statement that Bind does not bind: a read at a cut writes nothing, and a
// statement that Bind cannot read as one read is not sent at all. The store returns it before
// it sends anything.
type RefusedError struct {
	// Statement is the first 80 characters of the statement, from its first word. Leading
	// whitespace and comments are not part of it.
	Statement string
	// Reason says which rule refused the statement.
	Reason string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("asof: a read at a cut does not run %q: %s", e.Statement, e.Reason)
}

// Bind puts the shadows at cut (Shadows) of the tables that sql names in front of sql, so that
// each of those tables reads as it stood at the cut.
//
//   - A table is named by a word of sql in any case, or by a quoted identifier in the table's own
//     case. A column, an alias or a schema-qualified name (public.events) of the same name names
//     the table too: the statement then does not read that shadow, which costs only its parse. A
//     table that sql reads only inside a function or a view is not named, and reads as it is now.
//   - The shadows keep the order of the shadows list, whatever order sql names them in.
//   - A statement that names no shadowed table gets no WITH list: Bind returns it unchanged.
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
// table. The store runs each read at a cut in a read-only transaction. A statement that Bind
// passes unchanged can take a read out of that transaction, so Bind refuses these too:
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
//
// Bind writes the shadow of each entity with a typed history from its history reader: it is
// BindWith with every history fill done.
func Bind(sql string, cut Cut) (string, error) {
	return BindWith(sql, cut, store.AllHistoriesDone)
}

// BindWith is Bind with the shadow of each entity with a typed history (store.HistoryEntities)
// chosen by histories, the set of history fills done: its history reader where histories holds
// the entity's fill, else its payload derivation (shadow), which answers right while the fill is
// owed. The cut decorator binds each statement with the set it reads from the process's gate.
func BindWith(sql string, cut Cut, histories store.HistoryDone) (string, error) {
	r := reader{sql: sql, tokens: pgmigrate.Tokens(sql)}
	first := r.next()
	head := r.head(first)
	if reason := r.single(); reason != "" {
		return "", refuse(sql, first, reason)
	}
	if at := r.tokens.FailAt(); at >= 0 {
		return "", refuse(sql, first, fmt.Sprintf("PostgreSQL's lexer refuses it at byte %d of its text", at))
	}
	// A text of space and comments only holds no statement.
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
	if r.named == ([len(shadows)]bool{}) {
		return sql, nil
	}
	list := shadowList(cut, &r.named, histories)
	if head.with {
		return sql[:head.headerEnd] + " " + list + "," + sql[head.headerEnd:], nil
	}
	return sql[:first.Start] + "with " + list + "\n" + sql[first.Start:], nil
}

// passes reports whether a statement that begins with word reads and sets no table: Bind
// returns it unchanged.
func passes(word string) bool {
	for _, keyword := range [...]string{"set", "show", "savepoint", "release", "rollback"} {
		if strings.EqualFold(word, keyword) {
			return true
		}
	}
	return false
}

// refuse is the refusal of sql for reason, naming the statement from its first token.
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

// statementHead is what Bind reads from the front of a statement.
type statementHead struct {
	// with is whether the statement opens with its own WITH list, and headerEnd is where its
	// WITH or WITH RECURSIVE ends.
	with      bool
	headerEnd int
	// main is the first token after the WITH list, or the first token when there is none.
	main pgmigrate.Token
	// write is the keyword of a data-modifying member of the WITH list (insert, update, delete
	// or merge), or empty when the list holds none.
	write string
}

// reads reports whether the statement's first token after its WITH list begins a read.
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

// notARead says how a statement that does not begin a read begins.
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

// reader reads a statement's tokens with pgmigrate's TokenReader and marks each shadowed table
// that a word or a quoted identifier among them names.
type reader struct {
	sql    string
	tokens pgmigrate.TokenReader
	// named marks each shadowed table that a word or a quoted identifier of the tokens read so
	// far names, by its place in shadows.
	named [len(shadows)]bool
}

// next is the next token of the statement: a TokenEnd at its end. A word marks the shadowed
// table it names, and a quoted identifier the one its name names (shadowNamed). A U&"..."
// identifier has no name to the reader, and Bind refuses it.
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

// head reads a statement's WITH list, when it has one, from its first token, and leaves the
// reader after the first token that follows the list. A list that does not follow PostgreSQL's
// grammar ends at the token where it stops following it: PostgreSQL refuses that statement in
// any case.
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
		// name [ ( column, ... ) ] as [ [ not ] materialized ] ( statement )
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
		// [ search { breadth | depth } first by column, ... set column ]
		if r.isWord(t, "search") {
			r.next() // breadth or depth
			r.next() // first
			r.next() // by
			r.columns()
			r.next() // the sequence column
			t = r.next()
		}
		// [ cycle column, ... set column [ to value default value ] using column ]
		if r.isWord(t, "cycle") {
			r.columns()
			r.next() // the mark column
			t = r.next()
			if r.isWord(t, "to") {
				for t.Kind != pgmigrate.TokenEnd && !r.isWord(t, "using") {
					t = r.next()
				}
			}
			r.next() // the path column
			t = r.next()
		}
		if t.Kind != pgmigrate.TokenComma {
			head.main = t
			return head
		}
		t = r.next()
	}
}

// columns reads a list of column names, one or more separated by commas, and the set that
// follows the list in a search or cycle clause.
func (r *reader) columns() {
	r.next()
	for r.next().Kind == pgmigrate.TokenComma {
		r.next()
	}
}

// skipTo reads tokens until the ")" that closes the "(" opened at depth, or the end.
func (r *reader) skipTo(depth int) {
	for {
		t := r.next()
		if t.Kind == pgmigrate.TokenEnd || (t.Kind == pgmigrate.TokenClose && t.Depth == depth) {
			return
		}
	}
}

// single reads the rest of the statement and gives why it is more than one statement, or ""
// when it is one: a ";" followed by any token.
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

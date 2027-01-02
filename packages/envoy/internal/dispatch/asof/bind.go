package asof

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const refusedStatementLength = 80

type RefusedError struct {
	Statement string
	Reason    string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("asof: a read at a cut does not run %q: %s", e.Statement, e.Reason)
}

// Bind puts the shadows at cut of the tables that sql names in front of sql, so that
// each of those tables reads as it stood at the cut.
//
//   - A table is named by a word of sql in any case, or by a quoted identifier in the table's own
//     case. A column, an alias or a schema-qualified name (public.events) of the same name names
//     the table too: the statement then does not read that shadow, which costs only its parse. A
//     table that sql reads only inside a function or a view is not named, and reads as it is now.
//   - The shadows keep the order of the shadows list, whatever order sql names them in.
//   - A statement that names no shadowed table gets no WITH list: Bind returns it with the cut in
//     place of each store.CutArgument, and otherwise unchanged.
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
//
// The decorator binds the statement of a request with the rules of its reader (store.RequestRule), because the statement
// runs as the tables' owner, whom no row policy holds. Each shadow then holds the rows alone that the rule of its table lets
// through. So does a table with a rule and no shadow, which reads as it is now, and a table that the statement names with its
// schema, for its rows of today. Every other relation that the statement names is refused, unless readWithoutARule names it,
// its class says that it holds nothing of an item, or it is a member of the statement's own WITH list. Where readWithoutARule
// names a table that has a rule, only its name with the schema reads past the rule. A function of the schema that
// callableFunctions does not name is refused, and so is one of PostgreSQL or of an extension that reads a table or a file
// which the text does not name (refusedFunctions).
func Bind(sql string, cut Cut) (string, error) { return bind(sql, cut, false) }

func bind(sql string, cut Cut, asRequest bool) (string, error) {
	sql = strings.ReplaceAll(sql, store.CutArgument, cut.Literal())
	r := reader{sql: sql, tokens: pgmigrate.Tokens(sql), asRequest: asRequest, judge: judge{sql: sql}}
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
	if !head.with && head.main.IsWord(sql, "set", "show", "savepoint", "release", "rollback") {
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
	if r.judge.refusal != "" {
		return "", refuse(sql, first, r.judge.refusal)
	}
	members := r.judge.members
	if r.named != ([len(shadows)]bool{}) {
		members = append([]string{shadowList(cut, &r.named, asRequest)}, members...)
	}
	if len(members) == 0 {
		return sql, nil
	}
	list := strings.Join(members, ",\n")
	if head.with {
		return sql[:head.headerEnd] + " " + list + "," + r.judge.rewritten(head.headerEnd), nil
	}
	return sql[:first.Start] + "with " + list + "\n" + r.judge.rewritten(first.Start), nil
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
	return h.main.Kind == pgmigrate.TokenOpen || h.main.IsWord(sql, "select", "values", "table")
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
	sql       string
	tokens    pgmigrate.TokenReader
	named     [len(shadows)]bool
	asRequest bool
	judge     judge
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
	if r.asRequest {
		r.judge.see(t)
	}
	return t
}

func (r *reader) head(first pgmigrate.Token) statementHead {
	if !first.IsWord(r.sql, "with") {
		return statementHead{main: first}
	}
	head := statementHead{with: true, headerEnd: first.End}
	t := r.next()
	if t.IsWord(r.sql, "recursive") {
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
		if !t.IsWord(r.sql, "as") {
			head.main = t
			return head
		}
		t = r.next()
		if t.IsWord(r.sql, "not") {
			t = r.next()
		}
		if t.IsWord(r.sql, "materialized") {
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
		if head.write == "" && member.main.IsWord(r.sql, "insert", "update", "delete", "merge") {
			head.write = strings.ToLower(r.sql[member.main.Start:member.main.End])
		}
		if member.main.Kind != pgmigrate.TokenClose || member.main.Depth != t.Depth {
			r.skipTo(t.Depth)
		}
		t = r.next()
		if t.IsWord(r.sql, "search") {
			r.next()
			r.next()
			r.next()
			r.columns()
			r.next()
			t = r.next()
		}
		if t.IsWord(r.sql, "cycle") {
			r.columns()
			r.next()
			t = r.next()
			if t.IsWord(r.sql, "to") {
				for t.Kind != pgmigrate.TokenEnd && !t.IsWord(r.sql, "using") {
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

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

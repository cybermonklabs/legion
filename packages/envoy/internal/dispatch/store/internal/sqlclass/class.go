// Package sqlclass reads from the text of a SQL statement what the statement does to rows.
package sqlclass

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

// Class is what a statement does to rows.
type Class uint8

const (
	// Read changes no row and locks none.
	Read Class = iota
	// Lock locks a row, a table or an advisory key, and changes no row.
	Lock
	// Write changes a row of a table that is not bookkeeping, or is a statement that the reader
	// does not know.
	Write
	// Copy is a COPY ... FROM.
	Copy
	// Bookkeeping changes rows of bookkeeping tables alone (IsBookkeepingTable).
	Bookkeeping
)

func (c Class) String() string {
	switch c {
	case Read:
		return "Read"
	case Lock:
		return "Lock"
	case Write:
		return "Write"
	case Copy:
		return "Copy"
	case Bookkeeping:
		return "Bookkeeping"
	default:
		return "Unknown"
	}
}

// Function gives the class of a SQL function that a migration defines, by its name without its
// schema.
type Function func(name string) Class

// Call is the class of a call of the SQL function name, one of PostgreSQL's or a migration's.
func Call(name string, migration Function) Class {
	switch {
	case strings.HasPrefix(name, "lo_"), name == "loread", name == "lowrite":
		return Write
	}
	switch name {
	case "pg_advisory_lock", "pg_advisory_lock_shared", "pg_advisory_xact_lock", "pg_advisory_xact_lock_shared",
		"pg_try_advisory_lock", "pg_try_advisory_lock_shared", "pg_try_advisory_xact_lock", "pg_try_advisory_xact_lock_shared",
		"pg_advisory_unlock", "pg_advisory_unlock_shared", "pg_advisory_unlock_all":
		return Lock
	default:
		return migration(name)
	}
}

var bookkeepingTables = [...]string{
	"request_keys", "request_key_steps", "request_invocations", "request_invocation_steps", "doc_conditional_edit_queue",
}

// BookkeepingTables is the tables that hold request keys, invocations and queued conditional edits:
// a statement of the class Bookkeeping changes the rows of no other table.
func BookkeepingTables() [len(bookkeepingTables)]string { return bookkeepingTables }

// IsBookkeepingTable reports whether name, a table of the schema public, is one of BookkeepingTables.
func IsBookkeepingTable(name string) bool {
	tables := BookkeepingTables()
	return slices.Contains(tables[:], name)
}

// Result is what Inspect reads from a text. SelectInto is a SELECT ... INTO, which creates a table
// in SQL and assigns a variable in PL/pgSQL: Class leaves it out, since the text does not say which
// of the two reads it. ControlStart and ControlEnd are the place of the first command that begins or
// ends a transaction or a savepoint, and both are 0 where the text holds none. SetsModes is whether
// a SET of the text names the modes of a transaction (pgmigrate.LeavesReadOnly), which can make a
// read-only one writable, or the reader could not read the text whole; SET TRANSACTION SNAPSHOT names
// none. SetsUnbound is whether a RESET or a SET of the text names what a Snapshot keeps: those modes, the
// snapshot that it reads or transaction_isolation, or a setting whose name the reader does not decode.
// PreparesForPgx is whether a PREPARE of the text takes a name that pgx gives its own statements
// (stmtcache_ and stmt_), so that pgx would run it for another text. RunsBlock is whether the text runs a DO
// block, whose own statements Inspect does not read.
type Result struct {
	Class                    Class
	SelectInto               bool
	ControlStart, ControlEnd int
	SetsModes                bool
	SetsUnbound              bool
	PreparesForPgx           bool
	RunsBlock                bool
}

// SentClass is the class of r's text as Postgres reads it in SQL.
func (r Result) SentClass() Class {
	if r.SelectInto {
		return Write
	}
	return r.Class
}

// Inspect reads the statements of sql. A text of several statements has the class of the one that
// does the most, and a text that PostgreSQL's lexer refuses is a Write.
func Inspect(sql string, function Function) Result {
	r := reader{sql: sql, scan: pgmigrate.Tokens(sql), function: function}
	r.next = r.scan.Next()
	r.advance()
	for r.t.Kind != pgmigrate.TokenEnd {
		if r.t.Kind == pgmigrate.TokenSemicolon {
			r.advance()
			continue
		}
		r.control()
		r.statement(0)
	}
	complete := r.scan.Complete()
	r.result.SetsModes = r.result.SetsModes || !complete
	switch {
	case r.wrote || !complete:
		r.result.Class = Write
	case r.copied:
		r.result.Class = Copy
	case r.bookkeeping:
		r.result.Class = Bookkeeping
	case r.locked:
		r.result.Class = Lock
	}
	return r.result
}

type reader struct {
	sql                                string
	scan                               pgmigrate.TokenReader
	t, next                            pgmigrate.Token
	function                           Function
	wrote, copied, locked, bookkeeping bool
	result                             Result
}

func (r *reader) text(t pgmigrate.Token) string { return r.sql[t.Start:t.End] }

func (r *reader) word(t pgmigrate.Token, word string) bool {
	return t.Kind == pgmigrate.TokenWord && t.End-t.Start == len(word) && strings.EqualFold(r.text(t), word)
}

func (r *reader) advance() {
	r.t = r.next
	r.next = r.scan.Next()
}

func (r *reader) take(word string) bool {
	if !r.word(r.t, word) {
		return false
	}
	r.advance()
	return true
}

func identifier(t pgmigrate.Token) bool {
	return t.Kind == pgmigrate.TokenWord || t.Kind == pgmigrate.TokenQuoted
}

func (r *reader) name(t pgmigrate.Token) string {
	name, _ := t.Name(r.sql)
	return name
}

func (r *reader) control() {
	if r.result.ControlEnd != 0 || r.t.Kind != pgmigrate.TokenWord {
		return
	}
	end := r.t.End
	switch strings.ToLower(r.text(r.t)) {
	case "begin", "commit", "end", "rollback", "abort", "savepoint", "release":
	case "start", "prepare":
		if !r.word(r.next, "transaction") {
			return
		}
		end = r.next.End
	default:
		return
	}
	r.result.ControlStart, r.result.ControlEnd = r.t.Start, end
}

func (r *reader) atEnd(depth int) bool {
	return r.t.Kind == pgmigrate.TokenEnd || r.t.Kind == pgmigrate.TokenSemicolon ||
		(r.t.Kind == pgmigrate.TokenClose && r.t.Depth < depth)
}

func (r *reader) statement(depth int) {
	if r.atEnd(depth) {
		return
	}
	if r.take("with") && !r.with(depth) {
		r.wrote = true
		r.rest(depth)
		return
	}
	if r.t.Kind == pgmigrate.TokenOpen {
		r.advance()
		r.statement(depth + 1)
		if r.t.Kind == pgmigrate.TokenClose {
			r.advance()
		}
		r.rest(depth)
		return
	}
	head := r.t
	r.advance()
	switch {
	case r.word(head, "select"), r.word(head, "values"), r.word(head, "show"):
	case r.word(head, "reset"):
		r.result.SetsUnbound = true
	case r.word(head, "set") && !r.word(r.t, "constraints"):
		snapshot := r.word(r.t, "transaction") && r.word(r.next, "snapshot")
		if !r.take("local") {
			r.take("session")
		}
		name, readable := r.t.Name(r.sql)
		r.result.SetsUnbound = r.result.SetsUnbound || !readable || strings.EqualFold(name, "transaction_isolation")
		r.rest(depth)
		unbound := pgmigrate.LeavesReadOnly(r.sql[head.Start:r.t.Start]) != ""
		r.result.SetsUnbound = r.result.SetsUnbound || unbound
		r.result.SetsModes = r.result.SetsModes || !snapshot && unbound
	case r.word(head, "insert"), r.word(head, "merge"):
		r.writeTarget(r.take("into"))
	case r.word(head, "delete"):
		r.writeTarget(r.take("from"))
	case r.word(head, "update"):
		r.writeTarget(true)
		if !r.word(r.t, "set") {
			r.take("as")
			if identifier(r.t) {
				r.advance()
			}
		}
		if !r.take("set") {
			r.wrote = true
		}
	case r.word(head, "truncate"):
		r.take("table")
		for {
			r.writeTarget(true)
			if r.t.Kind != pgmigrate.TokenComma {
				break
			}
			r.advance()
		}
	case r.word(head, "copy"):
		for !r.atEnd(depth) && !(r.t.Depth == depth && (r.word(r.t, "from") || r.word(r.t, "to"))) {
			r.advance()
		}
		if r.take("from") {
			r.copied = true
		} else {
			r.wrote = true
		}
	case r.word(head, "create"):
		r.wrote = true
		if r.take("or") && !r.take("replace") {
			break
		}
		if r.take("function") || r.take("procedure") {
			r.routine(depth)
		}
	case r.word(head, "prepare"):
		r.wrote = true
		name, read := r.t.Name(r.sql)
		name = strings.ToLower(name)
		if !read || strings.HasPrefix(name, "stmtcache_") || strings.HasPrefix(name, "stmt_") {
			r.result.PreparesForPgx = true
		}
	case r.word(head, "do"):
		r.wrote = true
		r.result.RunsBlock = true
	case r.word(head, "lock"):
		r.locked = true
	case r.word(head, "declare"):
		r.declareCursor(depth)
	case r.word(head, "fetch"), r.word(head, "move"):
		r.fetchCursor(depth)
	case r.word(head, "close"):
		r.closeCursor(depth)
	default:
		r.wrote = true
	}
	r.rest(depth)
}

func (r *reader) routine(depth int) {
	for !r.atEnd(depth) {
		if r.t.Depth != depth || !r.word(r.t, "begin") || !r.word(r.next, "atomic") {
			r.advance()
			continue
		}
		r.advance()
		r.advance()
		for {
			if r.t.Kind == pgmigrate.TokenSemicolon {
				r.advance()
				continue
			}
			if r.atEnd(depth) || r.take("end") {
				return
			}
			r.statement(depth)
		}
	}
}

func (r *reader) with(depth int) bool {
	r.take("recursive")
	for {
		if !identifier(r.t) {
			return false
		}
		r.advance()
		if r.t.Kind == pgmigrate.TokenOpen {
			r.skipParens()
		}
		if !r.take("as") {
			return false
		}
		r.take("not")
		r.take("materialized")
		if r.t.Kind != pgmigrate.TokenOpen {
			return false
		}
		r.advance()
		r.statement(depth + 1)
		if r.t.Kind != pgmigrate.TokenClose || r.t.Depth != depth {
			return false
		}
		r.advance()
		if r.take("search") {
			if !r.through("set", depth) || !identifier(r.t) {
				return false
			}
			r.advance()
		}
		if r.take("cycle") {
			if !r.through("using", depth) || !identifier(r.t) {
				return false
			}
			r.advance()
		}
		if r.t.Kind != pgmigrate.TokenComma {
			return !r.atEnd(depth)
		}
		r.advance()
	}
}

func (r *reader) through(word string, depth int) bool {
	for !r.atEnd(depth) {
		if r.t.Depth == depth && r.take(word) {
			return true
		}
		r.advance()
	}
	return false
}

func (r *reader) skipParens() {
	depth := r.t.Depth + 1
	r.advance()
	for !r.atEnd(depth) {
		r.advance()
	}
	if r.t.Kind == pgmigrate.TokenClose {
		r.advance()
	}
}

func (r *reader) writeTarget(hasTarget bool) {
	if !hasTarget {
		r.wrote = true
		return
	}
	only := r.take("only") && r.t.Kind == pgmigrate.TokenOpen
	if only {
		r.advance()
	}
	if !identifier(r.t) {
		r.wrote = true
		return
	}
	first, last, parts := r.t, r.t, 1
	r.advance()
	for r.text(r.t) == "." && identifier(r.next) {
		last = r.next
		parts++
		r.advance()
		r.advance()
	}
	inPublic := parts == 1 || parts == 2 && r.name(first) == "public"
	if inPublic && IsBookkeepingTable(r.name(last)) {
		r.bookkeeping = true
	} else {
		r.wrote = true
	}
	if only && r.t.Kind == pgmigrate.TokenClose || r.text(r.t) == "*" {
		r.advance()
	}
}

func (r *reader) rest(depth int) {
	var previous pgmigrate.Token
	afterAs := false
	for !r.atEnd(depth) {
		switch {
		case r.t.Kind == pgmigrate.TokenOpen && r.word(r.next, "with"):
			inner := r.t.Depth + 1
			r.advance()
			r.statement(inner)
			if r.t.Kind == pgmigrate.TokenClose {
				r.advance()
			}
			previous, afterAs = pgmigrate.Token{}, false
			continue
		case r.word(r.t, "for"):
			r.advance()
			if r.take("update") || r.take("share") || r.take("key") && r.take("share") ||
				r.take("no") && r.take("key") && r.take("update") {
				r.locked = true
			}
			previous, afterAs = pgmigrate.Token{}, false
			continue
		case r.word(r.t, "into") && !afterAs && r.text(previous) != ".":
			r.result.SelectInto = true
		case identifier(r.t) && !afterAs &&
			(r.text(previous) == "." || r.next.Kind == pgmigrate.TokenOpen && r.text(previous) != "::"):
			switch Call(r.name(r.t), r.function) {
			case Write:
				r.wrote = true
			case Lock:
				r.locked = true
			}
		}
		afterAs = r.word(r.t, "as") && !afterAs && r.text(previous) != "."
		previous = r.t
		r.advance()
	}
}

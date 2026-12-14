// Package sqlclass reads the statement effects shared by the store and its function-list generator.
package sqlclass

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

type Class uint8

const (
	Read Class = iota
	Lock
	Write
	Copy
	Batch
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
	case Batch:
		return "Batch"
	case Bookkeeping:
		return "Bookkeeping"
	default:
		return "Unknown"
	}
}

// Function returns a known migration function's effect by its unqualified name.
type Function func(name string) Class

// Call returns the class of a named function, including PostgreSQL's lock and large-object functions.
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

var bookkeepingTables = [...]string{"request_keys", "request_key_steps", "doc_conditional_edit_queue"}

// BookkeepingTables returns the table names whose writes maintain the transaction machinery.
func BookkeepingTables() [len(bookkeepingTables)]string { return bookkeepingTables }

func IsBookkeepingTable(name string) bool { return slices.Contains(bookkeepingTables[:], name) }

// Result gives the class and the span of the first transaction-control command, if any.
type Result struct {
	Class                    Class
	ControlStart, ControlEnd int
}

// Inspect reads SQL with the asof tokenizer. When target is non-nil, it receives every write
// target read at a statement head or in a CTE, even on a text already known to write.
func Inspect(sql string, function Function, target func(string)) Result {
	r := reader{sql: sql, scan: asof.Tokens(sql), function: function, target: target}
	r.next = r.scan.Next()
	r.advance()
	for r.t.Kind != asof.End {
		if r.t.Kind == asof.Semicolon {
			r.advance()
			continue
		}
		r.control()
		r.statement(0)
	}
	switch {
	case r.wrote || !r.scan.Complete():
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
	scan                               asof.TokenIterator
	t, next                            asof.Token
	function                           Function
	target                             func(string)
	wrote, copied, locked, bookkeeping bool
	result                             Result
}

func (r *reader) text(t asof.Token) string { return r.sql[t.Start:t.End] }

func (r *reader) word(t asof.Token, word string) bool {
	return t.Kind == asof.Word && strings.EqualFold(r.text(t), word)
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

func identifier(t asof.Token) bool { return t.Kind == asof.Word || t.Kind == asof.Quoted }

func (r *reader) name(t asof.Token) string {
	text := r.text(t)
	if t.Kind == asof.Quoted {
		if len(text) < 2 || text[len(text)-1] != '"' {
			return ""
		}
		return strings.ReplaceAll(text[1:len(text)-1], `""`, `"`)
	}
	return strings.ToLower(text)
}

func (r *reader) control() {
	if r.result.ControlEnd != 0 || r.t.Kind != asof.Word {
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
	return r.t.Kind == asof.End || r.t.Kind == asof.Semicolon ||
		(r.t.Kind == asof.Close && r.t.Depth < depth)
}

// statement reads one top-level statement or a CTE body, leaving its delimiter for its caller.
func (r *reader) statement(depth int) {
	if r.atEnd(depth) {
		return
	}
	if r.take("with") && !r.with(depth) {
		r.wrote = true
		r.rest(depth)
		return
	}
	if r.t.Kind == asof.Open {
		r.advance()
		r.statement(depth + 1)
		if r.t.Kind == asof.Close {
			r.advance()
		}
		r.rest(depth)
		return
	}
	head := r.t
	r.advance()
	switch {
	case r.word(head, "select"), r.word(head, "values"), r.word(head, "show"):
	// PostgreSQL treats SET CONSTRAINTS as a separate command from variable-setting SET.
	case r.word(head, "set") && !r.word(r.t, "constraints"):
	case r.word(head, "insert"), r.word(head, "merge"):
		r.writeTarget(r.take("into"))
	case r.word(head, "delete"):
		r.writeTarget(r.take("from"))
	case r.word(head, "update"):
		r.writeTarget(true)
		// An UPDATE has SET after the relation and its optional alias, unlike a row lock.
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
			if r.t.Kind != asof.Comma {
				break
			}
			r.advance()
		}
	case r.word(head, "copy"):
		// FROM inside COPY (SELECT ... FROM ...) is not the direction of the copy.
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
	case r.word(head, "lock"):
		// TABLE is optional in LOCK's grammar.
		r.locked = true
	default:
		r.wrote = true
	}
	r.rest(depth)
}

// A SQL-standard routine body is part of CREATE, not a list of top-level statements.
// Its END follows a complete statement (or an empty body), unlike a CASE expression's END.
func (r *reader) routine(depth int) {
	for !r.atEnd(depth) {
		if r.t.Depth != depth || !r.word(r.t, "begin") || !r.word(r.next, "atomic") {
			r.advance()
			continue
		}
		r.advance()
		r.advance()
		for {
			if r.t.Kind == asof.Semicolon {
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

// with reads CTE declarations. An identifier followed by a column list here is not a function.
func (r *reader) with(depth int) bool {
	r.take("recursive")
	for {
		if !identifier(r.t) {
			return false
		}
		r.advance()
		if r.t.Kind == asof.Open {
			r.skipParens()
		}
		if !r.take("as") {
			return false
		}
		r.take("not")
		r.take("materialized")
		if r.t.Kind != asof.Open {
			return false
		}
		r.advance()
		r.statement(depth + 1)
		if r.t.Kind != asof.Close || r.t.Depth != depth {
			return false
		}
		r.advance()
		if r.take("search") {
			// SEARCH ... BY column [, ...] SET order_column.
			if !r.through("set", depth) || !identifier(r.t) {
				return false
			}
			r.advance()
		}
		if r.take("cycle") {
			// CYCLE column [, ...] SET mark [TO value DEFAULT value] USING path.
			if !r.through("using", depth) || !identifier(r.t) {
				return false
			}
			r.advance()
		}
		if r.t.Kind != asof.Comma {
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
	if r.t.Kind == asof.Close {
		r.advance()
	}
}

func (r *reader) writeTarget(hasTarget bool) {
	if !hasTarget {
		r.wrote = true
		return
	}
	only := r.take("only") && r.t.Kind == asof.Open
	if only {
		r.advance()
	}
	if !identifier(r.t) {
		r.wrote = true
		return
	}
	last := r.t
	r.advance()
	for r.text(r.t) == "." && identifier(r.next) {
		last = r.next
		r.advance()
		r.advance()
	}
	name := r.name(last)
	if r.target != nil {
		r.target(name)
	}
	if IsBookkeepingTable(name) {
		r.bookkeeping = true
	} else {
		r.wrote = true
	}
	if only && r.t.Kind == asof.Close || r.text(r.t) == "*" {
		r.advance()
	}
}

// rest reads expressions and nested queries. Keyword-like quoted identifiers never start a
// statement, and the scanner does not expose the contents of literals or comments as words.
func (r *reader) rest(depth int) {
	var previous asof.Token
	for !r.atEnd(depth) {
		switch {
		case r.t.Kind == asof.Open && r.word(r.next, "with"):
			inner := r.t.Depth + 1
			r.advance()
			r.statement(inner)
			if r.t.Kind == asof.Close {
				r.advance()
			}
			previous = asof.Token{}
			continue
		case r.word(r.t, "for"):
			r.advance()
			if r.take("update") || r.take("share") || r.take("key") && r.take("share") ||
				r.take("no") && r.take("key") && r.take("update") {
				r.locked = true
			}
			previous = asof.Token{}
			continue
		case r.next.Kind == asof.Open && identifier(r.t) && !r.word(previous, "as") && r.text(previous) != ":":
			switch Call(r.name(r.t), r.function) {
			case Write:
				r.wrote = true
			case Lock:
				r.locked = true
			}
		}
		previous = r.t
		r.advance()
	}
}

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

type Function func(name string) Class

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

func BookkeepingTables() [len(bookkeepingTables)]string { return bookkeepingTables }

func IsBookkeepingTable(name string) bool { return slices.Contains(bookkeepingTables[:], name) }

type Result struct {
	Class                    Class
	ControlStart, ControlEnd int
	SessionAdvisory          bool
	// SelectInto is a SELECT ... INTO, which creates a table in SQL and assigns a variable in
	// PL/pgSQL. Class leaves it out, since the text does not say which of the two reads it.
	SelectInto bool
}

// SentClass is the class of r's text as Postgres reads it in SQL.
func (r Result) SentClass() Class {
	if r.SelectInto {
		return Write
	}
	return r.Class
}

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
	case r.word(head, "set") && !r.word(r.t, "constraints"):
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
			if r.t.Kind != asof.Comma {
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
	case r.word(head, "lock"):
		r.locked = true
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

func (r *reader) rest(depth int) {
	var previous asof.Token
	afterAs := false
	for !r.atEnd(depth) {
		switch {
		case r.t.Kind == asof.Open && r.word(r.next, "with"):
			inner := r.t.Depth + 1
			r.advance()
			r.statement(inner)
			if r.t.Kind == asof.Close {
				r.advance()
			}
			previous, afterAs = asof.Token{}, false
			continue
		case r.word(r.t, "for"):
			r.advance()
			if r.take("update") || r.take("share") || r.take("key") && r.take("share") ||
				r.take("no") && r.take("key") && r.take("update") {
				r.locked = true
			}
			previous, afterAs = asof.Token{}, false
			continue
		case r.word(r.t, "into") && !afterAs && r.text(previous) != ".":
			r.result.SelectInto = true
		case r.next.Kind == asof.Open && identifier(r.t) && !afterAs && r.text(previous) != ":":
			switch r.name(r.t) {
			case "pg_advisory_lock", "pg_advisory_lock_shared", "pg_try_advisory_lock", "pg_try_advisory_lock_shared",
				"pg_advisory_unlock", "pg_advisory_unlock_shared", "pg_advisory_unlock_all":
				r.result.SessionAdvisory = true
			}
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

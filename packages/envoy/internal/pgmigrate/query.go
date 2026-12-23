package pgmigrate

// dml reads a statement whose head is a query's or a row write's: a top-level select … into is a
// CreateTable of its into's table, after the DML of its with's row writes (withWrites), every other
// a DML.
func (s *stmt) dml() {
	q := s.readQuery(0, len(s.toks))
	if q.into.ok {
		s.withWrites(q)
		table := q.into.name
		s.emit(CreateTable{Table: table, Temporary: q.intoTemporary || table.Schema == "pg_temp"}, s.all(), q.into.span())
		return
	}
	s.emitQuery(q)
}

// withWrites emits, for a select … into or a create table … as whose query's data-modifying with
// writes rows, the DML of those writes and their on conflict, which PostgreSQL runs with the query.
func (s *stmt) withWrites(q *queryRead) {
	if len(q.writes) == 0 && !q.unplaced {
		return
	}
	s.emitQuery(q)
}

// emitQuery emits q's DML, or an Unclassified where a token of its query stands in no place the
// reader reads (queryRead.unplaced), so the guard refuses it at any size.
func (s *stmt) emitQuery(q *queryRead) {
	if q.unplaced {
		s.unclassified()
		return
	}
	st := DML{Writes: q.writes, Conflicts: q.conflicts}
	if q.conflictPlaceholder {
		st.refusal = conflictRefusal
	}
	s.emit(st, s.all())
}

// queryRead is what readQuery reads of a statement's query or row write: each relation it writes,
// each insert's on conflict, and a top-level select's into.
type queryRead struct {
	writes              []RelationName
	conflicts           []Conflict
	into                nameRef
	intoTemporary       bool
	conflictPlaceholder bool // a template's insert whose on conflict table, target or constraint a placeholder stands for
	unplaced            bool // a with item's search clause whose tokens do not fit its grammar
}

// readQuery reads the query or row write from a up to b (DML.Writes).
func (s *stmt) readQuery(a, b int) *queryRead {
	q := &queryRead{}
	s.query(q, a, b, true)
	return q
}

// startsQuery says whether a query begins at i: a select, a values, a table or a with, or one in
// parentheses.
func (s *stmt) startsQuery(i int) bool {
	switch {
	case s.is(i, "select"), s.is(i, "values"), s.is(i, "table"), s.is(i, "with"):
		return true
	case s.punct(i, "("):
		return s.startsQuery(i + 1)
	}
	return false
}

// query reads the query or row write from a up to b. top says it is the statement's own.
func (s *stmt) query(q *queryRead, a, b int, top bool) {
	i := a
	if s.is(i, "with") {
		i = s.withList(q, i+1, b)
	}
	head, target := i, RelationName{}
	write := func(at int) int {
		if s.is(at, "only") {
			at++
		}
		n := s.name(at)
		if !n.ok {
			return at
		}
		target = n.name
		q.writes = append(q.writes, target)
		if at = n.to; s.punct(at, "*") {
			at++
		}
		return at
	}
	switch {
	case s.is(head, "insert", "into"):
		i = s.insertQuery(q, write(head+2), b)
	case s.is(head, "delete", "from"), s.is(head, "merge", "into"):
		i = write(head + 2)
	case s.is(head, "update"):
		i = write(head + 1)
	}
	s.clauses(q, i, b, s.word(head), target, top)
}

// insertQuery reads, from i after an insert's table, its alias, its column list and its
// overriding clause, then the with list its query may open with (PostgreSQL's insert_rest), and
// gives where the query's own head stands.
func (s *stmt) insertQuery(q *queryRead, i, b int) int {
	if s.is(i, "as") {
		i += 2
	}
	if s.punct(i, "(") && !s.startsQuery(i) {
		i = s.closing(i) + 1
	}
	if s.is(i, "overriding") {
		i += 3
	}
	if s.is(i, "with") {
		i = s.withList(q, i+1, b)
	}
	return i
}

// withList reads a with list from i, after its with, and gives where it ends, or b where it is not
// one. A recursive item's search clause is read by its grammar, search breadth | depth first by
// <column> [, <column> …] set <column>, since a column may be named set; one that does not fit it
// marks q unplaced.
func (s *stmt) withList(q *queryRead, i, b int) int {
	if s.is(i, "recursive") {
		i++
	}
	for {
		n := s.name(i)
		if !n.ok || len(n.parts) != 1 {
			return b
		}
		if i = n.to; s.punct(i, "(") {
			i = s.closing(i) + 1
		}
		if !s.is(i, "as") {
			return b
		}
		i++
		if s.is(i, "not", "materialized") {
			i += 2
		} else if s.is(i, "materialized") {
			i++
		}
		if !s.punct(i, "(") {
			return b
		}
		end := s.closing(i)
		s.query(q, i+1, end, false)
		i = end + 1
		if s.is(i, "search") {
			if i = s.searchClause(i, b); i < 0 {
				q.unplaced = true
				return b
			}
		}
		// using is reserved, so the first using ends a cycle clause's column lists.
		if s.is(i, "cycle") {
			if k := s.find(i, "using"); k >= 0 {
				i = k + 2
			}
		}
		if !s.punct(i, ",") {
			return i
		}
		i++
	}
}

// searchClause reads a with item's search breadth | depth first by <column> [, <column> …] set
// <column> from i, up to b, and gives where it ends, or -1 where its tokens do not fit that grammar
// or what follows it is no cycle clause, next item or query head.
func (s *stmt) searchClause(i, b int) int {
	column := func(at int) bool {
		return at < b && s.single(at) != "" && !(s.toks[at].kind == sqlWord && reservedKeywords[s.word(at)])
	}
	if !s.is(i+1, "breadth") && !s.is(i+1, "depth") || !s.is(i+2, "first", "by") {
		return -1
	}
	for i += 4; column(i); i += 2 {
		if !s.punct(i+1, ",") {
			break
		}
	}
	if !column(i) || !s.is(i+1, "set") || !column(i+2) {
		return -1
	}
	i += 3
	if i < b && !s.is(i, "cycle") && !s.punct(i, ",") && !s.startsQuery(i) &&
		!s.is(i, "insert") && !s.is(i, "update") && !s.is(i, "delete") && !s.is(i, "merge") {
		return -1
	}
	return i
}

// clauses reads the rest of a query from i up to b, whose head is head: each parenthesised query
// in it, a top-level select's into, and an insert's on conflict, of target.
func (s *stmt) clauses(q *queryRead, i, b int, head string, target RelationName, top bool) {
	for i < b {
		switch {
		case s.punct(i, "("):
			end := s.closing(i)
			s.parenthesised(q, i, end)
			i = end + 1
		case s.is(i, "into") && head == "select" && top && !s.pl && !q.into.ok:
			i = s.selectInto(q, i+1)
		case s.is(i, "on", "conflict") && head == "insert":
			if s.r.template && target.Placeholder != "" {
				q.conflictPlaceholder = true
			}
			from := i + 2
			for i = from; i < b && !s.is(i, "do"); i++ {
				if s.r.template && s.r.placeholderAt(s.toks, i) != "" {
					q.conflictPlaceholder = true
				}
			}
			conflict := Conflict{Table: target}
			if i > from {
				conflict.Target = s.sql[s.toks[from].start:s.toks[i-1].end]
			}
			q.conflicts = append(q.conflicts, conflict)
		default:
			i++
		}
	}
}

// parenthesised reads the parentheses from open to end: a query, or an expression whose
// parenthesised queries it reads.
func (s *stmt) parenthesised(q *queryRead, open, end int) {
	if s.startsQuery(open + 1) {
		s.query(q, open+1, end, false)
		return
	}
	s.expression(q, open+1, end)
}

// expression reads each parenthesised query of the expression from a up to b.
func (s *stmt) expression(q *queryRead, a, b int) {
	for i := a; i < b; i++ {
		if s.punct(i, "(") {
			end := s.closing(i)
			s.parenthesised(q, i, end)
			i = end
		}
	}
}

// selectInto reads a top-level select's into [temporary | temp | unlogged] [table] name from i.
func (s *stmt) selectInto(q *queryRead, i int) int {
	for s.is(i, "temporary") || s.is(i, "temp") || s.is(i, "unlogged") || s.is(i, "local") || s.is(i, "global") {
		q.intoTemporary = q.intoTemporary || s.is(i, "temporary") || s.is(i, "temp")
		i++
	}
	if s.is(i, "table") {
		i++
	}
	if q.into = s.name(i); !q.into.ok {
		return i
	}
	return q.into.to
}

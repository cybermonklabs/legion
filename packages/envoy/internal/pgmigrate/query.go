package pgmigrate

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

func (s *stmt) withWrites(q *queryRead) {
	if len(q.writes) == 0 && !q.unplaced {
		return
	}
	s.emitQuery(q)
}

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

type queryRead struct {
	writes              []RelationName
	conflicts           []Conflict
	into                nameRef
	intoTemporary       bool
	conflictPlaceholder bool
	unplaced            bool
}

func (s *stmt) readQuery(a, b int) *queryRead {
	q := &queryRead{}
	s.query(q, a, b, true)
	return q
}

func (s *stmt) startsQuery(i int) bool {
	switch {
	case s.is(i, "select"), s.is(i, "values"), s.is(i, "table"), s.is(i, "with"):
		return true
	case s.punct(i, "("):
		return s.startsQuery(i + 1)
	}
	return false
}

func (s *stmt) query(q *queryRead, a, b int, top bool) {
	i := a
	if s.is(i, "with") {
		i = s.withList(q, i+1, b)
		if i >= b || !(s.startsQuery(i) && !s.is(i, "with") ||
			s.is(i, "insert") || s.is(i, "update") || s.is(i, "delete") || s.is(i, "merge")) {
			q.unplaced = true
			return
		}
	}
	if s.punct(i, "(") && s.startsQuery(i+1) {
		end := s.closing(i)
		if end >= b {
			q.unplaced = true
			return
		}
		s.query(q, i+1, end, top)
		s.clauses(q, end+1, b, "", RelationName{}, false)
		return
	}
	head, target := i, RelationName{}
	switch {
	case s.is(head, "insert"), s.is(head, "delete"), s.is(head, "merge"), s.is(head, "update"):
		at := head + 1
		if !s.is(head, "update") {
			if s.is(head, "delete") {
				if !s.is(at, "from") {
					q.unplaced = true
					return
				}
			} else if !s.is(at, "into") {
				q.unplaced = true
				return
			}
			at++
		}
		relation, end, ok := s.relationExpr(at)
		if !ok || end > b || s.is(head, "insert") && (relation.only || s.punct(end-1, "*")) {
			q.unplaced = true
			return
		}
		target, i = relation.name, end
		q.writes = append(q.writes, target)
		i = s.queryAlias(q, i, b, s.is(head, "insert"))
		if s.is(head, "insert") {
			i = s.insertQuery(q, i, b)
		}
		if !s.queryTail(i, b, s.word(head)) {
			q.unplaced = true
			return
		}
	}
	s.clauses(q, i, b, s.word(head), target, top)
}

func (s *stmt) queryAlias(q *queryRead, i, b int, insert bool) int {
	if s.is(i, "as") {
		i++
		if i >= b || !s.relationIdentifier(i) {
			q.unplaced = true
			return b
		}
		return i + 1
	}
	if !insert && s.relationIdentifier(i) && !s.is(i, "set") && !s.is(i, "using") {
		return i + 1
	}
	return i
}

func (s *stmt) queryTail(i, b int, head string) bool {
	if i >= b {
		return head == "delete"
	}
	switch head {
	case "insert":
		return s.is(i, "default", "values") && i+2 <= b ||
			s.is(i, "values") && i+1 < b && s.punct(i+1, "(") ||
			s.startsQuery(i) && !s.is(i, "values")
	case "update":
		if !s.is(i, "set") || i+3 >= b {
			return false
		}
		assignment := i + 1
		if s.punct(assignment, "(") {
			assignment = s.closing(assignment) + 1
		} else {
			if !s.relationIdentifier(assignment) {
				return false
			}
			assignment++
			for assignment < b {
				switch {
				case s.punct(assignment, ".") && s.relationIdentifier(assignment+1):
					assignment += 2
				case s.punct(assignment, "["):
					assignment = s.closing(assignment) + 1
				default:
					return s.punct(assignment, "=") && assignment+1 < b
				}
			}
		}
		return s.punct(assignment, "=") && assignment+1 < b
	case "delete":
		return (s.is(i, "using") || s.is(i, "where") || s.is(i, "returning")) && i+1 < b
	case "merge":
		if !s.is(i, "using") || i+1 >= b {
			return false
		}
		tail := *s
		tail.toks = s.toks[:b]
		on, when := tail.find(i+1, "on"), tail.find(i+1, "when")
		return on > i+1 && on+1 < when && when+1 < b
	}
	return true
}

func (s *stmt) insertQuery(q *queryRead, i, b int) int {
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

func (s *stmt) withList(q *queryRead, i, b int) int {
	if s.is(i, "recursive") {
		i++
	}
	for {
		n := s.object(i)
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

func (s *stmt) clauses(q *queryRead, i, b int, head string, target RelationName, top bool) {
	output, operand := false, true
	for i < b {
		switch {
		case s.clause(i, "select"), s.clause(i, "returning"):
			output, operand = true, true
			i++
			if s.is(i, "all") || s.is(i, "distinct") {
				i++
				if s.is(i-1, "distinct") && s.is(i, "on") && s.punct(i+1, "(") {
					end, _, complete := s.expressionScope(i+1, b)
					if !complete {
						q.unplaced = true
						return
					}
					s.expression(q, i+2, end-1)
					i = end
				}
			}
		case s.clause(i, "from"), s.clause(i, "where"), s.clause(i, "group"), s.clause(i, "having"),
			s.clause(i, "window"), s.clause(i, "order"), s.clause(i, "limit"), s.clause(i, "offset"),
			s.clause(i, "fetch"), s.clause(i, "for"), s.clause(i, "union"), s.clause(i, "intersect"), s.clause(i, "except"):
			output, operand = false, true
			i++
		case s.punct(i, "("):
			end, _, complete := s.expressionScope(i, b)
			if !complete {
				q.unplaced = true
				return
			}
			s.parenthesised(q, i, end-1)
			i, operand = end, false
		case s.punct(i, "["), (!output || operand) && s.scopeKeyword(i, "case"):
			end, _, complete := s.expressionScope(i, b)
			if !complete {
				q.unplaced = true
				return
			}
			s.expression(q, i+1, end-1)
			i, operand = end, false
		case s.clause(i, "as") && i+1 < b && isNamePart(s.toks[i+1].kind):
			i, operand = i+2, false
		case s.clause(i, "into") && head == "select" && top && !s.pl && !q.into.ok:
			i = s.selectInto(q, i+1, b)
			output, operand = false, true
		case s.clause(i, "on", "conflict") && head == "insert":
			output, operand = false, true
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
		case output && s.punct(i, ","):
			i, operand = i+1, true
		case output && (s.operator(i) || s.is(i, "and") || s.is(i, "or") || s.is(i, "not") ||
			s.is(i, "is") || s.is(i, "in") || s.is(i, "at") || operandWords[s.word(i)]):
			i, operand = i+1, true
		default:
			i++
			operand = false
		}
	}
}

func (s *stmt) parenthesised(q *queryRead, open, end int) {
	if s.startsQuery(open + 1) {
		s.query(q, open+1, end, false)
		return
	}
	s.expression(q, open+1, end)
}

func (s *stmt) expression(q *queryRead, a, b int) {
	for i := a; i < b; i++ {
		if s.punct(i, "(") {
			end := s.closing(i)
			if end >= b {
				q.unplaced = true
				return
			}
			s.parenthesised(q, i, end)
			i = end
		}
	}
}

func (s *stmt) selectInto(q *queryRead, i, b int) int {
	for s.is(i, "temporary") || s.is(i, "temp") || s.is(i, "unlogged") || s.is(i, "local") || s.is(i, "global") {
		q.intoTemporary = q.intoTemporary || s.is(i, "temporary") || s.is(i, "temp")
		i++
	}
	if s.is(i, "table") {
		i++
	}
	if q.into = s.relationObject(i); !q.into.ok || q.into.to > b {
		q.into.ok = false
		q.unplaced = true
		return len(s.toks)
	}
	return q.into.to
}

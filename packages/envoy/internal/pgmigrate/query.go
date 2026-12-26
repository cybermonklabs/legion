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
	for i < b {
		switch {
		case s.clause(i, "select"), s.clause(i, "returning"):
			i = s.outputList(q, i, b)
			if q.unplaced {
				return
			}
		case s.punct(i, "("), s.punct(i, "["), s.scopeKeyword(i, "case"):
			i = s.queryScope(q, i, b)
			if q.unplaced {
				return
			}
		case s.clause(i, "as") && i+1 < b && isNamePart(s.toks[i+1].kind):
			i += 2
		case s.clause(i, "into") && head == "select" && top && !s.pl && !q.into.ok:
			i = s.selectInto(q, i+1, b)
		case s.clause(i, "on", "conflict") && head == "insert":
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

func (s *stmt) outputList(q *queryRead, i, b int) int {
	selectList := s.is(i, "select")
	i++
	bounded := *s
	bounded.toks = s.toks[:b]
	s = &bounded
	if selectList && (s.is(i, "all") || s.is(i, "distinct")) {
		distinct := s.is(i, "distinct")
		i++
		if distinct && s.is(i, "on") {
			if !s.punct(i+1, "(") {
				q.unplaced = true
				return b
			}
			i = s.queryScope(q, i+1, b)
		}
	}
	if !selectList && s.is(i, "with") {
		var complete bool
		i, complete = s.returningOptions(i, b)
		if !complete {
			q.unplaced = true
			return b
		}
	}
	if selectList && (i == b || s.outputEnd(i)) {
		return i
	}
	for i < b && !q.unplaced {
		from := i
		end, ok := s.outputExpression(i, b, 1)
		if !ok {
			q.unplaced = true
			return b
		}
		s.expression(q, from, end)
		i = end
		if s.is(i, "as") {
			i++
			if i >= b || !isNamePart(s.toks[i].kind) {
				q.unplaced = true
				return b
			}
			i++
		} else if !s.outputEnd(i) && s.outputLabel(i) {
			i++
		}
		if i == b || s.outputEnd(i) {
			return i
		}
		if !s.punct(i, ",") {
			q.unplaced = true
			return b
		}
		i++
	}
	q.unplaced = true
	return b
}

func (s *stmt) returningOptions(i, b int) (int, bool) {
	if !s.punct(i+1, "(") {
		return i, false
	}
	end, _, complete := s.expressionScope(i+1, b)
	if !complete {
		return end, false
	}
	for i += 2; i < end-1; {
		if (!s.is(i, "old") && !s.is(i, "new")) || !s.is(i+1, "as") || !s.relationIdentifier(i+2) {
			return end, false
		}
		i += 3
		if i == end-1 {
			return end, true
		}
		if !s.punct(i, ",") {
			return end, false
		}
		i++
	}
	return end, false
}

var asOnlyOutputLabels = wordSet(`array as char character create day except fetch filter for from grant
	group having hour intersect into isnull limit minute month notnull offset on order over overlaps
	precision returning second to union varying where window with within without year`)

func (s *stmt) outputLabel(i int) bool {
	return i < len(s.toks) && isNamePart(s.toks[i].kind) && !asOnlyOutputLabels[s.word(i)]
}

func (s *stmt) outputEnd(i int) bool {
	switch s.word(i) {
	case "from", "where", "group", "having", "window", "order", "limit", "offset", "fetch",
		"for", "union", "intersect", "except", "into", "returning":
		return true
	}
	return s.is(i, "on", "conflict") || s.is(i, "with", "data") || s.is(i, "with", "no", "data")
}

func (s *stmt) outputExpression(i, b, minimum int) (int, bool) {
	i, ok := s.outputOperand(i, b)
	for ok {
		i, ok = s.expressionPostfix(i, b)
		if !ok || i >= b {
			break
		}
		next, precedence, optional := i+1, 0, false
		switch {
		case s.is(i, "or"):
			precedence, optional = 1, true
		case s.is(i, "and"):
			precedence, optional = 2, true
		case s.is(i, "is"):
			if minimum > 3 {
				return i, true
			}
			negated := s.is(next, "not")
			if negated {
				next++
			}
			switch {
			case s.is(next, "distinct"):
				if !s.is(next+1, "from") {
					return next + 1, false
				}
				next, precedence = next+2, 3
			case s.is(next, "null"), s.is(next, "true"), s.is(next, "false"),
				s.is(next, "unknown"), s.is(next, "document"), s.is(next, "normalized"):
				i = next + 1
				continue
			case s.is(next, "nfc"), s.is(next, "nfd"), s.is(next, "nfkc"), s.is(next, "nfkd"):
				if !s.is(next+1, "normalized") {
					return next + 1, false
				}
				i = next + 2
				continue
			case s.is(next, "json"):
				i = next + 1
				if s.is(i, "value") || s.is(i, "array") || s.is(i, "object") || s.is(i, "scalar") {
					i++
				}
				if s.is(i, "with", "unique") || s.is(i, "without", "unique") {
					i += 2
					if s.is(i, "keys") {
						i++
					}
				}
				continue
			default:
				return i, !negated
			}
		case s.is(i, "isnull"), s.is(i, "notnull"):
			if minimum > 3 {
				return i, true
			}
			i++
			continue
		case s.is(i, "collate"):
			if !s.relationIdentifier(next) {
				return i, true
			}
			n := s.name(next)
			if !n.ok || n.to > b || s.punct(n.to, ".") {
				return n.to, false
			}
			i = n.to
			continue
		case s.is(i, "at", "local"):
			i += 2
			continue
		case s.is(i, "at", "time", "zone"):
			next, precedence = i+3, 5
		case s.is(i, "between"), s.is(i, "not", "between"):
			if minimum > 4 {
				return i, true
			}
			mandatory := s.is(i, "not")
			if mandatory {
				next++
			}
			if s.is(next, "symmetric") || s.is(next, "asymmetric") {
				next++
				mandatory = true
			}
			lower, complete := s.outputExpression(next, b, 3)
			if !complete && lower == next && !mandatory {
				return i, true
			}
			if !complete || !s.is(lower, "and") {
				return lower, false
			}
			i, ok = s.outputExpression(lower+1, b, 5)
			continue
		case s.is(i, "in"), s.is(i, "like"), s.is(i, "ilike"), s.is(i, "similar"),
			s.is(i, "not", "in"), s.is(i, "not", "like"), s.is(i, "not", "ilike"), s.is(i, "not", "similar"):
			if minimum > 4 {
				return i, true
			}
			mandatory := s.is(i, "not")
			if mandatory {
				next++
			}
			pattern := !s.is(next-1, "in")
			if !pattern {
				if !s.punct(next, "(") {
					return i, !mandatory
				}
				if s.punct(next+1, ")") {
					return next + 2, false
				}
				mandatory = true
			}
			if s.is(next-1, "similar") {
				if !s.is(next, "to") {
					return i, !mandatory
				}
				next++
				mandatory = true
			}
			end, complete := s.outputExpression(next, b, 5)
			if !complete && end == next && !mandatory {
				return i, true
			}
			i, ok = end, complete
			if ok && pattern && s.is(i, "escape") {
				i, ok = s.outputExpression(i+1, b, 5)
			}
			continue
		case s.is(i, "overlaps"):
			precedence = 4
		case s.is(i, "operator") && s.punct(i+1, "("):
			var complete bool
			next, _, complete = s.expressionScope(i+1, b)
			if !complete {
				return next, false
			}
			precedence = 5
		case s.operator(i):
			precedence = 5
		default:
			return i, true
		}
		if precedence < minimum {
			return i, true
		}
		end, complete := s.outputExpression(next, b, precedence+1)
		if !complete && end == next && optional {
			return i, true
		}
		i, ok = end, complete
	}
	return i, ok && i <= b
}

func (s *stmt) outputOperand(i, b int) (int, bool) {
	for i < b && (s.is(i, "not") || s.operator(i) && !s.punct(i, "*")) {
		i++
	}
	if i >= b {
		return b, false
	}
	if s.punct(i, "*") {
		return i + 1, true
	}
	if s.is(i, "operator") && s.punct(i+1, "(") {
		end, _, complete := s.expressionScope(i+1, b)
		if !complete {
			return end, false
		}
		return s.outputOperand(end, b)
	}
	if (s.is(i, "any") || s.is(i, "some") || s.is(i, "all")) && s.punct(i+1, "(") {
		end, _, complete := s.expressionScope(i+1, b)
		return end, complete && end > i+3
	}
	return s.bPrimary(i, b)
}

func (s *stmt) queryScope(q *queryRead, i, b int) int {
	end, _, complete := s.expressionScope(i, b)
	if !complete {
		q.unplaced = true
		return b
	}
	switch {
	case s.punct(i, "("):
		s.parenthesised(q, i, end-1)
	case s.scopeKeyword(i, "case"):
		for j := i + 1; j < end-1; {
			switch {
			case s.scopeKeyword(j, "on", "conflict"), s.scopeKeyword(j, "returning"), s.scopeKeyword(j, "into"):
				q.unplaced = true
				return b
			case s.punct(j, "("), s.punct(j, "["), s.scopeKeyword(j, "case"):
				j = s.queryScope(q, j, end-1)
			default:
				j++
			}
		}
	default:
		s.expression(q, i+1, end-1)
	}
	return end
}

func (s *stmt) parenthesised(q *queryRead, open, end int) {
	if s.startsQuery(open + 1) {
		s.query(q, open+1, end, false)
		return
	}
	s.expression(q, open+1, end)
}

func (s *stmt) expression(q *queryRead, a, b int) {
	for i := a; i < b; {
		if s.punct(i, "(") || s.punct(i, "[") || s.scopeKeyword(i, "case") {
			i = s.queryScope(q, i, b)
		} else {
			i++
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

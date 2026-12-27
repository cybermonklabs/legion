package pgmigrate

func (s *stmt) dml() {
	q := s.readQuery(0, len(s.toks))
	if q.failure != queryOK {
		s.emitQuery(q)
		return
	}
	if q.into.ok {
		s.withWrites(q)
		table := q.into.name
		s.emit(CreateTable{Table: table, Temporary: q.intoTemporary || table.Schema == "pg_temp"}, s.all(), q.into.span())
		return
	}
	s.emitQuery(q)
}

func (s *stmt) withWrites(q *queryRead) {
	if len(q.writes) != 0 || q.failure != queryOK {
		s.emitQuery(q)
	}
}

func (s *stmt) emitQuery(q *queryRead) {
	switch q.failure {
	case queryKeyword:
		s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicKeyword})
		return
	case queryUnknown:
		s.unclassified()
		return
	}
	st := DML{Writes: q.writes, Conflicts: q.conflicts}
	if q.conflictPlaceholder {
		st.refusal = conflictRefusal
	}
	s.emit(st, s.all())
}

type queryFailure uint8

const (
	queryOK queryFailure = iota
	queryUnknown
	queryKeyword
)

type queryRead struct {
	writes              []RelationName
	conflicts           []Conflict
	into                nameRef
	intoTemporary       bool
	conflictPlaceholder bool
	failure             queryFailure
}

func (q *queryRead) fail(why queryFailure) {
	if q.failure == queryOK {
		q.failure = why
	}
}

func (s *stmt) readQuery(a, b int) *queryRead {
	q := &queryRead{}
	s.bounded(b).query(q, a, b, true)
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

func (s *stmt) queryHead(q *queryRead, i, b int) bool {
	if i >= b {
		q.fail(queryUnknown)
		return false
	}
	if s.r.placeholderAt(s.toks, i) != "" {
		q.fail(queryKeyword)
		return false
	}
	if s.startsQuery(i) || s.is(i, "insert") || s.is(i, "update") || s.is(i, "delete") || s.is(i, "merge") || s.is(i, "call") {
		if s.is(i, "values") {
			s.toks[i].syntax = true
		}
		return true
	}
	q.fail(queryUnknown)
	return false
}

func (s *stmt) query(q *queryRead, a, b int, top bool) {
	if q.failure != queryOK || !s.queryHead(q, a, b) {
		return
	}
	i := a
	if s.is(i, "with") {
		i = s.withList(q, i+1, b)
		if !s.queryHead(q, i, b) || s.is(i, "with") {
			q.fail(queryUnknown)
			return
		}
		if q.failure != queryOK {
			return
		}
	}
	if s.punct(i, "(") {
		end := s.closing(i)
		if end >= b {
			q.fail(queryUnknown)
			return
		}
		s.bounded(end).query(q, i+1, end, top)
		s.clauses(q, end+1, b, "", false)
		return
	}
	head := i
	switch {
	case s.is(head, "insert"), s.is(head, "delete"), s.is(head, "merge"), s.is(head, "update"):
		at := head + 1
		if !s.is(head, "update") {
			word := "into"
			if s.is(head, "delete") {
				word = "from"
			}
			if !s.keyword(q, at, word) {
				return
			}
			at++
		}
		relation, end, ok := s.relationExpr(at)
		if !ok || end > b || s.is(head, "insert") && (relation.only || s.punct(end-1, "*")) {
			q.fail(queryUnknown)
			return
		}
		target := relation.name
		i = end
		q.writes = append(q.writes, target)
		i = s.queryAlias(q, i, b, s.is(head, "insert"))
		if s.is(head, "insert") {
			i = s.insertQuery(q, i, b)
			i = s.insertSource(q, i, b)
			s.insertTail(q, i, b, target)
			return
		}
		if s.r.placeholderAt(s.toks, i) != "" {
			q.fail(queryKeyword)
			return
		}
		if !s.queryTail(i, b, s.word(head)) {
			q.fail(queryUnknown)
			return
		}
	}
	s.clauses(q, i, b, s.word(head), top)
}

func (s *stmt) keyword(q *queryRead, i int, word string) bool {
	if s.r.placeholderAt(s.toks, i) != "" {
		q.fail(queryKeyword)
		return false
	}
	if !s.is(i, word) {
		q.fail(queryUnknown)
		return false
	}
	return true
}

func (s *stmt) queryAlias(q *queryRead, i, b int, insert bool) int {
	if s.is(i, "as") {
		i++
		if i >= b || !s.relationIdentifier(i) {
			q.fail(queryUnknown)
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
		tail := s.bounded(b)
		on, when := tail.find(i+1, "on"), tail.find(i+1, "when")
		return on > i+1 && on+1 < when && when+1 < b
	}
	return true
}

func (s *stmt) insertQuery(q *queryRead, i, b int) int {
	if s.punct(i, "(") && !s.startsQuery(i) {
		end := s.closing(i)
		if end >= b {
			q.fail(queryUnknown)
			return b
		}
		i = end + 1
	}
	if s.is(i, "overriding") {
		if (!s.is(i+1, "system") && !s.is(i+1, "user")) || !s.keyword(q, i+2, "value") {
			q.fail(queryUnknown)
			return b
		}
		i += 3
	}
	return i
}

func (s *stmt) withList(q *queryRead, i, b int) int {
	if s.is(i, "recursive") {
		i++
	}
	for q.failure == queryOK {
		n := s.object(i)
		if !n.ok || len(n.parts) != 1 || n.to > b {
			q.fail(queryUnknown)
			return b
		}
		if i = n.to; s.punct(i, "(") {
			i = s.closing(i) + 1
		}
		if !s.keyword(q, i, "as") {
			return b
		}
		i++
		if s.is(i, "not") {
			if !s.keyword(q, i+1, "materialized") {
				return b
			}
			i += 2
		} else if s.is(i, "materialized") {
			i++
		}
		if !s.punct(i, "(") {
			q.fail(queryUnknown)
			return b
		}
		end := s.closing(i)
		if end >= b {
			q.fail(queryUnknown)
			return b
		}
		s.bounded(end).query(q, i+1, end, false)
		i = end + 1
		if s.is(i, "search") {
			if i = s.searchClause(i, b); i < 0 {
				q.fail(queryUnknown)
				return b
			}
		}
		if s.is(i, "cycle") {
			if k := s.bounded(b).find(i, "using"); k >= 0 && k+1 < b {
				i = k + 2
			} else {
				q.fail(queryUnknown)
				return b
			}
		}
		if !s.punct(i, ",") {
			return i
		}
		i++
	}
	return b
}

func (s *stmt) insertSource(q *queryRead, i, b int) int {
	if q.failure != queryOK {
		return b
	}
	if s.is(i, "default") {
		if !s.keyword(q, i+1, "values") {
			return b
		}
		return i + 2
	}
	return s.sourceQuery(q, i, b)
}

func (s *stmt) sourceQuery(q *queryRead, i, b int) int {
	if !s.queryHead(q, i, b) {
		return b
	}
	if s.is(i, "with") {
		i = s.withList(q, i+1, b)
		if !s.queryHead(q, i, b) {
			return b
		}
	}
	switch {
	case s.punct(i, "("):
		end := s.closing(i)
		if end >= b {
			q.fail(queryUnknown)
			return b
		}
		next := s.bounded(end).sourceQuery(q, i+1, end)
		if next != end {
			q.fail(queryUnknown)
		}
		i = end + 1
	case s.is(i, "select"):
		i = s.outputList(q, i, b)
		if s.is(i, "from") {
			i = s.tableList(q, i+1, b)
		}
	case s.is(i, "values"):
		i++
		for {
			if !s.punct(i, "(") {
				q.fail(queryUnknown)
				return b
			}
			end := s.closing(i)
			if end >= b || end == i+1 {
				q.fail(queryUnknown)
				return b
			}
			s.expression(q, i+1, end)
			i = end + 1
			if !s.punct(i, ",") {
				break
			}
			i++
		}
	case s.is(i, "table"):
		_, end, ok := s.relationExpr(i + 1)
		if !ok || end > b {
			q.fail(queryUnknown)
			return b
		}
		i = end
	default:
		q.fail(queryUnknown)
		return b
	}
	for i < b && q.failure == queryOK {
		switch {
		case s.is(i, "on"), s.is(i, "returning"):
			return i
		case s.r.placeholderAt(s.toks, i) != "":
			q.fail(queryKeyword)
			return b
		case s.is(i, "union"), s.is(i, "intersect"), s.is(i, "except"):
			i++
			if s.is(i, "all") || s.is(i, "distinct") {
				i++
			}
			return s.sourceQuery(q, i, b)
		case s.is(i, "where"), s.is(i, "having"):
			i = s.qualification(q, i+1, b)
		case s.punct(i, "("), s.punct(i, "["), s.scopeKeyword(i, "case"):
			i = s.queryScope(q, i, b)
		case s.is(i, "group"), s.is(i, "order"):
			group := s.is(i, "group")
			if !s.keyword(q, i+1, "by") {
				return b
			}
			i += 2
			if group && (s.is(i, "all") || s.is(i, "distinct")) {
				i++
			}
			i = s.sourceExpressions(q, i, b, !group)
		case s.is(i, "window"):
			i = s.sourceWindows(q, i+1, b)
		case s.is(i, "limit"):
			if s.is(i+1, "all") {
				i += 2
			} else {
				i = s.qualification(q, i+1, b)
			}
		case s.is(i, "offset"):
			i = s.qualification(q, i+1, b)
			if s.is(i, "row") || s.is(i, "rows") {
				i++
			}
		case s.is(i, "fetch"):
			i = s.sourceFetch(q, i+1, b)
		case s.is(i, "for"):
			i = s.sourceLock(q, i+1, b)
		default:
			q.fail(queryUnknown)
			return b
		}
	}
	return i
}

func (s *stmt) sourceExpressions(q *queryRead, i, b int, ordered bool) int {
	for {
		if s.is(i, "grouping", "sets") && s.punct(i+2, "(") {
			i = s.queryScope(q, i+2, b)
		} else {
			i = s.qualification(q, i, b)
		}
		if ordered {
			switch {
			case s.is(i, "asc"), s.is(i, "desc"):
				i++
			case s.is(i, "using"):
				i++
				if s.is(i, "operator") && s.punct(i+1, "(") {
					i = s.queryScope(q, i+1, b)
				} else if s.operator(i) {
					i++
				} else {
					q.fail(queryUnknown)
					return b
				}
			}
			if s.is(i, "nulls") {
				if !s.is(i+1, "first") && !s.is(i+1, "last") {
					q.fail(queryUnknown)
					return b
				}
				i += 2
			}
		}
		if q.failure != queryOK || !s.punct(i, ",") {
			return i
		}
		i++
	}
}

func (s *stmt) sourceWindows(q *queryRead, i, b int) int {
	for {
		if i >= b || !isNamePart(s.toks[i].kind) || !s.keyword(q, i+1, "as") || !s.punct(i+2, "(") {
			q.fail(queryUnknown)
			return b
		}
		i = s.queryScope(q, i+2, b)
		if !s.punct(i, ",") || q.failure != queryOK {
			return i
		}
		i++
	}
}

func (s *stmt) sourceFetch(q *queryRead, i, b int) int {
	if !s.is(i, "first") && !s.is(i, "next") {
		if s.r.placeholderAt(s.toks, i) != "" {
			q.fail(queryKeyword)
		} else {
			q.fail(queryUnknown)
		}
		return b
	}
	i++
	if !s.is(i, "row") && !s.is(i, "rows") {
		i = s.qualification(q, i, b)
	}
	if !s.is(i, "row") && !s.is(i, "rows") {
		q.fail(queryUnknown)
		return b
	}
	i++
	if s.is(i, "only") {
		return i + 1
	}
	if s.is(i, "with", "ties") {
		return i + 2
	}
	q.fail(queryUnknown)
	return b
}

func (s *stmt) sourceLock(q *queryRead, i, b int) int {
	switch {
	case s.is(i, "no", "key", "update"):
		i += 3
	case s.is(i, "key", "share"):
		i += 2
	case s.is(i, "update"), s.is(i, "share"):
		i++
	default:
		if s.r.placeholderAt(s.toks, i) != "" {
			q.fail(queryKeyword)
		} else {
			q.fail(queryUnknown)
		}
		return b
	}
	if s.is(i, "of") {
		for {
			n := s.name(i + 1)
			if !n.ok || n.to > b {
				q.fail(queryUnknown)
				return b
			}
			i = n.to
			if !s.punct(i, ",") {
				break
			}
		}
	}
	if s.is(i, "nowait") {
		i++
	} else if s.is(i, "skip") {
		if !s.keyword(q, i+1, "locked") {
			return b
		}
		i += 2
	}
	return i
}

func (s *stmt) tableList(q *queryRead, i, b int) int {
	for {
		i = s.joinedTable(q, i, b)
		if q.failure != queryOK || !s.punct(i, ",") {
			return i
		}
		i++
	}
}

func (s *stmt) joinedTable(q *queryRead, i, b int) int {
	i = s.tableFactor(q, i, b)
	for i < b && q.failure == queryOK {
		j, qualified := i, true
		switch {
		case s.is(j, "cross"):
			qualified = false
			j++
		case s.is(j, "natural"):
			qualified = false
			j++
			if s.is(j, "inner") || s.is(j, "left") || s.is(j, "right") || s.is(j, "full") {
				j++
				if s.is(j, "outer") {
					j++
				}
			}
		case s.is(j, "inner"), s.is(j, "left"), s.is(j, "right"), s.is(j, "full"):
			j++
			if s.is(j, "outer") {
				j++
			}
		}
		if j == i && !s.is(j, "join") {
			return i
		}
		if !s.keyword(q, j, "join") {
			return b
		}
		i = s.tableFactor(q, j+1, b)
		if !qualified || q.failure != queryOK {
			continue
		}
		switch {
		case s.is(i, "on"):
			i = s.qualification(q, i+1, b)
		case s.is(i, "using") && s.punct(i+1, "("):
			end := s.closing(i + 1)
			if end >= b {
				q.fail(queryUnknown)
				return b
			}
			i = end + 1
			if s.is(i, "as") {
				if i+1 >= b || !isNamePart(s.toks[i+1].kind) {
					q.fail(queryUnknown)
					return b
				}
				i += 2
			}
		default:
			if s.r.placeholderAt(s.toks, i) != "" {
				q.fail(queryKeyword)
			} else {
				q.fail(queryUnknown)
			}
			return b
		}
	}
	return i
}

func (s *stmt) tableFactor(q *queryRead, i, b int) int {
	if s.is(i, "lateral") {
		i++
	}
	if i >= b {
		q.fail(queryUnknown)
		return b
	}
	switch {
	case s.is(i, "rows", "from") && s.punct(i+2, "("):
		i = s.queryScope(q, i+2, b)
		if s.is(i, "with", "ordinality") {
			i += 2
		}
	case s.punct(i, "("):
		end := s.closing(i)
		if end >= b {
			q.fail(queryUnknown)
			return b
		}
		inside := s.bounded(end)
		if s.startsQuery(i+1) || s.placeholderQueryHead(i+1, end) {
			inside.query(q, i+1, end, false)
		} else if next := inside.tableList(q, i+1, end); next != end {
			q.fail(queryUnknown)
		}
		i = end + 1
	default:
		from := i
		_, end, ok := s.relationExpr(i)
		if !ok || end > b {
			q.fail(queryUnknown)
			return b
		}
		i = end
		if s.punct(i, "(") {
			delete(s.r.objects, s.toks[from].id)
			i = s.queryScope(q, i, b)
			if s.is(i, "with", "ordinality") {
				i += 2
			}
		}
	}
	if s.is(i, "as") {
		if i+1 >= b || !isNamePart(s.toks[i+1].kind) {
			q.fail(queryUnknown)
			return b
		}
		i += 2
	} else if s.relationIdentifier(i) && !s.is(i, "tablesample") && !s.outputEnd(i) {
		i++
	}
	if s.punct(i, "(") {
		end := s.closing(i)
		if end >= b {
			q.fail(queryUnknown)
			return b
		}
		i = end + 1
	}
	if s.is(i, "tablesample") {
		n := s.name(i + 1)
		if !n.ok || !s.punct(n.to, "(") {
			q.fail(queryUnknown)
			return b
		}
		i = s.queryScope(q, n.to, b)
		if s.is(i, "repeatable") && s.punct(i+1, "(") {
			i = s.queryScope(q, i+1, b)
		}
	}
	return i
}

func (s *stmt) insertTail(q *queryRead, i, b int, target RelationName) {
	if q.failure != queryOK {
		return
	}
	if s.is(i, "on") {
		if !s.keyword(q, i+1, "conflict") {
			return
		}
		i = s.onConflict(q, i+2, b, target)
		if !s.keyword(q, i, "do") {
			return
		}
		i++
		switch {
		case s.is(i, "nothing"):
			i++
		case s.is(i, "update"):
			i++
			if !s.keyword(q, i, "set") || !s.queryTail(i, b, "update") {
				q.fail(queryUnknown)
				return
			}
			i = s.updateAssignments(q, i+1, b)
			if s.is(i, "where") {
				i = s.qualification(q, i+1, b)
			}
		default:
			if s.r.placeholderAt(s.toks, i) != "" {
				q.fail(queryKeyword)
			} else {
				q.fail(queryUnknown)
			}
			return
		}
	}
	if s.is(i, "returning") {
		i = s.outputList(q, i, b)
	}
	if i != b {
		if s.r.placeholderAt(s.toks, i) != "" {
			q.fail(queryKeyword)
		} else {
			q.fail(queryUnknown)
		}
	}
}

func (s *stmt) updateAssignments(q *queryRead, i, b int) int {
	for i < b && q.failure == queryOK {
		if s.punct(i, "(") {
			end := s.closing(i)
			if end >= b {
				q.fail(queryUnknown)
				return b
			}
			i = end + 1
		} else {
			n := s.name(i)
			if !n.ok || n.to > b {
				q.fail(queryUnknown)
				return b
			}
			i = n.to
			for s.punct(i, "[") {
				i = s.queryScope(q, i, b)
			}
		}
		if !s.punct(i, "=") {
			q.fail(queryUnknown)
			return b
		}
		i++
		if s.is(i, "default") {
			i++
		} else {
			i = s.qualification(q, i, b)
		}
		if !s.punct(i, ",") {
			return i
		}
		i++
	}
	q.fail(queryUnknown)
	return b
}

func (s *stmt) placeholderQueryHead(i, b int) bool {
	if s.r.placeholderAt(s.toks, i) == "" || i+1 >= b {
		return false
	}
	return s.is(i+1, "into") || s.is(i+1, "from") || s.is(i+1, "set") ||
		s.is(i+2, "set") || s.is(i+2, "using")
}

func (s *stmt) searchClause(i, b int) int {
	column := func(at int) bool {
		return at < b && s.single(at) != "" && !reservedName(s.sql, s.toks, at)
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

func (s *stmt) clauses(q *queryRead, i, b int, head string, top bool) {
	for i < b && q.failure == queryOK {
		switch {
		case s.clause(i, "select"), s.clause(i, "returning"):
			i = s.outputList(q, i, b)
		case s.punct(i, "("), s.punct(i, "["), s.scopeKeyword(i, "case"):
			i = s.queryScope(q, i, b)
		case s.clause(i, "as") && i+1 < b && isNamePart(s.toks[i+1].kind):
			i += 2
		case s.clause(i, "into") && head == "select" && top && !s.pl && !q.into.ok:
			i = s.selectInto(q, i+1, b)
		default:
			i++
		}
	}
}

func (s *stmt) qualification(q *queryRead, i, b int) int {
	bounded := s.bounded(b)
	end, ok := bounded.outputExpression(i, b, 1)
	if !ok {
		if bounded.expressionBoundary(q, end, b) {
			q.fail(queryUnknown)
		}
		return b
	}
	if !bounded.expressionBoundary(q, end, b) {
		return b
	}
	bounded.expression(q, i, end)
	return end
}

func (s *stmt) expressionBoundary(q *queryRead, i, b int) bool {
	if i < b && s.r.placeholderAt(s.toks, i) != "" {
		q.fail(queryKeyword)
		return false
	}
	return true
}

func (s *stmt) onConflict(q *queryRead, from, b int, target RelationName) int {
	if s.r.template && target.Placeholder != "" {
		q.conflictPlaceholder = true
	}
	i := from
	for i < b && !s.clause(i, "do") {
		end, _, complete := s.expressionScope(i, b)
		if !complete {
			q.fail(queryUnknown)
			return b
		}
		for end = max(end, i+1); i < end; i++ {
			if s.r.placeholderAt(s.toks, i) != "" {
				q.conflictPlaceholder = true
			}
		}
	}
	if i == b {
		q.fail(queryUnknown)
		return b
	}
	conflict := Conflict{Table: target}
	if i > from {
		conflict.Target = s.sql[s.toks[from].start:s.toks[i-1].end]
	}
	q.conflicts = append(q.conflicts, conflict)
	return i
}

func (s *stmt) outputList(q *queryRead, i, b int) int {
	selectList := s.is(i, "select")
	i++
	s = s.bounded(b)
	if selectList && (s.is(i, "all") || s.is(i, "distinct")) {
		distinct := s.is(i, "distinct")
		i++
		if distinct && s.is(i, "on") {
			if !s.punct(i+1, "(") {
				q.fail(queryUnknown)
				return b
			}
			i = s.queryScope(q, i+1, b)
		}
	}
	if !selectList && s.is(i, "with") {
		var complete bool
		i, complete = s.returningOptions(i, b)
		if !complete {
			q.fail(queryUnknown)
			return b
		}
	}
	if selectList && (i == b || s.outputEnd(i)) {
		return i
	}
	for i < b && q.failure == queryOK {
		from := i
		end, ok := s.outputExpression(i, b, 1)
		if !ok {
			if s.expressionBoundary(q, end, b) {
				q.fail(queryUnknown)
			}
			return b
		}
		s.expression(q, from, end)
		i = end
		if s.is(i, "as") {
			i++
			if i >= b || !isNamePart(s.toks[i].kind) {
				q.fail(queryUnknown)
				return b
			}
			i++
		} else if !s.outputEnd(i) && s.outputLabel(i) {
			i++
		}
		if !s.expressionBoundary(q, i, b) {
			return b
		}
		if i == b || s.outputEnd(i) {
			return i
		}
		if !s.punct(i, ",") {
			q.fail(queryUnknown)
			return b
		}
		i++
	}
	q.fail(queryUnknown)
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
	return s.is(i, "on") || s.is(i, "with", "data") || s.is(i, "with", "no", "data")
}

func (s *stmt) queryScope(q *queryRead, i, b int) int {
	end, _, complete := s.expressionScope(i, b)
	if !complete {
		q.fail(queryUnknown)
		return b
	}
	switch {
	case s.punct(i, "("):
		s.parenthesised(q, i, end-1)
	case s.scopeKeyword(i, "case"):
		for j := i + 1; j < end-1; {
			switch {
			case s.scopeKeyword(j, "on", "conflict"), s.scopeKeyword(j, "returning"), s.scopeKeyword(j, "into"):
				q.fail(queryUnknown)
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
	if s.startsQuery(open+1) || s.placeholderQueryHead(open+1, end) {
		s.bounded(end).query(q, open+1, end, false)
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
	j, temporary := i, false
	if (s.is(j, "local") || s.is(j, "global")) && (s.is(j+1, "temp") || s.is(j+1, "temporary")) {
		j++
	}
	switch {
	case s.is(j, "temp"), s.is(j, "temporary"):
		j, temporary = j+1, true
	case s.is(j, "unlogged"):
		j++
	}
	if s.is(j, "table") {
		j++
	}
	q.into = s.relationObject(j)
	if j == i+1 && (!q.into.ok || q.into.to > b) {
		bare := s.relationObject(i)
		if bare.ok && (bare.to == b || s.outputEnd(bare.to)) {
			q.into, temporary = bare, false
		}
	}
	if q.intoTemporary = temporary; !q.into.ok || q.into.to > b {
		q.into.ok = false
		q.fail(queryUnknown)
		return b
	}
	return q.into.to
}

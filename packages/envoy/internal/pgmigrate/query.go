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

func (s *stmt) failAt(q *queryRead, i int) {
	if s.r.placeholderAt(s.toks, i) != "" {
		q.fail(queryKeyword)
	} else {
		q.fail(queryUnknown)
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
		mark := len(s.r.claims)
		s.clauses(q, end+1, b, "", false)
		if s.r.template {
			tail := &queryRead{}
			if s.sourceClauses(tail, end+1, b) < b || tail.failure != queryOK {
				s.unclaim(mark)
			}
		}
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
	mark := len(s.r.claims)
	s.clauses(q, i, b, s.word(head), top)
	if s.r.template && !s.admitClauses(head, i, b) {
		s.unclaim(mark)
	}
}

func (s *stmt) admitClauses(head, i, b int) bool {
	q := &queryRead{}
	switch {
	case s.is(head, "update"):
		if s.is(i, "set") {
			i = s.updateAssignments(q, i+1, b)
		}
		if s.is(i, "from") {
			i = s.tableList(q, i+1, b)
		}
		i = s.admitWhere(q, i, b)
	case s.is(head, "delete"):
		if s.is(i, "using") {
			i = s.tableList(q, i+1, b)
		}
		i = s.admitWhere(q, i, b)
	case s.is(head, "merge"):
		i = s.mergeActions(q, i, b)
	case s.is(head, "select"):
		i = s.outputList(q, i, b)
		if s.is(i, "into") {
			i = s.selectInto(q, i+1, b)
		}
		if s.is(i, "from") {
			i = s.tableList(q, i+1, b)
		}
		i = s.sourceClauses(q, i, b)
	case s.is(head, "values"), s.is(head, "table"):
		i = s.sourceQuery(q, i, b)
	case s.is(head, "call"):
		if n := s.name(head + 1); n.ok {
			s.admitName(n.from, n.to)
			if s.punct(n.to, "(") {
				i = s.queryScope(q, n.to, b)
			}
		}
	}
	if s.is(i, "returning") {
		i = s.outputList(q, i, b)
	}
	return q.failure == queryOK && i >= b
}

func (s *stmt) admitWhere(q *queryRead, i, b int) int {
	switch {
	case s.is(i, "where", "current", "of"):
		s.admitName(i+3, i+4)
		return i + 4
	case s.is(i, "where"):
		return s.qualification(q, i+1, b)
	}
	return i
}

func (s *stmt) mergeActions(q *queryRead, i, b int) int {
	if !s.is(i, "using") {
		return i
	}
	if i = s.tableFactor(q, i+1, b); !s.is(i, "on") {
		return i
	}
	for i = s.qualification(q, i+1, b); s.is(i, "when") && q.failure == queryOK; {
		i++
		if s.is(i, "not") {
			i++
		}
		if !s.is(i, "matched") {
			return i
		}
		if i++; s.is(i, "by", "source") || s.is(i, "by", "target") {
			i += 2
		}
		if s.is(i, "and") {
			i = s.qualification(q, i+1, b)
		}
		if !s.is(i, "then") {
			return i
		}
		switch i++; {
		case s.is(i, "update", "set"):
			i = s.updateAssignments(q, i+2, b)
		case s.is(i, "delete"):
			i++
		case s.is(i, "do", "nothing"):
			i += 2
		case s.is(i, "insert"):
			if i++; s.punct(i, "(") {
				end := s.closing(i)
				s.admitNames(i+1, end)
				i = end + 1
			}
			if s.is(i, "overriding") {
				i += 3
			}
			switch {
			case s.is(i, "default", "values"):
				i += 2
			case s.is(i, "values") && s.punct(i+1, "("):
				end := s.closing(i + 1)
				s.expression(q, i+2, end)
				i = end + 1
			default:
				return i
			}
		default:
			return i
		}
	}
	return i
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
		s.admitName(i, i+1)
		return i + 1
	}
	if !insert && s.relationIdentifier(i) && !s.is(i, "set") && !s.is(i, "using") {
		s.admitName(i, i+1)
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
			end := s.closing(i)
			s.admitNames(i+1, end)
			i = end + 1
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
				s.cycleClause(i+1, k)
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
	start := i + 4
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
	s.admitName(start, i+3)
	i += 3
	if i < b && !s.is(i, "cycle") && !s.punct(i, ",") && !s.startsQuery(i) &&
		!s.is(i, "insert") && !s.is(i, "update") && !s.is(i, "delete") && !s.is(i, "merge") {
		return -1
	}
	return i
}

func (s *stmt) cycleClause(from, using int) {
	if !s.r.template {
		return
	}
	set := s.bounded(using).find(from, "set")
	if set < 0 {
		return
	}
	s.admitNames(from, set)
	s.admitName(set+1, set+2)
	if s.is(set+2, "to") {
		s.admitValue(set + 3)
		if s.is(set+4, "default") {
			s.admitValue(set + 5)
		}
	}
	s.admitName(using+1, using+2)
}

func (s *stmt) clauses(q *queryRead, i, b int, head string, top bool) {
	for i < b && q.failure == queryOK {
		switch {
		case s.clause(i, "select"), s.clause(i, "returning"):
			i = s.outputList(q, i, b)
		case s.punct(i, "("), s.punct(i, "["), s.scopeKeyword(i, "case"):
			i = s.queryScope(q, i, b)
		case s.clause(i, "as") && i+1 < b && isNamePart(s.toks[i+1].kind):
			s.admitName(i+1, i+2)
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
			s.admitName(i, i+1)
			i++
		} else if !s.outputEnd(i) && s.outputLabel(i) {
			s.admitName(i, i+1)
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
		s.admitName(i+2, i+3)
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
		s.caseArms(i+1, end-1)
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
	if s.startsQuery(open+1) || s.placeholderQueryHead(open+1, end) && !s.argumentList(open) {
		s.bounded(end).query(q, open+1, end, false)
		return
	}
	s.expression(q, open+1, end)
}

func (s *stmt) argumentList(open int) bool {
	callee := open - 1
	return callee >= 0 && isNamePart(s.toks[callee].kind) && !reservedName(s.sql, s.toks, callee) && !s.is(callee, "exists")
}

func (s *stmt) caseArms(from, to int) {
	if !s.r.template {
		return
	}
	arm := from
	for j := from; j <= to; {
		if j < to && !s.scopeKeyword(j, "when") && !s.scopeKeyword(j, "then") && !s.scopeKeyword(j, "else") {
			if next, nested, _ := s.expressionScope(j, to); nested {
				j = next
			} else {
				j++
			}
			continue
		}
		if j > arm {
			s.admitItem(arm, j)
		}
		arm = j + 1
		j++
	}
}

func (s *stmt) expression(q *queryRead, a, b int) {
	if s.r.template {
		for _, item := range s.items(a, b) {
			s.admitItem(item.from, item.to)
		}
	}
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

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
	if q.keyword {
		s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicKeyword})
		return
	}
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
	keyword             bool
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
		tail := s.bounded(b)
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
	insert, from, joins := head == "insert", false, 0
	for i < b {
		if insert && joins == 0 && s.outputEnd(i) && !s.punct(i-1, ".") {
			from = s.is(i, "from") && !s.is(i-1, "distinct")
		}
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
		case insert && from && s.qualifiedJoin(i):
			joins++
			i++
		case insert && joins > 0 && s.clause(i, "using"):
			joins--
			i++
		case insert && joins > 0 && s.clause(i, "on"):
			joins--
			if i = s.qualification(q, i+1, b); q.unplaced {
				return
			}
		case insert && s.clause(i, "on", "conflict"):
			if i = s.onConflict(q, i+2, b, target); q.unplaced {
				return
			}
		case insert && s.clause(i, "on") && s.r.placeholderAt(s.toks, i+1) != "":
			q.keyword = true
			return
		default:
			i++
		}
	}
}

func (s *stmt) qualifiedJoin(i int) bool {
	if !s.clause(i, "join") || s.punct(i-1, ",") || s.clause(i-1, "from") || s.clause(i-1, "join") || s.clause(i-1, "lateral") {
		return false
	}
	k := i - 1
	if s.is(k, "outer") {
		k--
	}
	if s.is(k, "left") || s.is(k, "right") || s.is(k, "full") || s.is(k, "inner") {
		k--
	}
	return !s.is(k, "natural") && !s.is(i-1, "cross")
}

func (s *stmt) qualification(q *queryRead, i, b int) int {
	bounded := s.bounded(b)
	end, ok := bounded.outputExpression(i, b, 1)
	if !ok {
		q.unplaced = true
		return b
	}
	bounded.expression(q, i, end)
	return end
}

func (s *stmt) onConflict(q *queryRead, from, b int, target RelationName) int {
	if s.r.template && target.Placeholder != "" {
		q.conflictPlaceholder = true
	}
	i := from
	for i < b && !s.clause(i, "do") {
		end, _, complete := s.expressionScope(i, b)
		if !complete {
			q.unplaced = true
			return b
		}
		for end = max(end, i+1); i < end; i++ {
			if s.r.placeholderAt(s.toks, i) != "" {
				q.conflictPlaceholder = true
			}
		}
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

type exprTail int

const (
	tailNone exprTail = iota
	tailMatched
	tailInvalid
)

func unmatched(mandatory bool) exprTail {
	if mandatory {
		return tailInvalid
	}
	return tailNone
}

func (s *stmt) outputExpression(i, b, minimum int) (int, bool) {
	i, ok := s.outputOperand(i, b)
	for ok {
		if i, ok = s.expressionPostfix(i, b); !ok || i >= b {
			break
		}
		end, tail := s.outputTail(i, b, minimum)
		switch tail {
		case tailNone:
			return i, true
		case tailInvalid:
			return end, false
		}
		i = end
	}
	return i, ok && i <= b
}

func (s *stmt) outputTail(i, b, minimum int) (int, exprTail) {
	switch {
	case s.is(i, "or"):
		return s.binaryTail(i+1, b, minimum, 1, false)
	case s.is(i, "and"):
		return s.binaryTail(i+1, b, minimum, 2, false)
	case s.is(i, "is"):
		return s.isTail(i, b, minimum)
	case s.is(i, "isnull"), s.is(i, "notnull"):
		if minimum > 3 {
			return i, tailNone
		}
		return i + 1, tailMatched
	case s.is(i, "collate"):
		if !s.relationIdentifier(i + 1) {
			return i, tailNone
		}
		n := s.name(i + 1)
		if !n.ok || n.to > b || s.punct(n.to, ".") {
			return n.to, tailInvalid
		}
		return n.to, tailMatched
	case s.is(i, "at", "local"):
		return i + 2, tailMatched
	case s.is(i, "at", "time", "zone"):
		return s.binaryTail(i+3, b, minimum, 5, true)
	case s.is(i, "between"), s.is(i, "not", "between"):
		return s.betweenTail(i, b, minimum)
	case s.is(i, "in"), s.is(i, "like"), s.is(i, "ilike"), s.is(i, "similar"),
		s.is(i, "not", "in"), s.is(i, "not", "like"), s.is(i, "not", "ilike"), s.is(i, "not", "similar"):
		return s.patternTail(i, b, minimum)
	case s.is(i, "overlaps"):
		return s.binaryTail(i+1, b, minimum, 4, true)
	case s.is(i, "operator") && s.punct(i+1, "("):
		next, _, complete := s.expressionScope(i+1, b)
		if !complete {
			return next, tailInvalid
		}
		return s.binaryTail(next, b, minimum, 5, true)
	case s.operator(i):
		return s.binaryTail(i+1, b, minimum, 5, true)
	}
	return i, tailNone
}

func (s *stmt) tailOperand(next, b, minimum int, mandatory bool) (int, exprTail) {
	end, complete := s.outputExpression(next, b, minimum)
	switch {
	case complete:
		return end, tailMatched
	case end == next:
		return end, unmatched(mandatory)
	}
	return end, tailInvalid
}

func (s *stmt) binaryTail(next, b, minimum, precedence int, mandatory bool) (int, exprTail) {
	if precedence < minimum {
		return next, tailNone
	}
	return s.tailOperand(next, b, precedence+1, mandatory)
}

func (s *stmt) isTail(i, b, minimum int) (int, exprTail) {
	if minimum > 3 {
		return i, tailNone
	}
	next := i + 1
	negated := s.is(next, "not")
	if negated {
		next++
	}
	switch {
	case s.is(next, "distinct"):
		if !s.is(next+1, "from") {
			return next + 1, tailInvalid
		}
		return s.binaryTail(next+2, b, minimum, 3, true)
	case s.is(next, "null"), s.is(next, "true"), s.is(next, "false"),
		s.is(next, "unknown"), s.is(next, "document"), s.is(next, "normalized"):
		return next + 1, tailMatched
	case s.is(next, "nfc"), s.is(next, "nfd"), s.is(next, "nfkc"), s.is(next, "nfkd"):
		if !s.is(next+1, "normalized") {
			return next + 1, tailInvalid
		}
		return next + 2, tailMatched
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
		return i, tailMatched
	}
	return i, unmatched(negated)
}

func (s *stmt) betweenTail(i, b, minimum int) (int, exprTail) {
	if minimum > 4 {
		return i, tailNone
	}
	next, mandatory := i+1, s.is(i, "not")
	if mandatory {
		next++
	}
	if s.is(next, "symmetric") || s.is(next, "asymmetric") {
		next, mandatory = next+1, true
	}
	lower, tail := s.tailOperand(next, b, 3, mandatory)
	switch {
	case tail != tailMatched:
		return lower, tail
	case !s.is(lower, "and"):
		return lower, tailInvalid
	}
	return s.tailOperand(lower+1, b, 5, true)
}

func (s *stmt) patternTail(i, b, minimum int) (int, exprTail) {
	if minimum > 4 {
		return i, tailNone
	}
	next, mandatory := i+1, s.is(i, "not")
	if mandatory {
		next++
	}
	pattern := !s.is(next-1, "in")
	if !pattern {
		if !s.punct(next, "(") {
			return i, unmatched(mandatory)
		}
		if s.punct(next+1, ")") {
			return next + 2, tailInvalid
		}
		mandatory = true
	}
	if s.is(next-1, "similar") {
		if !s.is(next, "to") {
			return i, unmatched(mandatory)
		}
		next, mandatory = next+1, true
	}
	end, tail := s.tailOperand(next, b, 5, mandatory)
	if tail != tailMatched || !pattern || !s.is(end, "escape") {
		return end, tail
	}
	return s.tailOperand(end+1, b, 5, true)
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
	if j > i && (!q.into.ok || q.into.to > b) {
		q.into, temporary = s.relationObject(i), false
	}
	if q.intoTemporary = temporary; !q.into.ok || q.into.to > b {
		q.into.ok = false
		q.unplaced = true
		return len(s.toks)
	}
	return q.into.to
}

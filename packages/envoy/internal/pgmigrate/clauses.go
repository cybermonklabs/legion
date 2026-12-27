package pgmigrate

func (s *stmt) queryClauses(q *queryRead, head, i, b int, top bool) int {
	switch {
	case s.is(head, "update"):
		if s.is(i, "set") {
			i = s.updateAssignments(q, i+1, b)
		}
		if s.is(i, "from") {
			i = s.tableList(q, i+1, b)
		}
		i = s.whereClause(q, i, b)
	case s.is(head, "delete"):
		if s.is(i, "using") {
			i = s.tableList(q, i+1, b)
		}
		i = s.whereClause(q, i, b)
	case s.is(head, "merge"):
		i = s.mergeActions(q, i, b)
	case s.is(head, "select"):
		i = s.outputList(q, i, b)
		if s.is(i, "into") {
			if !top || s.pl {
				q.fail(queryUnknown)
				return b
			}
			i = s.selectInto(q, i+1, b)
		}
		if s.is(i, "from") {
			i = s.tableList(q, i+1, b)
		}
		i = s.sourceClauses(q, i, b)
	case s.is(head, "values"), s.is(head, "table"):
		i = s.sourceQuery(q, i, b)
	case s.is(head, "call"):
		n := s.name(head + 1)
		if !n.ok || !s.punct(n.to, "(") {
			s.failAt(q, n.to)
			return b
		}
		s.admitName(n.from, n.to)
		i = s.queryScope(q, n.to, b)
	}
	if q.failure == queryOK && s.is(i, "returning") {
		i = s.outputList(q, i, b)
	}
	return i
}

func (s *stmt) whereClause(q *queryRead, i, b int) int {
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
	return s.sourceClauses(q, i, b)
}

func (s *stmt) sourceClauses(q *queryRead, i, b int) int {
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
		s.admitName(i, i+1)
		s.windowSpecification(i+3, s.closing(i+2))
		i = s.queryScope(q, i+2, b)
		if !s.punct(i, ",") || q.failure != queryOK {
			return i
		}
		i++
	}
}

func (s *stmt) sourceFetch(q *queryRead, i, b int) int {
	if !s.is(i, "first") && !s.is(i, "next") {
		s.failAt(q, i)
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
	case s.is(i, "read", "only"):
		return i + 2
	case s.is(i, "no", "key", "update"):
		i += 3
	case s.is(i, "key", "share"):
		i += 2
	case s.is(i, "update"), s.is(i, "share"):
		i++
	default:
		s.failAt(q, i)
		return b
	}
	if s.is(i, "of") {
		for {
			n := s.name(i + 1)
			if !n.ok || n.to > b {
				q.fail(queryUnknown)
				return b
			}
			s.admitName(n.from, n.to)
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
	return s.joins(q, s.tableFactor(q, i, b), b)
}

func (s *stmt) joins(q *queryRead, i, b int) int {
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
		if qualified && q.failure == queryOK {
			i = s.joinQualifier(q, s.joins(q, i, b), b)
		}
	}
	return i
}

func (s *stmt) joinQualifier(q *queryRead, i, b int) int {
	switch {
	case q.failure != queryOK:
		return b
	case s.is(i, "on"):
		return s.qualification(q, i+1, b)
	case s.is(i, "using") && s.punct(i+1, "("):
		end := s.closing(i + 1)
		if end >= b {
			q.fail(queryUnknown)
			return b
		}
		s.admitNames(i+2, end)
		i = end + 1
		if s.is(i, "as") {
			if i+1 >= b || !isNamePart(s.toks[i+1].kind) {
				q.fail(queryUnknown)
				return b
			}
			s.admitName(i+1, i+2)
			i += 2
		}
		return i
	}
	s.failAt(q, i)
	return b
}

func (s *stmt) tableFactor(q *queryRead, i, b int) int {
	if s.is(i, "lateral") {
		i++
	}
	if i >= b {
		q.fail(queryUnknown)
		return b
	}
	function := false
	switch n := s.name(i); {
	case s.is(i, "rows", "from") && s.punct(i+2, "("):
		i, function = s.rowsFrom(q, i+2, b), true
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
	case n.ok && n.to < b && len(n.parts) <= 2 && s.relationIdentifier(i) && s.punct(n.to, "("):
		s.admitName(n.from, n.to)
		s.callArguments(n, n.to, s.closing(n.to)+1)
		i, function = s.queryScope(q, n.to, b), true
		if s.is(i, "with", "ordinality") {
			i += 2
		}
	default:
		_, end, ok := s.relationExpr(i)
		if !ok || end > b {
			q.fail(queryUnknown)
			return b
		}
		i = end
	}
	switch {
	case function && s.is(i, "as") && s.punct(i+1, "("):
		i++
	case s.is(i, "as"):
		if i+1 >= b || !isNamePart(s.toks[i+1].kind) {
			q.fail(queryUnknown)
			return b
		}
		s.admitName(i+1, i+2)
		i += 2
	case s.relationIdentifier(i) && !s.is(i, "tablesample") && !s.outputEnd(i):
		s.admitName(i, i+1)
		i++
	}
	if s.punct(i, "(") {
		end := s.closing(i)
		if end >= b || function && !s.functionColumns(i+1, end, s.is(i-1, "as")) {
			q.fail(queryUnknown)
			return b
		}
		if !function {
			s.admitNames(i+1, end)
		}
		i = end + 1
	}
	if s.is(i, "tablesample") {
		n := s.name(i + 1)
		if !n.ok || !s.punct(n.to, "(") {
			q.fail(queryUnknown)
			return b
		}
		s.admitName(n.from, n.to)
		i = s.queryScope(q, n.to, b)
		if s.is(i, "repeatable") && s.punct(i+1, "(") {
			i = s.queryScope(q, i+1, b)
		}
	}
	return i
}

func (s *stmt) functionColumns(from, to int, typed bool) bool {
	items := s.items(from, to)
	if len(items) == 0 || s.punct(to-1, ",") {
		return false
	}
	names := !typed
	for _, item := range items {
		names = names && item.to == item.from+1
	}
	for _, item := range items {
		if !isNamePart(s.toks[item.from].kind) {
			return false
		}
		s.admitName(item.from, item.from+1)
		if names {
			continue
		}
		column := s.bounded(item.to)
		_, next, ok := column.typeAt(item.from + 1)
		if ok && column.is(next, "collate") {
			n := column.name(next + 1)
			next, ok = n.to, n.ok
		}
		if !ok || next != item.to {
			return false
		}
		s.admitName(item.from+1, next)
	}
	return true
}

func (s *stmt) rowsFrom(q *queryRead, open, b int) int {
	end := s.closing(open)
	if end >= b {
		q.fail(queryUnknown)
		return b
	}
	for _, item := range s.items(open+1, end) {
		n := s.name(item.from)
		if !n.ok || !s.punct(n.to, "(") {
			q.fail(queryUnknown)
			return b
		}
		s.admitName(n.from, n.to)
		s.callArguments(n, n.to, s.closing(n.to)+1)
		next := s.queryScope(q, n.to, item.to)
		if s.is(next, "as") && s.punct(next+1, "(") {
			close := s.closing(next + 1)
			if close >= item.to || !s.functionColumns(next+2, close, true) {
				q.fail(queryUnknown)
				return b
			}
			next = close + 1
		}
		if next != item.to {
			s.failAt(q, next)
			return b
		}
	}
	return end + 1
}

func (s *stmt) updateAssignments(q *queryRead, i, b int) int {
	for i < b && q.failure == queryOK {
		if s.punct(i, "(") {
			end := s.closing(i)
			if end >= b {
				q.fail(queryUnknown)
				return b
			}
			s.admitNames(i+1, end)
			i = end + 1
		} else {
			n := s.name(i)
			if !n.ok || n.to > b {
				q.fail(queryUnknown)
				return b
			}
			s.admitName(n.from, n.to)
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

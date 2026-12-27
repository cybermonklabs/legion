package pgmigrate

func (s *stmt) insertQuery(q *queryRead, i, b int) int {
	if s.punct(i, "(") && !s.startsQuery(i) {
		end := s.closing(i)
		if end >= b {
			q.fail(queryUnknown)
			return b
		}
		s.admitNames(i+1, end)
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
			s.failAt(q, i)
			return
		}
	}
	if s.is(i, "returning") {
		i = s.outputList(q, i, b)
	}
	if i != b {
		s.failAt(q, i)
	}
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
				s.account(i, i+1)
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

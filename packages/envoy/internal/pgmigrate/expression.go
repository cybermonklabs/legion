package pgmigrate

import "strings"

func (s *stmt) bExpr(i, b int) (int, bool) {
	i, ok := s.bOperand(i, b)
	for ok && i < b {
		switch {
		case s.is(i, "is", "distinct", "from"):
			i, ok = s.bOperand(i+3, b)
		case s.is(i, "is", "not", "distinct", "from"):
			i, ok = s.bOperand(i+4, b)
		case s.is(i, "is", "document"):
			i += 2
		case s.is(i, "is", "not", "document"):
			i += 3
		case s.is(i, "operator") && s.punct(i+1, "("):
			end, _, complete := s.expressionScope(i+1, b)
			if !complete {
				return end, false
			}
			i, ok = s.bOperand(end, b)
		case s.operator(i):
			i, ok = s.bOperand(i+1, b)
		default:
			return i, true
		}
	}
	return min(i, b), ok && i <= b
}

func (s *stmt) operator(i int) bool {
	if i >= len(s.toks) || s.toks[i].kind != sqlOther {
		return false
	}
	switch s.sql[s.toks[i].start:s.toks[i].end] {
	case "(", ")", "[", "]", ",", ";", ".", "::", ":":
		return false
	}
	return true
}

var bConstants = map[string]bool{
	"true": true, "false": true, "null": true, "current_date": true, "current_time": true, "current_timestamp": true,
	"localtime": true, "localtimestamp": true, "current_user": true, "current_role": true, "session_user": true,
	"user": true, "current_catalog": true, "current_schema": true, "system_user": true,
}

func (s *stmt) bOperand(i, b int) (int, bool) {
	bounded := s.bounded(b)
	i, ok := bounded.bPrimary(i, b)
	if !ok {
		return i, false
	}
	return bounded.expressionPostfix(i, b)
}

func (s *stmt) bPrimary(i, b int) (int, bool) {
	for i < b && s.operator(i) {
		i++
	}
	if i >= b {
		return b, false
	}
	switch word := s.word(i); {
	case s.literalOrigin(i):
		s.admitValue(i)
		i++
	case isStringLiteral(s.toks[i].kind):
		end, complete := s.stringLiteralEnd(i)
		if !complete || end > b {
			return min(end, b), false
		}
		i = end
	case s.toks[i].kind == sqlNumber, s.toks[i].kind == sqlParam:
		s.admitValue(i)
		i++
	case s.punct(i, "("), s.scopeKeyword(i, "case"):
		end, _, complete := s.expressionScope(i, b)
		if !complete {
			return end, false
		}
		i = end
	case word == "array" && (s.punct(i+1, "[") || s.punct(i+1, "(")), (word == "row" || word == "cast" || word == "exists") && s.punct(i+1, "("):
		end, _, complete := s.expressionScope(i+1, b)
		if !complete {
			return end, false
		}
		if word == "cast" {
			s.syntaxArguments(i+2, end-1)
		}
		i = end
	case bConstants[word]:
		if i++; s.punct(i, "(") && word != "true" && word != "false" && word != "null" {
			end, _, complete := s.expressionScope(i, b)
			if !complete {
				return end, false
			}
			i = end
		}
	case reservedName(s.sql, s.toks, i):
		return i, false
	default:
		if typ, next, ok := s.typeAt(i); ok && next < b && (isStringLiteral(s.toks[next].kind) || s.literalOrigin(next)) && typ.dimensions == 0 {
			end, complete := next+1, true
			if !s.literalOrigin(next) {
				end, complete = s.stringLiteralEnd(next)
			}
			if !complete || end > b {
				return min(end, b), false
			}
			s.admitName(i, next)
			s.admitValue(next)
			i = end
			if typ.catalog() && typ.name() == "interval" {
				for i < b && (s.is(i, "year") || s.is(i, "month") || s.is(i, "day") || s.is(i, "hour") || s.is(i, "minute") || s.is(i, "second") || s.is(i, "to")) {
					i++
				}
				if s.punct(i, "(") {
					end, _, complete := s.expressionScope(i, b)
					if !complete {
						return end, false
					}
					i = end
				}
			}
			break
		}
		n := s.name(i)
		if !n.ok || n.to > b {
			return i, false
		}
		if last := len(n.parts) - 1; last > 0 && n.placeholders != nil && n.placeholders[last] != "" && !s.punct(n.to, "(") {
			s.admitName(n.from, n.to-1)
			s.admitCallee(n.to - 1)
		} else {
			s.admitName(n.from, n.to)
		}
		if i = n.to; !s.punct(i, "(") {
			if last := len(n.parts) - 1; last > 0 && !s.punct(i, ".") && (n.placeholders == nil || n.placeholders[last] == "") {
				markToken(&s.r.projections, s.toks[n.from].id)
			}
		} else {
			end, _, complete := s.expressionScope(i, b)
			if !complete {
				return end, false
			}
			s.callArguments(n, i, end)
			i = end
			if s.is(i, "within", "group") && s.punct(i+2, "(") {
				end, _, complete = s.expressionScope(i+2, b)
				if !complete {
					return end, false
				}
				if s.is(i+3, "order", "by") {
					s.admitSortList(i+5, end-1)
				}
				i = end
			}
			if s.is(i, "filter") && s.punct(i+1, "(") {
				end, _, complete = s.expressionScope(i+1, b)
				if !complete {
					return end, false
				}
				if s.is(i+2, "where") {
					s.admitItem(i+3, end-1)
				}
				i = end
			}
			if s.is(i, "over") {
				if i++; s.punct(i, "(") {
					end, _, complete = s.expressionScope(i, b)
					if !complete {
						return end, false
					}
					s.windowSpecification(i+1, end-1)
					i = end
				} else {
					if !s.relationIdentifier(i) {
						return i, false
					}
					s.admitName(i, i+1)
					i++
				}
			}
		}
	}
	return min(i, b), i <= b
}

func (s *stmt) expressionPostfix(i, b int) (int, bool) {
	for i < b {
		switch {
		case s.punct(i, "::"):
			_, next, ok := s.typeAt(i + 1)
			if !ok || next > b {
				return i, false
			}
			s.admitName(i+1, next)
			i = next
		case s.punct(i, "["):
			end, _, complete := s.expressionScope(i, b)
			if !complete {
				return end, false
			}
			i = end
		case s.punct(i, "."):
			if i+1 >= b || !isNamePart(s.toks[i+1].kind) && !s.punct(i+1, "*") {
				return i, false
			}
			if s.r.placeholderAt(s.toks, i+1) != "" {
				s.admitCallee(i + 1)
			} else {
				s.admitName(i+1, i+2)
				if isNamePart(s.toks[i+1].kind) {
					markToken(&s.r.projections, s.toks[i+1].id)
				}
			}
			i += 2
		default:
			return i, true
		}
	}
	return min(i, b), i <= b
}

var syntaxArgumentCalls = wordSet(`extract json json_array json_arrayagg json_exists json_object json_objectagg json_query
	json_scalar json_serialize json_table json_value overlay position substring treat trim xmlattributes xmlelement xmlexists
	xmlforest xmlnamespaces xmlparse xmlpi xmlroot xmlserialize xmltable`)

var syntaxArgumentWords = wordSet(`absent as asc both by columns conditional content default desc document empty encoding
	error escape first for format from in indent json keep keys last leading name nested no null nulls omit on order
	ordinality passing path placing preserve quotes ref returning scalar similar standalone string strip trailing
	unconditional unique value version whitespace with without wrapper yes`)

func (s *stmt) callArguments(n nameRef, open, end int) {
	from, to := open+1, end-1
	if len(n.parts) == 1 && s.toks[n.from].kind == sqlWord && syntaxArgumentCalls[n.parts[0]] {
		s.syntaxArguments(from, to)
		return
	}
	if s.is(from, "distinct") || s.is(from, "all") {
		from++
	}
	if k := s.bounded(to).find(from, "order", "by"); k >= 0 {
		s.admitSortList(k+2, to)
		to = k
	}
	for _, item := range s.items(from, to) {
		first := item.from
		if s.is(first, "variadic") {
			first++
		}
		s.admitItem(first, item.to)
	}
}

func (s *stmt) syntaxArguments(from, to int) {
	start := from
	for k := from; k <= to; {
		if k < to && !s.punct(k, ",") && !s.punct(k, ":") && !s.syntaxWord(k) {
			if s.punct(k, "(") || s.punct(k, "[") {
				k = s.closing(k) + 1
			} else {
				k++
			}
			continue
		}
		if k > start {
			s.syntaxSegment(start, k)
		}
		k++
		start = k
	}
}

func (s *stmt) syntaxWord(k int) bool {
	if s.toks[k].kind != sqlWord || s.punct(k-1, ".") {
		return false
	}
	switch word := s.word(k); word {
	case "null", "json", "document":
		return !s.is(k-1, "is") && !s.is(k-2, "is", "not")
	case "not":
		return s.is(k+1, "null") && !s.is(k-1, "is")
	case "from":
		return !s.is(k-1, "distinct")
	case "in":
		return !s.is(k-1, "not")
	case "similar":
		return !s.is(k+1, "to")
	default:
		return syntaxArgumentWords[word]
	}
}

func (s *stmt) syntaxSegment(from, to int) {
	if (s.is(from-1, "as") || s.is(from-1, "returning")) && s.typeSpan(from, to) {
		s.admitName(from, to)
		return
	}
	if s.admitItem(from, to) {
		return
	}
	switch {
	case s.punct(from, "(") && s.closing(from) == to-1:
		s.syntaxArguments(from+1, to-1)
	case s.typeSpan(from, to):
		s.admitName(from, to)
	case isNamePart(s.toks[from].kind) && s.typeSpan(from+1, to):
		s.admitName(from, to)
	}
}

func (s *stmt) typeSpan(from, to int) bool {
	_, next, ok := s.bounded(to).typeAt(from)
	return ok && next == to
}

func (s *stmt) admitSortList(from, to int) {
	for _, item := range s.items(from, to) {
		mark := len(s.r.claims)
		end, ok := s.bounded(item.to).outputExpression(item.from, item.to, 1)
		if ok && s.sortTail(end, item.to) {
			continue
		}
		s.unclaim(mark)
	}
}

func (s *stmt) sortTail(i, to int) bool {
	switch {
	case s.is(i, "asc"), s.is(i, "desc"):
		i++
	case s.is(i, "using"):
		i += 2
	}
	if s.is(i, "nulls", "first") || s.is(i, "nulls", "last") {
		i += 2
	}
	return i == to
}

func (s *stmt) windowSpecification(from, to int) {
	frame := func(k int) bool { return s.clause(k, "range") || s.clause(k, "rows") || s.clause(k, "groups") }
	clauseEnd := func(at int, order bool) int {
		for k := at; k < to; {
			switch {
			case frame(k), order && s.clause(k, "order", "by"):
				return k
			case s.punct(k, "("), s.punct(k, "["):
				k = s.closing(k) + 1
			default:
				k++
			}
		}
		return to
	}
	i := from
	if i < to && isNamePart(s.toks[i].kind) && !s.is(i, "partition", "by") && !s.is(i, "order", "by") && !frame(i) {
		s.admitName(i, i+1)
		i++
	}
	if s.is(i, "partition", "by") {
		end := clauseEnd(i+2, true)
		for _, item := range s.items(i+2, end) {
			s.admitItem(item.from, item.to)
		}
		i = end
	}
	if s.is(i, "order", "by") {
		end := clauseEnd(i+2, false)
		s.admitSortList(i+2, end)
		i = end
	}
	if frame(i) {
		i++
		between := s.is(i, "between")
		if between {
			i++
		}
		if i = s.frameBound(i, to); between && s.is(i, "and") {
			s.frameBound(i+1, to)
		}
	}
}

func (s *stmt) frameBound(i, to int) int {
	if s.is(i, "unbounded") || s.is(i, "current", "row") {
		return i + 2
	}
	for k := i; k < to; {
		switch {
		case s.is(k, "preceding"), s.is(k, "following"):
			s.admitItem(i, k)
			return k + 1
		case s.punct(k, "("), s.punct(k, "["):
			k = s.closing(k) + 1
		default:
			k++
		}
	}
	return to
}

var syntaxCalls = map[string]bool{
	"coalesce": true, "nullif": true, "greatest": true, "least": true, "exists": true, "extract": true,
	"position": true, "trim": true, "normalize": true, "grouping": true, "row": true, "collation": true,
	"xmlconcat": true, "xmlelement": true, "xmlexists": true, "xmlforest": true, "xmlparse": true, "xmlpi": true,
	"xmlroot": true, "xmlserialize": true, "json_object": true, "json_array": true, "json_objectagg": true,
	"json_arrayagg": true, "json_scalar": true, "json_serialize": true, "json_query": true, "json_value": true,
	"json_exists": true, "json_table": true, "json": true, "merge_action": true, "operator": true,
}

func (s *stmt) defaultCalls(from, to int) []RelationName {
	var calls []RelationName
	for i := from; i < to; i++ {
		if !isNamePart(s.toks[i].kind) || s.punct(i-1, ".") {
			continue
		}
		n := s.name(i)
		if n.to < to && s.punct(n.to, "(") {
			name := n.parts[len(n.parts)-1]
			keyword := len(n.parts) == 1 && s.toks[i].kind == sqlWord
			syntax := keyword && (reservedKeywords[name] || syntaxCalls[name])
			end := s.closing(n.to)
			if keyword && (name == "substring" || name == "overlay") {
				for _, word := range []string{"from", "for", "similar", "placing"} {
					if k := s.find(n.to+1, word); k >= 0 && k < end {
						syntax = true
					}
				}
			}
			typed := end+1 < len(s.toks) && s.toks[end+1].kind == sqlString
			if !syntax && !typed && !s.punct(i-1, "::") && !s.is(i-1, "as") {
				calls = append(calls, n.name)
			}
		}
		i = n.to - 1
	}
	return calls
}

func (s *stmt) appliedFunctions(from, to int) []string {
	var applied []string
	for _, call := range s.defaultCalls(from, to) {
		if call.Schema != "" && call.Schema != "pg_catalog" || !catalogFunctionNames[call.Name] || queryFunctions[call.Name] {
			applied = append(applied, "calls "+call.String()+", a function outside pg_catalog or one that runs a query or reads a relation given to it")
		}
	}
	castTo := func(at int) int {
		t, end, ok := s.typeAt(at)
		switch {
		case !ok:
			applied = append(applied, "casts to a type the reader cannot read, so it may be a type outside pg_catalog, whose input and cast functions are its own")
			return at
		case !t.catalog() && (len(t.parts) != 1 || !catalogTypeNames[t.parts[0]]):
			applied = append(applied, "casts to "+strings.Join(t.parts, ".")+", a type pg_catalog does not hold, whose input and cast functions are its own")
		}
		return end
	}
	for i := from; i < to; i++ {
		switch kind := s.toks[i].kind; {
		case s.is(i, "operator") && s.punct(i+1, "("):
			end := s.closing(i + 1)
			symbol, schema := s.sql[s.toks[end-1].start:s.toks[end-1].end], ""
			if end-3 > i+1 && s.punct(end-2, ".") {
				schema = s.single(end - 3)
			}
			if schema != "" && schema != "pg_catalog" || schema == "" && !catalogOperator(symbol) {
				applied = append(applied, "applies the operator "+strings.TrimPrefix(schema+"."+symbol, ".")+", which pg_catalog does not hold")
			}
			i = end
		case s.punct(i, "::"), s.is(i, "as"):
			i = castTo(i+1) - 1
		case s.operator(i) && !s.punct(i, "=>") && !s.punct(i, ":="):
			if symbol := s.sql[s.toks[i].start:s.toks[i].end]; !catalogOperator(symbol) {
				applied = append(applied, "applies the operator "+symbol+", which pg_catalog does not hold")
			}
		case isNamePart(kind) && !s.punct(i-1, ".") && !s.juxtaposed(i) && !reservedName(s.sql, s.toks, i):
			if t, end, ok := s.typeAt(i); ok && t.dimensions == 0 && end < to && isStringLiteral(s.toks[end].kind) {
				i = castTo(i) - 1
			}
		}
	}
	return applied
}

func catalogOperator(symbol string) bool { return symbol == "!=" || catalogOperatorNames[symbol] }

type exprTail int

const (
	tailNone exprTail = iota
	tailMatched
	tailInvalid
)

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
		return s.optionalBinaryTail(i+1, b, minimum, 1)
	case s.is(i, "and"):
		return s.optionalBinaryTail(i+1, b, minimum, 2)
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
		s.admitName(n.from, n.to)
		return n.to, tailMatched
	case s.is(i, "at", "local"):
		return i + 2, tailMatched
	case s.is(i, "at", "time", "zone"):
		return s.binaryTail(i+3, b, minimum, 5)
	case s.is(i, "between"), s.is(i, "not", "between"):
		return s.betweenTail(i, b, minimum)
	case s.is(i, "in"), s.is(i, "like"), s.is(i, "ilike"), s.is(i, "similar"),
		s.is(i, "not", "in"), s.is(i, "not", "like"), s.is(i, "not", "ilike"), s.is(i, "not", "similar"):
		return s.patternTail(i, b, minimum)
	case s.is(i, "overlaps"):
		return s.binaryTail(i+1, b, minimum, 4)
	case s.is(i, "operator") && s.punct(i+1, "("):
		next, _, complete := s.expressionScope(i+1, b)
		if !complete {
			return next, tailInvalid
		}
		return s.binaryTail(next, b, minimum, 5)
	case s.operator(i):
		return s.binaryTail(i+1, b, minimum, 5)
	}
	return i, tailNone
}

func (s *stmt) tailOperand(next, b, minimum int) (int, exprTail) {
	end, complete := s.outputExpression(next, b, minimum)
	if complete {
		return end, tailMatched
	}
	return end, tailInvalid
}

func (s *stmt) optionalOperand(next, b, minimum int) (int, exprTail) {
	end, complete := s.outputExpression(next, b, minimum)
	if !complete && end == next {
		return end, tailNone
	}
	if !complete {
		return end, tailInvalid
	}
	return end, tailMatched
}

func (s *stmt) binaryTail(next, b, minimum, precedence int) (int, exprTail) {
	if precedence < minimum {
		return next, tailNone
	}
	return s.tailOperand(next, b, precedence+1)
}

func (s *stmt) optionalBinaryTail(next, b, minimum, precedence int) (int, exprTail) {
	if precedence < minimum {
		return next, tailNone
	}
	return s.optionalOperand(next, b, precedence+1)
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
		return s.binaryTail(next+2, b, minimum, 3)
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
	if negated {
		return i, tailInvalid
	}
	return i, tailNone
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
	var lower int
	var tail exprTail
	if mandatory {
		lower, tail = s.tailOperand(next, b, 3)
	} else {
		lower, tail = s.optionalOperand(next, b, 3)
	}
	switch {
	case tail != tailMatched:
		return lower, tail
	case !s.is(lower, "and"):
		return lower, tailInvalid
	}
	return s.tailOperand(lower+1, b, 5)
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
			if mandatory {
				return i, tailInvalid
			}
			return i, tailNone
		}
		if s.punct(next+1, ")") {
			return next + 2, tailInvalid
		}
		mandatory = true
	}
	if s.is(next-1, "similar") {
		if !s.is(next, "to") {
			if mandatory {
				return i, tailInvalid
			}
			return i, tailNone
		}
		next, mandatory = next+1, true
	}
	var end int
	var tail exprTail
	if mandatory {
		end, tail = s.tailOperand(next, b, 5)
	} else {
		end, tail = s.optionalOperand(next, b, 5)
	}
	if tail != tailMatched || !pattern || !s.is(end, "escape") {
		return end, tail
	}
	return s.tailOperand(end+1, b, 5)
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

package pgmigrate

import "strings"

func (s *stmt) bounded(b int) *stmt {
	bounded := *s
	bounded.toks = s.toks[:b]
	return &bounded
}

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
	case isStringLiteral(s.toks[i].kind):
		end, complete := s.stringLiteralEnd(i)
		if !complete || end > b {
			return min(end, b), false
		}
		i = end
	case s.toks[i].kind == sqlNumber, s.toks[i].kind == sqlParam:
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
		i = end
	case bConstants[word]:
		if i++; s.punct(i, "(") && word != "true" && word != "false" && word != "null" {
			end, _, complete := s.expressionScope(i, b)
			if !complete {
				return end, false
			}
			i = end
		}
	case s.toks[i].kind == sqlWord && reservedKeywords[word]:
		return i, false
	default:
		if typ, next, ok := s.typeAt(i); ok && next < b && isStringLiteral(s.toks[next].kind) && typ.dimensions == 0 {
			end, complete := s.stringLiteralEnd(next)
			if !complete || end > b {
				return min(end, b), false
			}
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
		if i = n.to; s.punct(i, "(") {
			end, _, complete := s.expressionScope(i, b)
			if !complete {
				return end, false
			}
			i = end
			if s.is(i, "within", "group") && s.punct(i+2, "(") {
				end, _, complete = s.expressionScope(i+2, b)
				if !complete {
					return end, false
				}
				i = end
			}
			if s.is(i, "filter") && s.punct(i+1, "(") {
				end, _, complete = s.expressionScope(i+1, b)
				if !complete {
					return end, false
				}
				i = end
			}
			if s.is(i, "over") {
				if i++; s.punct(i, "(") {
					end, _, complete = s.expressionScope(i, b)
					if !complete {
						return end, false
					}
					i = end
				} else {
					if !s.relationIdentifier(i) {
						return i, false
					}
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
			i += 2
		default:
			return i, true
		}
	}
	return min(i, b), i <= b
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
		case isNamePart(kind) && !s.punct(i-1, ".") && !s.juxtaposed(i) && !(kind == sqlWord && reservedKeywords[s.word(i)]):
			if t, end, ok := s.typeAt(i); ok && t.dimensions == 0 && end < to && isStringLiteral(s.toks[end].kind) {
				i = castTo(i) - 1
			}
		}
	}
	return applied
}

func catalogOperator(symbol string) bool { return symbol == "!=" || catalogOperatorNames[symbol] }

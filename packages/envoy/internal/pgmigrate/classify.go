package pgmigrate

import (
	"slices"
	"strings"
)

type stmt struct {
	r    *statementReader
	sql  string
	toks []sqlToken
	pl   bool
}

type span struct{ from, to int }

func (s *stmt) word(i int) string             { return wordAt(s.sql, s.toks, i) }
func (s *stmt) punct(i int, mark string) bool { return punctAt(s.sql, s.toks, i, mark) }
func (s *stmt) closing(i int) int             { return closingIndex(s.sql, s.toks, i) }
func (s *stmt) name(i int) nameRef            { return s.r.nameAt(s.sql, s.toks, i) }
func (s *stmt) all() []span                   { return []span{{0, len(s.toks)}} }
func (r nameRef) span() span                  { return span{r.from, r.to} }

func (s *stmt) bounded(b int) *stmt {
	bounded := *s
	bounded.toks = s.toks[:b]
	return &bounded
}

func reservedName(sql string, tokens []sqlToken, i int) bool {
	return i >= 0 && i < len(tokens) && tokens[i].kind == sqlWord && reservedKeywords[wordAt(sql, tokens, i)]
}

func (s *stmt) object(i int) nameRef {
	n := s.name(i)
	s.admitName(n.from, n.to)
	if n.ok {
		markToken(&s.r.objects, s.toks[i].id)
	}
	return n
}

func (s *stmt) is(i int, words ...string) bool {
	for k, word := range words {
		if s.word(i+k) != word {
			return false
		}
	}
	return true
}

func (s *stmt) clause(i int, words ...string) bool {
	return !s.punct(i-1, ".") && s.is(i, words...)
}

func (s *stmt) scopeKeyword(i int, words ...string) bool {
	return !s.punct(i-1, ".") && !s.punct(i+len(words), ".") && !s.clause(i-1, "as") && s.is(i, words...)
}

func (s *stmt) expressionScope(i, b int) (end int, scoped, complete bool) {
	if i >= b {
		return b, false, false
	}
	closer := ""
	switch {
	case s.punct(i, "("):
		closer = ")"
	case s.punct(i, "["):
		closer = "]"
	case s.scopeKeyword(i, "case"):
		closer = "end"
	default:
		return i, false, true
	}
	end, complete = s.boundedScope(i+1, b, closer, false)
	return end, true, complete
}

func (s *stmt) boundedScope(from, b int, closer string, atomic bool) (int, bool) {
	for j := from; j < b; {
		if s.punct(j, closer) || closer == "end" && s.scopeKeyword(j, "end") {
			return j + 1, true
		}
		if atomic {
			if s.punct(j, ";") {
				j++
				continue
			}
			end, complete := statementEnd(s.sql, s.toks[:b], j)
			if !complete || end >= b {
				return b, false
			}
			j = end + 1
			continue
		}
		if s.punct(j, ";") || s.punct(j, ")") || s.punct(j, "]") {
			return b, false
		}
		if closer != "end" && !s.punct(j, "(") && !s.punct(j, "[") {
			j++
			continue
		}
		next, nested, closed := s.expressionScope(j, b)
		if !closed {
			return b, false
		}
		if nested {
			j = next
		} else {
			j++
		}
	}
	return b, false
}

func (s *stmt) find(from int, words ...string) int {
	depth := 0
	for i := from; i < len(s.toks); i++ {
		switch {
		case s.punct(i, "("), s.punct(i, "["):
			depth++
		case s.punct(i, ")"), s.punct(i, "]"):
			depth--
		case depth == 0 && s.clause(i, words...):
			return i
		}
	}
	return -1
}

func (s *stmt) items(from, to int) []span {
	var items []span
	depth, start := 0, from
	for i := from; i < to; i++ {
		switch {
		case s.punct(i, "("), s.punct(i, "["):
			depth++
		case s.punct(i, ")"), s.punct(i, "]"):
			depth--
		case depth == 0 && s.punct(i, ","):
			items = append(items, span{start, i})
			start = i + 1
		}
	}
	if start < to {
		items = append(items, span{start, to})
	}
	return items
}

func (s *stmt) words(from, to int) string {
	var words []string
	for i := from; i < to && i < from+3; i++ {
		words = append(words, strings.ToLower(s.sql[s.toks[i].start:s.toks[i].end]))
	}
	return strings.Join(words, " ")
}

func (s *stmt) head() string { return s.words(0, min(2, len(s.toks))) }

func (s *stmt) single(i int) string { return identifierAt(s.sql, s.toks, i) }

func identifierAt(sql string, tokens []sqlToken, i int) string {
	if i >= len(tokens) || !isNamePart(tokens[i].kind) {
		return ""
	}
	if tokens[i].kind == sqlQuotedIdentifier {
		return truncateIdentifier(tokens[i].identifier)
	}
	return truncateIdentifier(downcaseIdentifier(sql[tokens[i].start:tokens[i].end]))
}

func judged(st Statement) bool {
	switch st.(type) {
	case DML, TableStatement, Truncate, NoTable, CreateType, DynamicSQL:
		return false
	}
	return true
}

func (s *stmt) emit(st Statement, scope []span, allowed ...span) {
	if s.r.template {
		st = s.admitted(st, scope, allowed)
	}
	s.r.statements = append(s.r.statements, st)
}

func (s *stmt) admitted(st Statement, scope, allowed []span) Statement {
	if _, refused := st.(DynamicSQL); refused {
		return st
	}
	unclaimed, callee := false, false
	for _, sp := range scope {
		for i := sp.from; i < sp.to; i++ {
			origin := s.toks[i].origin
			switch {
			case origin == nil:
			case judged(st) && !(origin.kind == 's' && origin.admission == originValue) && !slices.ContainsFunc(allowed, func(a span) bool { return a.from <= i && i < a.to }):
				return DynamicSQL{}
			case origin.admission == originCallee:
				callee = true
			case origin.admission == originUnclaimed:
				unclaimed = true
			}
		}
	}
	switch {
	case callee:
		return DynamicSQL{why: dynamicCallee}
	case unclaimed:
		return DynamicSQL{why: dynamicOrigin}
	}
	return st
}

func (s *stmt) admit(from, to int, kinds string, admission originAdmission) {
	if !s.r.template {
		return
	}
	for i := max(from, 0); i < to && i < len(s.toks); i++ {
		if origin := s.toks[i].origin; origin != nil && origin.admission == originUnclaimed && strings.IndexByte(kinds, origin.kind) >= 0 {
			origin.admission = admission
			s.r.claims = append(s.r.claims, origin)
		}
	}
}

func (s *stmt) unclaim(mark int) {
	for _, origin := range s.r.claims[mark:] {
		origin.admission = originUnclaimed
	}
	s.r.claims = s.r.claims[:mark]
}

func (s *stmt) admitItem(from, to int) bool {
	mark := len(s.r.claims)
	if end, ok := s.bounded(to).outputExpression(from, to, 1); ok && end == to {
		return true
	}
	s.unclaim(mark)
	return false
}

func (s *stmt) admitName(from, to int) { s.admit(from, to, "I", originName) }

func (s *stmt) admitCallee(i int) { s.admit(i, i+1, "I", originCallee) }

func (s *stmt) account(from, to int) { s.admit(from, to, "ILs", originRefused) }

func (s *stmt) admitValue(i int) {
	if i < 0 || i >= len(s.toks) {
		return
	}
	if origin := s.toks[i].origin; origin != nil && (origin.kind == 'L' || origin.kind == 's' && origin.integer) {
		s.admit(i, i+1, string(origin.kind), originValue)
	}
}

func (s *stmt) literalOrigin(i int) bool {
	return i >= 0 && i < len(s.toks) && s.toks[i].origin != nil && s.toks[i].origin.kind == 'L'
}

func (s *stmt) admitNames(from, to int) {
	if !s.r.template {
		return
	}
	for _, item := range s.items(from, to) {
		if n := s.name(item.from); n.ok && n.to == item.to {
			s.admitName(n.from, n.to)
		}
	}
}

func (s *stmt) admitExpression(from, to int) {
	s.expression(&queryRead{}, from, to)
}

func (s *stmt) admitWholeExpression(from, to int) {
	mark := len(s.r.claims)
	s.expression(&queryRead{}, from, to)
	if end, ok := s.bounded(to).outputExpression(from, to, 1); s.r.template && (!ok || end != to) {
		s.unclaim(mark)
	}
}

var operandWords = wordSet("like ilike similar escape between overlaps zone")

func (s *stmt) juxtaposed(i int) bool {
	if i < 1 {
		return false
	}
	switch prev := s.toks[i-1]; prev.kind {
	case sqlString, sqlDollarString, sqlUnicodeEscape, sqlNumber, sqlParam, sqlQuotedIdentifier:
		return true
	case sqlWord:
		word := s.word(i - 1)
		return !reservedKeywords[word] && !operandWords[word]
	}
	return s.punct(i-1, ")") || s.punct(i-1, "]")
}

func (s *stmt) unclassified() { s.emit(Unclassified{Head: s.head()}, s.all()) }
func (s *stmt) noTable()      { s.emit(NoTable{Head: s.head()}, s.all()) }

func (s *stmt) headerSkips(skip map[uint64]bool) {
	switch s.word(0) {
	case "create":
		i := 1
		if s.is(i, "or", "replace") {
			i += 2
		}
		if (s.is(i, "function") || s.is(i, "procedure")) && i+1 < len(s.toks) {
			skip[s.toks[i+1].id] = true
		}
	case "drop", "alter", "comment", "grant", "revoke", "security":
		for i := range s.toks {
			if !s.is(i, "function") && !s.is(i, "procedure") && !s.is(i, "routine") {
				continue
			}
			j := i + 1
			if s.is(j, "if", "exists") {
				j += 2
			}
			for j < len(s.toks) && isNamePart(s.toks[j].kind) {
				n := s.name(j)
				skip[s.toks[j].id] = true
				if j = n.to; s.punct(j, "(") {
					j = s.closing(j) + 1
				}
				if !s.punct(j, ",") {
					break
				}
				j++
			}
		}
	}
}

func (s *stmt) classify() error {
	from := len(s.r.statements)
	defer func() {
		if len(s.r.statements) == from {
			s.unclassified()
		}
	}()
	if s.r.placeholderAt(s.toks, 0) != "" {
		s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicKeyword})
		return nil
	}
	if s.r.template && slices.Contains([]string{"create", "alter", "drop", "reindex"}, s.word(0)) && s.r.placeholderAt(s.toks, 1) != "" {
		s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicKeyword})
		return nil
	}
	switch s.word(0) {
	case "select", "insert", "update", "delete", "merge", "values", "with", "table", "call":
		s.dml()
	case "create":
		return s.create()
	case "alter":
		s.alter()
	case "drop":
		s.drop()
	case "do":
		return s.do()
	case "truncate":
		s.truncate()
	case "reindex":
		s.reindex()
	case "cluster":
		s.cluster()
	case "lock":
		s.lock()
	case "analyze", "analyse":
		s.analyze()
	case "comment":
		s.comment()
	case "grant", "revoke":
		s.grant()
	case "set", "reset":
		s.setting()
	default:
		if s.punct(0, "(") {
			s.dml()
			return nil
		}
		s.unclassified()
	}
	return nil
}

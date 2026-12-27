package pgmigrate

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

func (s *stmt) create() error {
	i := 1
	if s.is(i, "or", "replace") {
		i += 2
	}
	temporary := false
	for s.is(i, "global") || s.is(i, "local") || s.is(i, "temp") || s.is(i, "temporary") || s.is(i, "unlogged") {
		temporary = temporary || s.is(i, "temp") || s.is(i, "temporary")
		i++
	}
	switch {
	case s.is(i, "table"):
		s.createTable(i+1, temporary)
	case s.is(i, "materialized", "view"):
		s.unclassified()
	case s.is(i, "view"), s.is(i, "recursive", "view"):
		if i = s.find(i, "view") + 1; s.is(i, "if", "not", "exists") {
			i += 3
		}
		n := s.object(i).name
		s.emit(NoTable{Head: s.head(), Created: n, refusal: relationRefusal("creates", n, temporary)}, s.all())
	case s.is(i, "unique"), s.is(i, "index"):
		s.createIndex(i)
	case s.is(i, "function"), s.is(i, "procedure"):
		return s.createFunction(i + 1)
	case s.is(i, "trigger"), s.is(i, "constraint", "trigger"):
		s.onTable(TableCreateTrigger, i+1)
	case s.is(i, "policy"):
		s.onTable(TablePolicy, i+1)
	case s.is(i, "type"):
		n := s.object(i + 1)
		switch {
		case s.punct(n.to, "("):
			s.functionObject("create type", makesBaseType)
		case s.is(n.to, "as", "range") && s.punct(n.to+2, "(") && s.rangeFunctions(n.to+2):
			s.functionObject("create type", makesRangeType)
		case s.is(n.to, "as") && (s.punct(n.to+1, "(") || s.is(n.to+1, "enum") || s.is(n.to+1, "range")):
			if s.r.template {
				s.typeDefinition(n.to + 1)
			}
			s.emit(CreateType{Type: n.name}, s.all())
		default:
			s.unclassified()
		}
	case s.is(i, "domain"):
		n := s.object(i + 1)
		from := n.to
		if s.is(from, "as") {
			from++
		}
		if _, end, ok := s.typeAt(from); ok {
			from = end
		}
		s.admitDefinitionValues(from, len(s.toks))
		s.emit(AlterDomain{Domain: n.name, refusal: domainRefusal(s.appliedFunctions(from, len(s.toks)))}, s.all())
	case s.is(i, "schema"):
		if s.find(i+1, "create") >= 0 || s.find(i+1, "grant") >= 0 {
			s.unclassified()
			return nil
		}
		if i++; s.is(i, "if", "not", "exists") {
			i += 3
		}
		var refusal anySize
		if s.is(i, "authorization") || s.single(i) != "public" {
			refusal = schemaRefusal
		}
		if !s.is(i, "authorization") {
			s.admitName(i, i+1)
			i++
		}
		if s.is(i, "authorization") {
			s.admitName(i+1, i+2)
		}
		s.emit(NoTable{Head: s.head(), refusal: refusal}, s.all())
	case s.is(i, "sequence"):
		if i++; s.is(i, "if", "not", "exists") {
			i += 3
		}
		n := s.name(i)
		s.admitName(n.from, n.to)
		s.sequenceOptions(n.to, len(s.toks))
		s.emit(NoTable{Head: s.head(), refusal: relationRefusal("creates", n.name, temporary)}, s.all())
	case s.is(i, "role"), s.is(i, "group"), s.is(i, "user") && !s.is(i+1, "mapping"):
		if s.r.template {
			role := s.name(i + 1)
			if !role.ok {
				s.unclassified()
				return nil
			}
			s.admitName(role.from, role.to)
			if end, ok := s.roleOptions(role.to, true); !ok || end < len(s.toks) {
				s.unexpected(end)
				return nil
			}
		}
		s.emit(NoTable{Head: s.head(), role: true, ChangesRole: true}, s.all())
	case s.is(i, "extension"):
		s.extension(i + 1)
	case s.is(i, "operator", "class"):
		s.functionObject("create operator class", makesOperatorClass)
	case s.is(i, "operator", "family"):
		s.functionObject("create operator family", makesOperatorFamily)
	case s.is(i, "operator"):
		s.functionObject("create operator", makesOperator)
	case s.is(i, "cast"):
		s.functionObject("create cast", makesCast)
	case s.is(i, "aggregate"):
		s.functionObject("create aggregate", makesAggregate)
	default:
		s.unclassified()
	}
	return nil
}

func (s *stmt) typeDefinition(i int) {
	switch {
	case s.is(i, "enum") && s.punct(i+1, "("):
		for _, item := range s.items(i+2, s.closing(i+1)) {
			if item.to == item.from+1 {
				s.admitValue(item.from)
			}
		}
	case s.is(i, "range") && s.punct(i+1, "("):
		s.storageOptions(i+1, s.closing(i+1))
	case s.punct(i, "("):
		for _, item := range s.items(i+1, s.closing(i)) {
			attribute := s.bounded(item.to)
			_, next, ok := attribute.typeAt(item.from + 1)
			if !ok || !isNamePart(s.toks[item.from].kind) {
				continue
			}
			if attribute.is(next, "collate") {
				collation := attribute.name(next + 1)
				next, ok = collation.to, collation.ok
			}
			if ok && next == item.to {
				s.admitName(item.from, item.to)
			}
		}
	}
}

func (s *stmt) functionObject(head, what string) {
	s.emit(NoTable{Head: head, refusal: functionObjectRefusal(what)}, s.all())
}

func (s *stmt) rangeFunctions(i int) bool {
	return slices.ContainsFunc(s.items(i+1, s.closing(i)), func(item span) bool {
		return s.is(item.from, "canonical") || s.is(item.from, "subtype_diff")
	})
}

func (s *stmt) tableQuery(i int) string {
	if !s.startsQuery(i) {
		return "a create table … as of a query the reader does not read"
	}
	return ""
}

func (s *stmt) onTable(kind TableKind, i int) {
	on := s.find(i, "on")
	if on < 0 {
		s.unclassified()
		return
	}
	if kind == TableRename && s.find(on, "depends") >= 0 {
		s.unclassified()
		return
	}
	if kind == TableCreateTrigger {
		if s.r.retained == nil {
			s.r.retained = make(map[uint64]bool)
		}
		for _, token := range s.toks {
			s.r.retained[token.id] = true
		}
	}
	table := s.object(on + 1)
	if s.r.template {
		j := i
		if kind == TableCreateTrigger && s.is(j-1, "constraint") && s.is(j, "trigger") {
			j++
		}
		if s.is(j, "if", "exists") {
			j += 2
		}
		if n := s.name(j); n.ok && (n.to == on || kind == TableCreateTrigger && (s.is(n.to, "before") || s.is(n.to, "after") || s.is(n.to, "instead", "of"))) {
			s.admitName(n.from, n.to)
		}
		if k := s.find(on, "rename"); k >= 0 && s.is(k+1, "to") {
			s.admitName(k+2, k+3)
		}
		switch kind {
		case TablePolicy:
			s.policyClauses(table.to)
		case TableCreateTrigger:
			s.triggerClauses(j, on, table.to)
		}
	}
	s.emit(TableStatement{Kind: kind, Table: table.name}, s.all())
}

func (s *stmt) policyClauses(i int) {
	for i < len(s.toks) {
		k := i
		if s.is(k, "with", "check") {
			k++
		}
		switch {
		case s.is(i, "to"):
			i = max(s.roleList(i+1), i+1)
		case (s.is(k, "using") || s.is(k, "check")) && s.punct(k+1, "("):
			end := s.closing(k + 1)
			s.admitExpression(k+2, end)
			i = end + 1
		default:
			i++
		}
	}
}

func (s *stmt) triggerClauses(name, on, after int) {
	if k := s.bounded(on).find(name, "of"); k >= 0 {
		s.admitNames(k+1, on)
	}
	for i := after; i < len(s.toks); {
		switch {
		case s.is(i, "from"):
			n := s.name(i + 1)
			s.admitName(n.from, n.to)
			i = max(n.to, i+2)
		case s.is(i, "table") && (s.is(i-1, "old") || s.is(i-1, "new")):
			if i++; s.is(i, "as") {
				i++
			}
			s.admitName(i, i+1)
			i++
		case s.is(i, "when") && s.punct(i+1, "("):
			end := s.closing(i + 1)
			s.admitExpression(i+2, end)
			i = end + 1
		case s.is(i, "execute"):
			n := s.name(i + 2)
			s.admitName(n.from, n.to)
			if s.punct(n.to, "(") {
				for _, item := range s.items(n.to+1, s.closing(n.to)) {
					if item.to == item.from+1 {
						s.admitName(item.from, item.to)
						s.admitValue(item.from)
					}
				}
			}
			return
		default:
			i++
		}
	}
}

func (s *stmt) createTable(i int, temporary bool) {
	ifNotExists := s.is(i, "if", "not", "exists")
	if ifNotExists {
		i += 3
	}
	table := s.relationObject(i)
	if !table.ok {
		s.unclassified()
		return
	}
	st := CreateTable{Table: table.name, IfNotExists: ifNotExists, Temporary: temporary || table.name.Schema == "pg_temp"}
	var bound span
	columns, optionalType, defined := -1, false, false
	i = table.to
	switch {
	case s.punct(i, "("):
		columns, defined = i, true
		i = s.closing(i) + 1
	case s.clause(i, "of"):
		typ := s.name(i + 1)
		if !typ.ok || len(typ.parts) > 2 || s.punct(typ.to, ".") {
			s.unclassified()
			return
		}
		i, optionalType, defined = typ.to, true, true
		if s.punct(i, "(") {
			columns = i
			i = s.closing(i) + 1
		}
	case s.clause(i, "partition", "of"):
		parent := s.relationObject(i + 2)
		if !parent.ok {
			s.unclassified()
			return
		}
		st.PartitionOf = parent.name
		i, optionalType, defined = parent.to, true, true
		if s.punct(i, "(") {
			columns = i
			i = s.closing(i) + 1
		}
		switch end, ok := s.partitionBound(i); {
		case ok:
			bound = span{i, end}
			i = end
		case s.clause(i, "default"):
			i++
		default:
			s.unclassified()
			return
		}
	}
	if i > len(s.toks) {
		s.unclassified()
		return
	}
	for i < len(s.toks) {
		switch {
		case s.clause(i, "as"):
			if optionalType {
				s.unclassified()
				return
			}
			if st.partial = s.tableQuery(i + 1); st.partial == "" {
				s.withWrites(s.readQuery(i+1, len(s.toks)))
			}
			s.emit(st, s.all(), table.span())
			return
		case s.clause(i, "inherits") && s.punct(i+1, "("):
			end := s.closing(i + 1)
			if end >= len(s.toks) || !s.punct(end, ")") {
				s.unclassified()
				return
			}
			for _, item := range s.items(i+2, end) {
				parent := s.relationObject(item.from)
				if !parent.ok || parent.to != item.to {
					s.unclassified()
					return
				}
				st.Inherits = append(st.Inherits, parent.name)
			}
			i = end + 1
		case s.clause(i, "partition", "by") && s.punct(i+3, "("):
			st.Partitioned = true
			i = s.closing(i+3) + 1
		case s.clause(i, "using"), s.clause(i, "tablespace"):
			n := s.name(i + 1)
			if !n.ok || s.punct(n.to, ".") {
				s.unclassified()
				return
			}
			i = n.to
		case s.clause(i, "with") && s.punct(i+1, "("):
			s.storageOptions(i+1, s.closing(i+1))
			i = s.closing(i+1) + 1
		case s.clause(i, "without", "oids"):
			i += 2
		case s.clause(i, "on", "commit", "drop"):
			i += 3
		case s.clause(i, "on", "commit", "preserve", "rows"), s.clause(i, "on", "commit", "delete", "rows"):
			i += 4
		default:
			s.unclassified()
			return
		}
	}
	if !defined || i > len(s.toks) {
		s.unclassified()
		return
	}
	if columns >= 0 {
		refs, _, ok := s.tableReferences(columns, optionalType)
		if !ok {
			s.unclassified()
			return
		}
		if s.r.template {
			for _, item := range s.items(columns+1, s.closing(columns)) {
				s.admitDefinitionValues(item.from, item.to)
			}
		}
		st.References = refs
	}
	s.emit(st, s.all(), table.span(), bound)
}

func (s *stmt) tableReferences(open int, optionalType bool) ([]RelationName, int, bool) {
	end := s.closing(open)
	if end >= len(s.toks) || !s.punct(end, ")") {
		return nil, open, false
	}
	var refs []RelationName
	for _, item := range s.items(open+1, end) {
		i := item.from
		if s.clause(i, "constraint") {
			if i+1 >= item.to || s.single(i+1) == "" {
				return nil, i, false
			}
			i += 2
		}
		switch {
		case s.clause(i, "like"):
			if n := s.relationObject(i + 1); !n.ok || n.to > item.to {
				return nil, i, false
			}
		case s.clause(i, "foreign", "key") && s.punct(i+2, "("):
			i = s.closing(i+2) + 1
			if i >= item.to || !s.clause(i, "references") {
				return nil, i, false
			}
			ref, _, ok := s.references(i, item.to)
			if !ok {
				return nil, i, false
			}
			refs = append(refs, ref)
		case s.clause(i, "check"), s.clause(i, "unique"), s.clause(i, "primary", "key"),
			s.clause(i, "exclude") && (s.punct(i+1, "(") || s.clause(i+1, "using")):
		default:
			if s.single(i) == "" {
				return nil, i, false
			}
			i++
			if optionalType {
				if s.clause(i, "with", "options") {
					i += 2
				}
			} else {
				_, next, ok := s.typeAt(i)
				if !ok || next > item.to {
					return nil, i, false
				}
				i = next
			}
			columnRefs, ok := s.columnReferences(i, item.to)
			if !ok {
				return nil, i, false
			}
			refs = append(refs, columnRefs...)
		}
	}
	return refs, end + 1, true
}

func (s *stmt) partitionBound(i int) (int, bool) {
	switch {
	case s.is(i, "for", "values"):
		return s.partitionBound(i + 2)
	case s.is(i, "in") && s.punct(i+1, "("):
		end := s.closing(i + 1)
		s.admitExpression(i+2, end)
		return end + 1, true
	case s.is(i, "with") && s.punct(i+1, "("):
		end := s.closing(i + 1)
		for _, item := range s.items(i+2, end) {
			if s.is(item.from, "modulus") || s.is(item.from, "remainder") {
				s.admitExpression(item.from+1, item.to)
			}
		}
		return end + 1, true
	case s.is(i, "from") && s.punct(i+1, "("):
		if to := s.closing(i+1) + 1; s.is(to, "to") && s.punct(to+1, "(") {
			end := s.closing(to + 1)
			s.admitExpression(i+2, to-1)
			s.admitExpression(to+2, end)
			return end + 1, true
		}
	}
	return i, false
}

func (s *stmt) createIndex(i int) {
	st := IndexBuildStatement{Unique: s.is(i, "unique")}
	if st.Unique {
		i++
	}
	if !s.is(i, "index") {
		s.unclassified()
		return
	}
	i++
	if st.Concurrent = s.is(i, "concurrently"); st.Concurrent {
		i++
	}
	if s.is(i, "if", "not", "exists") {
		i += 3
	}
	var index nameRef
	if !s.is(i, "on") {
		index = s.name(i)
		st.Index = index.name
		s.admitName(index.from, index.to)
		i = index.to
	}
	if !s.is(i, "on") {
		s.unclassified()
		return
	}
	i++
	if st.Only = s.is(i, "only"); st.Only {
		i++
	}
	parenthesised := s.punct(i, "(")
	if parenthesised {
		i++
	}
	table := s.object(i)
	if !table.ok {
		s.unclassified()
		return
	}
	st.Table = table.name
	if i = table.to; parenthesised && s.punct(i, ")") {
		i++
	}
	if i < len(s.toks) {
		st.Definition = s.sql[s.toks[i].start:s.toks[len(s.toks)-1].end]
	}
	for k := i; k < len(s.toks); k++ {
		if isNamePart(s.toks[k].kind) {
			st.Names = append(st.Names, s.single(k))
		}
	}
	if s.is(i, "using") {
		i = s.name(i + 1).to
	}
	if s.punct(i, "(") {
		end := s.closing(i)
		if s.r.template {
			s.indexElements(i+1, end)
		}
		i = end + 1
	} else {
		st.partial = "an index build whose columns the reader does not read"
	}
	if s.is(i, "include") && s.punct(i+1, "(") {
		i = s.closing(i+1) + 1
	}
	if s.is(i, "nulls", "not", "distinct") {
		i += 3
	} else if s.is(i, "nulls", "distinct") {
		i += 2
	}
	if s.is(i, "with") && s.punct(i+1, "(") {
		s.storageOptions(i+1, s.closing(i+1))
		i = s.closing(i+1) + 1
	}
	if s.is(i, "tablespace") {
		i = s.name(i + 1).to
	}
	if s.is(i, "where") {
		s.admitExpression(i+1, len(s.toks))
		i = len(s.toks)
	}
	if i != len(s.toks) && st.partial == "" {
		st.partial = "a token of an index build the reader does not place: " + s.words(i, i+1)
	}
	s.emit(st, s.all(), table.span(), index.span())
}

func (s *stmt) indexElements(from, to int) {
	for _, item := range s.items(from, to) {
		i := item.from
		switch n := s.name(i); {
		case s.punct(i, "("):
			s.admitExpression(i+1, s.closing(i))
			i = s.closing(i) + 1
		case n.ok && s.punct(n.to, "(") && s.closing(n.to) < item.to:
			s.admitExpression(i, s.closing(n.to)+1)
			i = s.closing(n.to) + 1
		default:
			i = n.to
		}
		if s.is(i, "collate") {
			i = s.name(i + 1).to
		}
		if opclass := s.name(i); opclass.ok && s.punct(opclass.to, "(") && s.closing(opclass.to) < item.to {
			s.storageOptions(opclass.to, s.closing(opclass.to))
		}
	}
}

func (s *stmt) languageAt(i int) string {
	if i >= len(s.toks) {
		return ""
	}
	switch s.toks[i].kind {
	case sqlWord, sqlQuotedIdentifier:
		return strings.ToLower(s.single(i))
	}
	value, _ := literalValue(s.sql, s.toks[i])
	return strings.ToLower(value)
}

type routineHeader struct {
	name                 nameRef
	closeArgs, body, end int
	bodyEnd              int
	language             string
	unreadLanguage       bool
	trigger              bool
	refusal              anySize
	parsedBody, returned bool
}

func (s *stmt) functionHeader(i int) (routineHeader, bool) {
	h := routineHeader{body: -1, end: len(s.toks)}
	for j := i; j < len(s.toks); j++ {
		if s.punct(j, ";") {
			h.end = j
			break
		}
	}
	header := s.bounded(h.end)
	h.name = header.name(i)
	if !h.name.ok || !header.punct(h.name.to, "(") {
		return h, false
	}
	end, _, complete := header.expressionScope(h.name.to, h.end)
	if !complete {
		return h, false
	}
	h.closeArgs = end - 1
	for j := end; j < h.end; {
		next := j
		switch {
		case header.is(j, "returns", "table") && header.punct(j+2, "("):
			next, _, complete = header.expressionScope(j+2, h.end)
			if !complete {
				return h, false
			}
		case header.is(j, "returns") && !header.is(j+1, "null"):
			next = j + 1
			if header.is(next, "setof") {
				next++
			}
			var result pgType
			if result, next, complete = header.typeAt(next); !complete {
				return h, false
			}
			h.trigger = !header.is(j+1, "setof") && len(result.parts) > 0 && len(result.parts) <= 2 &&
				result.name() == "trigger" && (result.schema() == "" || result.schema() == "pg_catalog") &&
				!result.pct && result.dimensions == 0 && len(result.mods) == 0
		case header.is(j, "language"):
			if j+1 >= h.end {
				return h, false
			}
			next = j + 2
			if isStringLiteral(header.toks[j+1].kind) {
				if next, complete = header.stringLiteralEnd(j + 1); !complete {
					return h, false
				}
				value, decoded := literalValue(header.sql, header.toks[j+1])
				h.language = strings.ToLower(value)
				h.unreadLanguage = !decoded
			} else {
				h.language = header.languageAt(j + 1)
			}
		case header.is(j, "as") && h.body < 0:
			h.body = j + 1
			if next, complete = header.stringLiteralEnd(h.body); !complete {
				return h, false
			}
			if header.punct(next, ",") {
				if next, complete = header.stringLiteralEnd(next + 1); !complete {
					return h, false
				}
			}
		case header.is(j, "begin", "atomic") && h.body < 0:
			end, complete = s.boundedScope(j+2, len(s.toks), "end", true)
			if !complete || end < len(s.toks) && !s.punct(end, ";") {
				return h, false
			}
			h.body, h.bodyEnd, h.end, h.parsedBody = j+2, end-1, end, true
			return h, true
		case header.is(j, "return") && h.body < 0:
			if j+1 >= h.end {
				return h, false
			}
			h.body, h.bodyEnd, h.parsedBody, h.returned = j+1, h.end, true, true
			return h, true
		case header.is(j, "set"), header.is(j, "reset"):
			var setting string
			next, setting, complete = header.routineSetting(j)
			if !complete {
				return h, false
			}
			h.refusal = cmp.Or(h.refusal, functionSettingRefusal(setting))
		case header.is(j, "transform"):
			next = j + 1
			for {
				if !header.is(next, "for", "type") {
					return h, false
				}
				if _, next, complete = header.typeAt(next + 2); !complete {
					return h, false
				}
				if !header.punct(next, ",") {
					break
				}
				next++
			}
		case header.is(j, "support"):
			name := header.name(j + 1)
			if !name.ok {
				return h, false
			}
			next = name.to
		case header.is(j, "external"), header.is(j, "security"):
			next = j + 1
			if header.is(j, "external") {
				if !header.is(next, "security") {
					return h, false
				}
				next++
			}
			if !header.is(next, "definer") && !header.is(next, "invoker") {
				return h, false
			}
			next++
		case header.is(j, "parallel"):
			if !header.is(j+1, "safe") && !header.is(j+1, "unsafe") && !header.is(j+1, "restricted") {
				return h, false
			}
			next = j + 2
		case header.is(j, "cost"), header.is(j, "rows"):
			next = j + 1
			if header.punct(next, "+") || header.punct(next, "-") {
				next++
			}
			if next >= h.end || header.toks[next].kind != sqlNumber {
				return h, false
			}
			next++
		case header.is(j, "called", "on", "null", "input"), header.is(j, "returns", "null", "on", "null", "input"):
			next = j + 4
			if header.is(j, "returns") {
				next++
			}
		case header.is(j, "not", "leakproof"):
			next = j + 2
		case header.is(j, "immutable"), header.is(j, "stable"), header.is(j, "volatile"), header.is(j, "strict"),
			header.is(j, "leakproof"), header.is(j, "window"):
			next = j + 1
		case header.is(j, "with") && header.punct(j+1, "("):
			next, _, complete = header.expressionScope(j+1, h.end)
			if !complete {
				return h, false
			}
		default:
			return h, false
		}
		if next <= j || next > h.end {
			return h, false
		}
		j = next
	}
	return h, h.body >= 0 || h.language != ""
}

func (s *stmt) routineSetting(i int) (int, string, bool) {
	reset := s.is(i, "reset")
	i++
	setting, value := "", i
	switch {
	case s.is(i, "time", "zone"):
		setting, value = "timezone", i+2
	case s.is(i, "session", "authorization"):
		setting, value = "session_authorization", i+2
	case s.is(i, "transaction", "isolation", "level") && reset:
		return i + 3, "transaction_isolation", true
	case s.is(i, "transaction", "snapshot") && !reset:
		setting, value = "transaction_snapshot", i+2
	case s.is(i, "xml", "option") && !reset:
		setting, value = "xmloption", i+2
	case !reset && (s.is(i, "schema") || s.is(i, "role") || s.is(i, "names")) && !s.is(i+1, "to") && !s.punct(i+1, "=") && !s.is(i+1, "from"):
		setting, value = s.word(i), i+1
		if setting == "schema" {
			setting = "search_path"
		} else if setting == "names" {
			setting = "client_encoding"
			if value == len(s.toks) || !isStringLiteral(s.toks[value].kind) && !s.is(value, "default") {
				return value, setting, true
			}
		}
	default:
		n := s.name(i)
		if !n.ok {
			return i, "", false
		}
		setting = s.settingAt(i)
		if reset {
			return n.to, setting, true
		}
		i = n.to
		if s.is(i, "from", "current") {
			return i + 2, setting, true
		}
		if !s.is(i, "to") && !s.punct(i, "=") {
			return i, "", false
		}
		value = i + 1
	}
	if reset {
		return value, setting, true
	}
	for i = value; ; i++ {
		if setting == "timezone" && s.is(i, "interval") {
			i++
			if s.punct(i, "(") {
				end, _, complete := s.expressionScope(i, len(s.toks))
				if !complete {
					return end, "", false
				}
				i = end
			}
			end, complete := s.stringLiteralEnd(i)
			if !complete {
				return end, "", false
			}
			i = end
			if s.is(i, "hour") || s.is(i, "minute") {
				i++
				if s.is(i, "to", "minute") {
					i += 2
				}
			}
		} else {
			if s.punct(i, "+") || s.punct(i, "-") {
				i++
			}
			if i >= len(s.toks) {
				return i, "", false
			}
			switch s.toks[i].kind {
			case sqlWord, sqlQuotedIdentifier, sqlNumber:
				i++
			case sqlString, sqlDollarString, sqlUnicodeEscape:
				end, complete := s.stringLiteralEnd(i)
				if !complete {
					return end, "", false
				}
				i = end
			default:
				return i, "", false
			}
		}
		if !s.punct(i, ",") {
			return i, setting, true
		}
	}
}

func (s *stmt) createFunction(i int) error {
	header, complete := s.functionHeader(i)
	if !complete || header.end != len(s.toks) {
		s.unclassified()
		return nil
	}
	if header.unreadLanguage {
		s.emit(DynamicSQL{why: dynamicLanguage}, s.all())
		defer s.r.declaration(s.toks)()
		return nil
	}
	f := CreateFunction{Name: header.name.name, Language: header.language, refusal: header.refusal}
	f.trigger = f.Language == "plpgsql" && header.trigger
	body, parsedBody := header.body, header.parsedBody
	if parsedBody {
		if header.returned {
			f.Body = "select " + strings.TrimSpace(s.sql[s.toks[body].start:s.toks[header.bodyEnd-1].end])
		} else {
			f.Body = strings.TrimSpace(s.sql[s.toks[body-1].end:s.toks[header.bodyEnd].start])
		}
		if f.Language == "" {
			f.Language = "sql"
		}
	} else if body >= 0 {
		var decoded bool
		f.Body, decoded = literalValue(s.sql, s.toks[body])
		if !decoded {
			why := dynamicEscape
			if f.Language != "plpgsql" && f.Language != "sql" {
				why = dynamicLanguage
			}
			s.emit(DynamicSQL{why: why}, s.all())
			defer s.r.declaration(s.toks)()
			return nil
		}
	}
	var parameters strings.Builder
	var metadata *strings.Builder
	if f.Language == "plpgsql" {
		metadata = &parameters
	}
	var completeArgs bool
	f.Args, f.copiesType, f.underscoreArg, completeArgs = s.functionArgs(header.name.to+1, header.closeArgs, false, metadata)
	if !completeArgs {
		s.unclassified()
		return nil
	}
	if metadata != nil && s.is(header.closeArgs+1, "returns", "table") && s.punct(header.closeArgs+3, "(") {
		if _, _, _, ok := s.functionArgs(header.closeArgs+4, s.closing(header.closeArgs+3), true, metadata); !ok {
			s.unclassified()
			return nil
		}
	}
	f.parameters = parameters.String()
	s.emit(f, s.all())
	defer s.r.declaration(s.toks)()
	if parsedBody {
		return s.r.body(true, -1, func() error { return s.r.readSQL(f.Body) })
	}
	if body < 0 {
		return nil
	}
	return s.r.body(true, -1, func() error { return s.r.routineBody(f) })
}

type routineParameter struct {
	mode    byte
	name    string
	typ     pgType
	integer bool
}

func (s *stmt) parameterMode(i, end int) (byte, int) {
	if s.is(i, "in", "out") && i+2 < end {
		return 'b', i + 2
	}
	mode := byte(0)
	switch s.word(i) {
	case "in":
		mode = 'i'
	case "out":
		mode = 'o'
	case "inout":
		mode = 'b'
	case "variadic":
		mode = 'v'
	}
	if mode != 0 && i+1 < end {
		return mode, i + 1
	}
	return 0, i
}

func (s *stmt) routineParameter(from, to int, output bool) (routineParameter, bool) {
	p := routineParameter{mode: 'i'}
	end := to
	for i := from; i < to; i++ {
		if s.punct(i, "(") || s.punct(i, "[") {
			i = s.closing(i)
			continue
		}
		if s.is(i, "default") || s.punct(i, "=") {
			if i+1 == to || output {
				return p, false
			}
			end = i
			break
		}
	}
	i := from
	if output {
		p.mode = 't'
	} else if mode, next := s.parameterMode(i, end); mode != 0 {
		p.mode, i = mode, next
	}
	if s.is(i, "setof") {
		return p, false
	}
	bounded := s.bounded(end)
	typ, next, ok := bounded.typeAt(i)
	if output || !ok || next != end {
		if i >= end || !isNamePart(s.toks[i].kind) || reservedName(s.sql, s.toks, i) {
			return p, false
		}
		p.name = s.single(i)
		i++
		if s.is(i, "setof") {
			return p, false
		}
		if !output {
			if mode, next := s.parameterMode(i, end); mode != 0 {
				if p.mode != 'i' {
					return p, false
				}
				p.mode, i = mode, next
			}
		}
		typ, next, ok = bounded.typeAt(i)
	}
	if !ok || next != end || i >= end {
		return p, false
	}
	p.typ = typ
	p.integer = integerKeyword(s.sql, s.toks[i:end])
	return p, true
}

func (s *stmt) functionArgs(from, to int, output bool, metadata *strings.Builder) (args string, copiesType, underscoreArg, complete bool) {
	if from == to {
		return "", false, false, true
	}
	if s.punct(to-1, ",") {
		return "", false, false, false
	}
	var types []string
	for _, item := range s.items(from, to) {
		p, ok := s.routineParameter(item.from, item.to, output)
		if !ok {
			return "", false, false, false
		}
		if metadata != nil {
			appendBinding(metadata, p.name, plDatum{kind: plTypeKind(p.typ), integer: p.integer})
		}
		if p.mode == 'o' || p.mode == 't' {
			continue
		}
		types = append(types, p.typ.identity())
		copiesType = copiesType || p.typ.pct
		underscoreArg = underscoreArg || len(p.typ.parts) > 0 && strings.HasPrefix(p.typ.name(), "_")
	}
	return strings.Join(types, ", "), copiesType, underscoreArg, true
}

func (f CreateFunction) argTypes() []string {
	var types []string
	quoted, from := false, 0
	for i := 0; i <= len(f.Args); i++ {
		switch {
		case i < len(f.Args) && f.Args[i] == '"':
			quoted = !quoted
		case i == len(f.Args) || f.Args[i] == ',' && !quoted:
			if t := strings.TrimSuffix(strings.TrimSpace(f.Args[from:i]), "[]"); t != "" {
				types = append(types, t)
			}
			from = i + 1
		}
	}
	return types
}

type pgType struct {
	parts      []string
	mods       []string
	dimensions int
	pct        bool
}

func (t pgType) identity() string {
	parts := t.parts
	if len(parts) == 2 && (parts[0] == "pg_catalog" || parts[0] == "public" && !catalogTypeNames[parts[1]]) {
		parts = parts[1:]
	}
	quoted := make([]string, len(parts))
	for i, part := range parts {
		quoted[i] = quotedPart(part)
	}
	name := strings.Join(quoted, ".")
	if t.pct {
		name += "%type"
	}
	if t.dimensions != 0 {
		name += "[]"
	}
	return name
}

func quotedPart(part string) string {
	plain := part != ""
	for i, c := range part {
		if !(c >= 'a' && c <= 'z' || c == '_' || i > 0 && c >= '0' && c <= '9') {
			plain = false
			break
		}
	}
	if plain {
		return part
	}
	return `"` + strings.ReplaceAll(part, `"`, `""`) + `"`
}

func (t pgType) name() string { return t.parts[len(t.parts)-1] }

func (t pgType) schema() string {
	if len(t.parts) == 2 {
		return t.parts[0]
	}
	return ""
}

func (t pgType) catalog() bool { return len(t.parts) == 2 && t.parts[0] == "pg_catalog" }

func (s *stmt) typeAt(i int) (pgType, int, bool) {
	var t pgType
	system := func(name string, next int) { t.parts, i = []string{"pg_catalog", name}, next }
	modifiers := func() {
		if s.punct(i, "(") {
			end := s.closing(i)
			for _, item := range s.items(i+1, end) {
				var text []string
				for k := item.from; k < item.to; k++ {
					text = append(text, s.sql[s.toks[k].start:s.toks[k].end])
				}
				t.mods = append(t.mods, strings.Join(text, ""))
			}
			i = end + 1
		}
	}
	word := s.word(i)
	if word == "national" && (s.is(i+1, "char") || s.is(i+1, "character")) {
		i++
		word = s.word(i)
	}
	switch word {
	case "int", "integer":
		system("int4", i+1)
	case "smallint":
		system("int2", i+1)
	case "bigint":
		system("int8", i+1)
	case "real":
		system("float4", i+1)
	case "boolean":
		system("bool", i+1)
	case "float":
		system("float8", i+1)
		if s.punct(i, "(") {
			if i+1 < len(s.toks) {
				if precision, err := strconv.Atoi(s.sql[s.toks[i+1].start:s.toks[i+1].end]); err == nil && precision <= 24 {
					t.parts = []string{"pg_catalog", "float4"}
				}
			}
			i = s.closing(i) + 1
		}
	case "decimal", "dec", "numeric":
		system("numeric", i+1)
		modifiers()
	case "character", "char", "nchar":
		j := i + 1
		if s.is(j, "varying") {
			system("varchar", j+1)
			modifiers()
			break
		}
		system("bpchar", j)
		if modifiers(); len(t.mods) == 0 {
			t.mods = []string{"1"}
		}
	case "varchar":
		system("varchar", i+1)
		modifiers()
	case "bit":
		if s.is(i+1, "varying") {
			system("varbit", i+2)
			modifiers()
			break
		}
		system("bit", i+1)
		if modifiers(); len(t.mods) == 0 {
			t.mods = []string{"1"}
		}
	case "timestamp", "time":
		name := s.word(i)
		i++
		modifiers()
		switch {
		case s.is(i, "with", "time", "zone"):
			name += "tz"
			i += 3
		case s.is(i, "without", "time", "zone"):
			i += 3
		}
		t.parts = []string{"pg_catalog", name}
	case "interval":
		i++
		for s.is(i, "year") || s.is(i, "month") || s.is(i, "day") || s.is(i, "hour") || s.is(i, "minute") || s.is(i, "second") || s.is(i, "to") {
			i++
		}
		t.parts = []string{"pg_catalog", "interval"}
		modifiers()
	case "double":
		if s.is(i+1, "precision") {
			system("float8", i+2)
			break
		}
		fallthrough
	default:
		n := s.name(i)
		if !n.ok || reservedName(s.sql, s.toks, i) {
			return t, i, false
		}
		t.parts, i = n.parts, n.to
		if len(t.parts) > 2 {
			t.parts = t.parts[len(t.parts)-2:]
		}
		if s.punct(i, "%") && s.is(i+1, "type") {
			t.pct = true
			i += 2
		}
		modifiers()
	}
	for {
		switch {
		case s.punct(i, "["):
			t.dimensions++
			i = s.closing(i) + 1
			continue
		case s.is(i, "array"):
			t.dimensions++
			i++
			if s.punct(i, "[") {
				i = s.closing(i) + 1
			}
			continue
		}
		break
	}
	return t, i, true
}

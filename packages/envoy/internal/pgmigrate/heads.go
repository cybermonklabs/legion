package pgmigrate

import (
	"slices"
	"strings"
)

// names reads the comma-separated names from i, after an optional if exists, each perhaps
// followed by an argument list or a column list.
func (s *stmt) names(i int) []nameRef {
	if s.is(i, "if", "exists") {
		i += 2
	}
	var names []nameRef
	for {
		n := s.name(i)
		if !n.ok {
			return names
		}
		names = append(names, n)
		i = n.to
		if s.punct(i, "(") {
			i = s.closing(i) + 1
		}
		if !s.punct(i, ",") {
			return names
		}
		i++
	}
}

// dropOthers are the drop object words of a NoTable that keeps no names (DropOther).
var dropOthers = []string{
	"rule", "cast", "operator", "collation", "conversion", "statistics", "text", "access", "event", "foreign",
	"server", "publication", "transform", "language", "procedural",
}

func (s *stmt) drop() {
	switch {
	case s.is(1, "index"):
		i := 2
		if s.is(i, "concurrently") {
			i++
		}
		st := IndexDropStatement{}
		var allowed []span
		for _, n := range s.names(i) {
			st.Indexes = append(st.Indexes, n.name)
			allowed = append(allowed, n.span())
		}
		s.emit(st, s.all(), allowed...)
		return
	case s.is(1, "trigger"):
		s.onTable(TableDropTrigger, 2)
		return
	case s.is(1, "policy"):
		s.onTable(TablePolicy, 2)
		return
	case s.is(1, "domain"):
		for _, n := range s.names(2) {
			s.emit(AlterDomain{Domain: n.name}, s.all())
		}
		return
	}
	for words, kind := range dropKinds {
		if fields := strings.Fields(words); s.is(1, fields...) {
			st := NoTable{Head: s.head(), DropKind: kind}
			for _, n := range s.names(1 + len(fields)) {
				st.Dropped = append(st.Dropped, n.name)
			}
			s.emit(st, s.all())
			return
		}
	}
	if slices.Contains(dropOthers, s.word(1)) {
		s.emit(NoTable{Head: s.head(), DropKind: DropOther}, s.all())
		return
	}
	s.unclassified()
}

// do reads a do block: its body, written as a string literal the reader decodes, in language
// plpgsql or sql, as a body's; any other, and a body a plain string of which holds a backslash
// right before a quote (backslashBeforeQuote), is DynamicSQL. Only a PL/pgSQL body in a dollar
// quote places its statements (bodyOffset), since the runner writes a measure in PL/pgSQL.
func (s *stmt) do() error {
	language, body := "plpgsql", -1
	for i := 1; i < len(s.toks); i++ {
		switch {
		case s.is(i, "language") && i+1 < len(s.toks):
			language = s.languageAt(i + 1)
			i++
		case body < 0 && (s.toks[i].kind == sqlString || s.toks[i].kind == sqlDollarString || s.toks[i].kind == sqlUnicodeEscape):
			body = i
		default:
			s.r.statements = append(s.r.statements, DynamicSQL{})
			return nil
		}
	}
	if body < 0 {
		s.r.statements = append(s.r.statements, DynamicSQL{})
		return nil
	}
	value, ok := literalValue(s.sql, s.toks[body])
	offset := -1
	if language == "plpgsql" {
		offset = s.r.bodyOffset(s.sql, s.toks[body])
	}
	return s.r.body(false, offset, func() error {
		switch {
		case language != "plpgsql" && language != "sql":
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicLanguage})
		case !ok:
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicEscape})
		case backslashBeforeQuote(value):
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicBackslash})
		case language == "plpgsql":
			return s.r.readPlpgsql(value)
		default:
			return s.r.readSQL(value)
		}
		return nil
	})
}

// eachTable reads the comma-separated tables from i of a truncate or a lock, each perhaps after
// only or followed by *.
func (s *stmt) eachTable(i int, read func(nameRef)) {
	for {
		if s.is(i, "only") {
			i++
		}
		n := s.name(i)
		if !n.ok {
			return
		}
		read(n)
		i = n.to
		if s.punct(i, "*") {
			i++
		}
		if !s.punct(i, ",") {
			return
		}
		i++
	}
}

func (s *stmt) truncate() {
	i := 1
	if s.is(i, "table") {
		i++
	}
	s.eachTable(i, func(n nameRef) { s.emit(Truncate{Table: n.name}, s.all()) })
}

func (s *stmt) lock() {
	i := 1
	if s.is(i, "table") {
		i++
	}
	s.eachTable(i, func(n nameRef) { s.emit(TableStatement{Kind: TableLock, Table: n.name}, s.all()) })
}

func (s *stmt) reindex() {
	i := 1
	if s.punct(i, "(") {
		i = s.closing(i) + 1
	}
	kind := s.word(i)
	i++
	if s.is(i, "concurrently") {
		i++
	}
	n := s.name(i)
	switch {
	case n.ok && kind == "table":
		s.emit(ReindexTable{Table: n.name}, s.all(), n.span())
	case n.ok && kind == "index":
		s.emit(ReindexIndex{Index: n.name}, s.all(), n.span())
	default:
		s.unclassified()
	}
}

func (s *stmt) cluster() {
	i := 1
	if s.punct(i, "(") {
		i = s.closing(i) + 1
	} else if s.is(i, "verbose") {
		i++
	}
	table := s.name(i)
	if !table.ok {
		s.unclassified()
		return
	}
	var index RelationName
	switch {
	case s.is(table.to, "on"):
		index, table = table.name, s.name(table.to+1)
	case s.is(table.to, "using"):
		index = s.name(table.to + 1).name
	}
	s.emit(ClusterTable{Table: table.name, Index: index}, s.all(), table.span())
}

func (s *stmt) analyze() {
	i := 1
	if s.punct(i, "(") {
		i = s.closing(i) + 1
	} else if s.is(i, "verbose") {
		i++
	}
	if i >= len(s.toks) {
		s.emit(TableStatement{Kind: TableAnalyze}, s.all())
		return
	}
	for _, n := range s.names(i) {
		s.emit(TableStatement{Kind: TableAnalyze, Table: n.name}, s.all())
	}
}

func (s *stmt) comment() {
	st := TableStatement{Kind: TableComment}
	switch {
	case s.is(1, "on", "table"):
		st.Table = s.name(3).name
	case s.is(1, "on", "column"):
		if n := s.name(3); len(n.parts) > 1 {
			st.Table, st.Column = nameOfParts(n.parts[:len(n.parts)-1], n.name.Placeholder), n.parts[len(n.parts)-1]
		}
	}
	s.emit(st, s.all())
}

// grantObjects are the words after a grant's on that name objects other than tables.
var grantObjects = map[string]bool{
	"sequence": true, "database": true, "domain": true, "foreign": true, "function": true, "procedure": true,
	"routine": true, "language": true, "large": true, "parameter": true, "schema": true, "tablespace": true,
	"type": true, "all": true,
}

func (s *stmt) grant() {
	kind := TableGrant
	if s.is(0, "revoke") {
		kind = TableRevoke
	}
	on := s.find(1, "on")
	if on < 0 {
		s.emit(NoTable{Head: s.head(), role: true}, s.all())
		return
	}
	i := on + 1
	switch {
	case s.is(i, "table"):
		i++
	case grantObjects[s.word(i)]:
		s.emit(TableStatement{Kind: kind}, s.all())
		return
	}
	for _, n := range s.names(i) {
		s.emit(TableStatement{Kind: kind, Table: n.name}, s.all())
	}
}

package pgmigrate

import (
	"slices"
	"strings"
)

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
		s.admitName(n.from, n.to)
		names = append(names, n)
		i = n.to
		if s.punct(i, "(") {
			end := s.closing(i)
			if s.r.template {
				s.argumentTypes(i+1, end)
			}
			i = end + 1
		}
		if !s.punct(i, ",") {
			return names
		}
		i++
	}
}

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

func (s *stmt) do() error {
	language, body := "plpgsql", -1
	for i := 1; i < len(s.toks); i++ {
		switch {
		case s.is(i, "language") && i+1 < len(s.toks):
			language = s.languageAt(i + 1)
			i++
		case body < 0 && isStringLiteral(s.toks[i].kind):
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
		var err error
		controlOnly := false
		switch {
		case language != "plpgsql" && language != "sql":
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicLanguage})
		case !ok:
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicEscape})
		case backslashBeforeQuote(value):
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicBackslash})
		case language == "plpgsql":
			controlOnly, err = s.r.readPlpgsqlBody(value)
		default:
			err = s.r.readSQL(value)
		}
		if err == nil && controlOnly {
			s.emit(DML{}, s.all())
		}
		return err
	})
}

type relationTarget struct {
	name       RelationName
	only       bool
	unconfined bool
}

func (t relationTarget) confinement(how string) anySize {
	if !t.unconfined {
		return anySize{}
	}
	return confinementRefusal(how, t.name)
}

var relationNameKeywords = wordSet(`authorization binary collation concurrently cross current_schema freeze full
	ilike inner is isnull join left like natural notnull outer overlaps right similar tablesample verbose`)

func (s *stmt) relationIdentifier(i int) bool {
	return i < len(s.toks) && isNamePart(s.toks[i].kind) && !reservedKeywords[s.word(i)] && !relationNameKeywords[s.word(i)]
}

func (s *stmt) relationObject(i int) nameRef {
	n := s.object(i)
	if n.ok && (len(n.parts) > 2 || !s.relationIdentifier(i) || s.punct(n.to, ".")) {
		n.ok = false
		delete(s.r.objects, s.toks[i].id)
	}
	return n
}

func (s *stmt) relationExpr(i int) (relationTarget, int, bool) {
	only := s.is(i, "only") && !s.punct(i+1, ".")
	if only {
		i++
	}
	parenthesized := only && s.punct(i, "(")
	if parenthesized {
		i++
	}
	n := s.relationObject(i)
	if !n.ok {
		return relationTarget{}, i, false
	}
	i = n.to
	if parenthesized {
		if !s.punct(i, ")") {
			return relationTarget{}, i, false
		}
		i++
	}
	if s.punct(i, "*") {
		if only {
			return relationTarget{}, i, false
		}
		i++
	}
	unconfined := s.r.template && n.name.Placeholder != "" && n.name.SchemaPlaceholder == "" && n.name.Schema == "" && !(len(n.parts) == 2 && n.parts[0] == "public")
	return relationTarget{name: n.name, only: only, unconfined: unconfined}, i, true
}

func (s *stmt) relationExprs(i int) ([]relationTarget, int, bool) {
	var targets []relationTarget
	for {
		target, end, ok := s.relationExpr(i)
		if !ok {
			return nil, end, false
		}
		targets = append(targets, target)
		i = end
		if !s.punct(i, ",") {
			return targets, i, true
		}
		i++
	}
}

func (s *stmt) vacuumRelations(i int) ([]relationTarget, int, bool) {
	var targets []relationTarget
	for {
		n := s.object(i)
		if !n.ok || len(n.parts) > 2 || !s.relationIdentifier(i) || s.punct(n.to, ".") {
			return nil, i, false
		}
		i = n.to
		if s.punct(i, "(") {
			end := s.closing(i)
			if end >= len(s.toks) || !s.punct(end, ")") {
				return nil, i, false
			}
			s.admitNames(i+1, end)
			for i++; ; i++ {
				if i >= end || !s.relationIdentifier(i) {
					return nil, i, false
				}
				i++
				if i == end {
					break
				}
				if !s.punct(i, ",") {
					return nil, i, false
				}
			}
			i++
		}
		targets = append(targets, relationTarget{name: n.name})
		if !s.punct(i, ",") {
			return targets, i, true
		}
		i++
	}
}

func (s *stmt) truncate() {
	i := 1
	if s.is(i, "table") {
		i++
	}
	targets, i, ok := s.relationExprs(i)
	if s.is(i, "restart", "identity") || s.is(i, "continue", "identity") {
		i += 2
	}
	cascade := s.is(i, "cascade")
	if cascade || s.is(i, "restrict") {
		i++
	}
	if !ok || i != len(s.toks) {
		s.unclassified()
		return
	}
	for _, target := range targets {
		s.emit(Truncate{Table: target.name, Only: target.only, Cascade: cascade, refusal: target.confinement("writes")}, s.all())
	}
}

func (s *stmt) lock() {
	i := 1
	if s.is(i, "table") {
		i++
	}
	targets, i, ok := s.relationExprs(i)
	if s.is(i, "in") {
		i++
		switch {
		case s.is(i, "share", "update", "exclusive"), s.is(i, "share", "row", "exclusive"):
			i += 3
		case s.is(i, "access", "share"), s.is(i, "access", "exclusive"),
			s.is(i, "row", "share"), s.is(i, "row", "exclusive"):
			i += 2
		case s.is(i, "share"), s.is(i, "exclusive"):
			i++
		default:
			ok = false
		}
		if !s.is(i, "mode") {
			ok = false
		}
		i++
	}
	if s.is(i, "nowait") {
		i++
	}
	if !ok || i != len(s.toks) {
		s.unclassified()
		return
	}
	for _, target := range targets {
		s.emit(TableStatement{Kind: TableLock, Table: target.name, refusal: target.confinement("locks")}, s.all())
	}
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
	s.admitName(n.from, n.to)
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
	s.admitName(table.from, table.to)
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

func (s *stmt) analyzeOptions(i int) (int, bool) {
	end := s.closing(i)
	if end >= len(s.toks) || !s.punct(end, ")") {
		return i, false
	}
	for i++; ; i++ {
		if i >= end {
			return i, false
		}
		option := s.single(i)
		if option != "verbose" && option != "skip_locked" && option != "buffer_usage_limit" {
			return i, false
		}
		i++
		argument := i
		if s.punct(i, "+") || s.punct(i, "-") {
			i++
			if i >= end || s.toks[i].kind != sqlNumber {
				return i, false
			}
			i++
		} else if i < end && !s.punct(i, ",") {
			switch s.toks[i].kind {
			case sqlWord, sqlQuotedIdentifier:
				if reservedKeywords[s.word(i)] && !s.is(i, "true") && !s.is(i, "false") && !s.is(i, "on") {
					return i, false
				}
			case sqlNumber, sqlString, sqlDollarString, sqlUnicodeEscape:
			default:
				return i, false
			}
			i++
		}
		if option == "buffer_usage_limit" && i == argument {
			return i, false
		}
		if i == end {
			return i + 1, true
		}
		if !s.punct(i, ",") {
			return i, false
		}
	}
}

func (s *stmt) analyze() {
	i := 1
	if s.punct(i, "(") {
		var ok bool
		i, ok = s.analyzeOptions(i)
		if !ok {
			s.unclassified()
			return
		}
	} else if s.is(i, "verbose") {
		i++
	}
	if i == len(s.toks) {
		s.emit(TableStatement{Kind: TableAnalyze}, s.all())
		return
	}
	targets, end, ok := s.vacuumRelations(i)
	if !ok || end != len(s.toks) {
		s.unclassified()
		return
	}
	for _, target := range targets {
		s.emit(TableStatement{Kind: TableAnalyze, Table: target.name}, s.all())
	}
}

func (s *stmt) comment() {
	st := TableStatement{Kind: TableComment}
	target := -1
	if s.is(1, "on") {
		target = 2 + s.objectKind(2)
		switch s.word(2) {
		case "role", "database", "tablespace":
			st.CommentTarget = s.word(2)
			st.CommentScope = CommentShared
		case "table":
			st.CommentTarget = "table"
			st.Table = s.name(3).name
			st.CommentScope = CommentLocal
		case "column":
			st.CommentTarget = "column"
			st.CommentScope = CommentLocal
			if n := s.name(3); len(n.parts) > 1 {
				placeholders := n.placeholders
				if placeholders != nil {
					placeholders = placeholders[:len(n.parts)-1]
				}
				st.Table, st.Column = nameOfParts(n.parts[:len(n.parts)-1], placeholders), n.parts[len(n.parts)-1]
			}
		case "index", "sequence", "view", "function", "procedure", "routine", "type", "domain", "schema", "extension":
			st.CommentTarget = s.word(2)
			st.CommentScope = CommentLocal
		case "materialized":
			if s.is(3, "view") {
				st.CommentTarget = "materialized view"
				st.CommentScope = CommentLocal
			}
		case "publication":
			st.CommentTarget = "publication"
		}
	}
	if target > 0 && s.r.template {
		if n := s.name(target); n.ok {
			s.admitName(n.from, n.to)
			i := n.to
			if s.punct(i, "(") {
				end := s.closing(i)
				s.argumentTypes(i+1, end)
				i = end + 1
			}
			if s.is(i, "on") {
				m := s.name(i + 1)
				s.admitName(m.from, m.to)
			}
		}
		if k := len(s.toks) - 2; s.is(k, "is") {
			s.admitValue(k + 1)
		}
	}
	s.emit(st, s.all())
}

func (s *stmt) argumentTypes(from, to int) {
	for _, item := range s.items(from, to) {
		for k := item.from; k < item.to; k++ {
			if s.typeSpan(k, item.to) {
				s.admitName(k, item.to)
				break
			}
		}
	}
}

func (s *stmt) objectKind(i int) int {
	switch {
	case s.is(i, "foreign", "data", "wrapper"), s.is(i, "text", "search"):
		return 3
	case s.is(i, "foreign", "table"), s.is(i, "event", "trigger"), s.is(i, "access", "method"), s.is(i, "large", "object"),
		s.is(i, "operator", "class"), s.is(i, "operator", "family"), s.is(i, "materialized", "view"):
		return 2
	}
	return 1
}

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
		if s.r.template && !s.grantedRoles() {
			s.unexpected(len(s.toks))
			return
		}
		s.emit(NoTable{Head: s.head(), role: true, ChangesRole: true}, s.all())
		return
	}
	if s.r.template {
		s.privileges(0)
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

func (s *stmt) privileges(start int) {
	on := s.find(start+1, "on")
	if on < 0 {
		return
	}
	for k := start + 1; k < on; k++ {
		if s.punct(k, "(") {
			end := s.closing(k)
			s.admitNames(k+1, end)
			k = end
		}
	}
	grantee := "to"
	if s.is(start, "revoke") {
		grantee = "from"
	}
	to := s.find(on, grantee)
	switch i := on + 1; {
	case s.is(i, "all") && s.is(i+2, "in", "schema"):
		s.names(i + 4)
	case s.is(i, "foreign", "data", "wrapper"):
		s.names(i + 3)
	case s.is(i, "foreign", "server"):
		s.names(i + 2)
	case s.is(i, "large", "object") && to > i:
		for _, item := range s.items(i+2, to) {
			if item.to == item.from+1 {
				s.admitValue(item.from)
			}
		}
	case grantObjects[s.word(i)] && !s.is(i, "all") && !s.is(i, "foreign") && !s.is(i, "large"):
		s.names(i + 1)
	}
	if to >= 0 {
		s.roleList(to + 1)
	}
	if k := s.find(on, "granted", "by"); k >= 0 {
		s.roleList(k + 2)
	}
}

func (s *stmt) grantedRoles() bool {
	i, revoke := 1, s.is(0, "revoke")
	if revoke && (s.is(i, "admin", "option", "for") || s.is(i, "inherit", "option", "for") || s.is(i, "set", "option", "for")) {
		i += 3
	}
	if i = s.roleList(i); !s.is(i, "to") && !s.is(i, "from") {
		return false
	}
	i = s.roleList(i + 1)
	if !revoke && s.is(i, "with") {
		for i++; ; i += 3 {
			if !s.is(i, "admin") && !s.is(i, "inherit") && !s.is(i, "set") || !s.is(i+1, "option") && !s.is(i+1, "true") && !s.is(i+1, "false") {
				return false
			}
			if !s.punct(i+2, ",") {
				i += 2
				break
			}
		}
	}
	if s.is(i, "granted", "by") {
		i = s.roleList(i + 2)
	}
	if revoke && (s.is(i, "cascade") || s.is(i, "restrict")) {
		i++
	}
	return i == len(s.toks)
}

func (s *stmt) roleList(i int) int {
	for {
		n := s.name(i)
		if !n.ok || len(n.parts) != 1 {
			return i
		}
		s.admitName(n.from, n.to)
		if i = n.to; !s.punct(i, ",") {
			return i
		}
		i++
	}
}

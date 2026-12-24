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
		// PostgreSQL runs the view's query, then builds its indexes, inside the statement, so it
		// stays a statement the reader does not classify, as refresh materialized view does.
		s.unclassified()
	case s.is(i, "view"), s.is(i, "recursive", "view"):
		if i = s.find(i, "view") + 1; s.is(i, "if", "not", "exists") {
			i += 3
		}
		n := s.name(i).name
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
		n := s.name(i + 1)
		switch {
		case s.punct(n.to, "("):
			s.functionObject("create type", makesBaseType)
		case s.is(n.to, "as", "range") && s.punct(n.to+2, "(") && s.rangeFunctions(n.to+2):
			s.functionObject("create type", makesRangeType)
		case s.is(n.to, "as") && (s.punct(n.to+1, "(") || s.is(n.to+1, "enum") || s.is(n.to+1, "range")):
			s.emit(CreateType{Type: n.name}, s.all())
		default:
			s.unclassified()
		}
	case s.is(i, "domain"):
		n := s.name(i + 1)
		from := n.to
		if s.is(from, "as") {
			from++
		}
		if _, end, ok := s.typeAt(from); ok {
			from = end
		}
		s.emit(AlterDomain{Domain: n.name, refusal: domainRefusal(s.appliedFunctions(from, len(s.toks)))}, s.all())
	case s.is(i, "schema"):
		// A schema element is a statement of its own, which the reader would not read.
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
		s.emit(NoTable{Head: s.head(), refusal: refusal}, s.all())
	case s.is(i, "sequence"):
		if i++; s.is(i, "if", "not", "exists") {
			i += 3
		}
		s.emit(NoTable{Head: s.head(), refusal: relationRefusal("creates", s.name(i).name, temporary)}, s.all())
	case s.is(i, "role"), s.is(i, "group"), s.is(i, "user") && !s.is(i+1, "mapping"):
		s.emit(NoTable{Head: s.head(), role: true}, s.all())
	case s.is(i, "extension"):
		s.noTable()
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

// functionObject emits the statement, whose form head writes, that what says it does: it makes or
// changes an object through which a later statement runs a function it does not name
// (functionObjectRefusal).
func (s *stmt) functionObject(head, what string) {
	s.emit(NoTable{Head: head, refusal: functionObjectRefusal(what)}, s.all())
}

// rangeFunctions says whether the options of a create type … as range, in the parentheses that
// open at i, name a function: a canonical or a subtype_diff one.
func (s *stmt) rangeFunctions(i int) bool {
	return slices.ContainsFunc(s.items(i+1, s.closing(i)), func(item span) bool {
		return s.is(item.from, "canonical") || s.is(item.from, "subtype_diff")
	})
}

// tableQuery is why the reader reads the query of a create table … as from i only in part, or "":
// what follows as is no query (create table … as execute).
func (s *stmt) tableQuery(i int) string {
	if !s.startsQuery(i) {
		return "a create table … as of a query the reader does not read"
	}
	return ""
}

// onTable reads a statement that names its table after its first on, from i: a trigger's or a
// policy's.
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
	s.emit(TableStatement{Kind: kind, Table: s.name(on + 1).name}, s.all())
}

// createTable reads a create table whose name may begin at i: its columns' list, of a type or
// partition of a parent with its bound, then its inherits, partition by, using, with, on commit
// and tablespace; or as a query (tableQuery).
func (s *stmt) createTable(i int, temporary bool) {
	ifNotExists := s.is(i, "if", "not", "exists")
	if ifNotExists {
		i += 3
	}
	table := s.name(i)
	if !table.ok {
		s.unclassified()
		return
	}
	st := CreateTable{Table: table.name, IfNotExists: ifNotExists, Temporary: temporary || table.name.Schema == "pg_temp"}
	if as := s.find(table.to, "as"); as >= 0 {
		if st.partial = s.tableQuery(as + 1); st.partial == "" {
			s.withWrites(s.readQuery(as+1, len(s.toks)))
		}
		s.emit(st, s.all(), table.span())
		return
	}
	partial := func(why string) {
		if st.partial == "" {
			st.partial = why
		}
	}
	// bound is the partition's bound, where a template's placeholder stands for a value.
	var bound span
	i = table.to
	switch {
	case s.punct(i, "("):
		i = s.closing(i) + 1
	case s.is(i, "of"):
		if i = s.name(i + 1).to; s.punct(i, "(") {
			i = s.closing(i) + 1
		}
	case s.is(i, "partition", "of"):
		parent := s.name(i + 2)
		st.PartitionOf = parent.name
		if i = parent.to; s.punct(i, "(") {
			i = s.closing(i) + 1
		}
		switch end, ok := s.partitionBound(i); {
		case ok:
			bound = span{i, end}
			i = end
		case s.is(i, "default"):
			i++
		default:
			partial("a partition of whose bound the reader does not read")
		}
	default:
		partial("a create table whose columns the reader does not read")
	}
	for i < len(s.toks) && st.partial == "" {
		switch {
		case s.is(i, "inherits") && s.punct(i+1, "("):
			end := s.closing(i + 1)
			for _, item := range s.items(i+2, end) {
				parent := s.name(item.from)
				if parent.to != item.to {
					partial("an inherits the reader does not read")
				}
				st.Inherits = append(st.Inherits, parent.name)
			}
			i = end + 1
		case s.is(i, "partition", "by") && s.punct(i+3, "("):
			st.Partitioned = true
			i = s.closing(i+3) + 1
		case s.is(i, "using"), s.is(i, "tablespace"):
			i = s.name(i + 1).to
		case s.is(i, "with") && s.punct(i+1, "("):
			i = s.closing(i+1) + 1
		case s.is(i, "without", "oids"):
			i += 2
		case s.is(i, "on", "commit", "drop"):
			i += 3
		case s.is(i, "on", "commit", "preserve", "rows"), s.is(i, "on", "commit", "delete", "rows"):
			i += 4
		default:
			partial("a token of a create table the reader does not place: " + s.words(i, i+1))
		}
	}
	s.emit(st, s.all(), table.span(), bound)
}

// partitionBound reads the bound of a partition after its for values, from i: in (…), from (…)
// to (…) or with (…), and gives where it ends.
func (s *stmt) partitionBound(i int) (int, bool) {
	switch {
	case s.is(i, "for", "values"):
		return s.partitionBound(i + 2)
	case s.is(i, "in") && s.punct(i+1, "("), s.is(i, "with") && s.punct(i+1, "("):
		return s.closing(i+1) + 1, true
	case s.is(i, "from") && s.punct(i+1, "("):
		if to := s.closing(i+1) + 1; s.is(to, "to") && s.punct(to+1, "(") {
			return s.closing(to+1) + 1, true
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
	table := s.name(i)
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
		i = s.closing(i) + 1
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
		i = s.closing(i+1) + 1
	}
	if s.is(i, "tablespace") {
		i = s.name(i + 1).to
	}
	if s.is(i, "where") {
		i = len(s.toks)
	}
	if i != len(s.toks) && st.partial == "" {
		st.partial = "a token of an index build the reader does not place: " + s.words(i, i+1)
	}
	s.emit(st, s.all(), table.span(), index.span())
}

// languageAt is the language name at i, lower case: a word, a quoted name or a string literal.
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

// createFunction reads a create function or procedure whose name is at i: its CreateFunction, and
// then the statements of its body, if its language is plpgsql or sql, as a body's; a body of
// another language, and one the reader does not decode, is DynamicSQL.
func (s *stmt) createFunction(i int) error {
	fn := s.name(i)
	if !fn.ok || !s.punct(fn.to, "(") {
		s.unclassified()
		return nil
	}
	closeArgs := s.closing(fn.to)
	f := CreateFunction{Name: fn.name}
	f.Args, f.copiesType = s.functionArgs(fn.to+1, closeArgs)
	body, parsedBody := -1, false
	for j := closeArgs + 1; j < len(s.toks); j++ {
		switch {
		case s.punct(j, "("):
			j = s.closing(j)
		case s.is(j, "language"):
			f.Language = s.languageAt(j + 1)
			j++
		case s.is(j, "set"):
			f.refusal = cmp.Or(f.refusal, functionSettingRefusal(s.settingAt(j+1)))
			j++
		case s.is(j, "as") && body < 0:
			body = j + 1
			j++
		case s.is(j, "begin", "atomic"):
			end, depth := j+2, 1
			for ; end < len(s.toks); end++ {
				switch s.word(end) {
				case "case":
					depth++
				case "end":
					depth--
				}
				if depth == 0 {
					break
				}
			}
			bodyEnd := len(s.sql)
			if end < len(s.toks) {
				bodyEnd = s.toks[end].start
			}
			f.Body = strings.TrimSpace(s.sql[s.toks[j+1].end:bodyEnd])
			parsedBody = true
			j = end
		case s.is(j, "return"):
			// A RETURN body returns its expression as a select of it does.
			f.Body = "select " + strings.TrimSpace(s.sql[s.toks[j].end:s.toks[len(s.toks)-1].end])
			parsedBody = true
			j = len(s.toks)
		}
	}
	if parsedBody && f.Language == "" {
		f.Language = "sql"
	}
	decoded := false
	if body >= 0 && body < len(s.toks) {
		f.Body, decoded = literalValue(s.sql, s.toks[body])
	}
	s.emit(f, s.all())
	if parsedBody {
		return s.r.body(true, -1, func() error { return s.r.readSQL(f.Body) })
	}
	if body < 0 {
		return nil
	}
	return s.r.body(true, -1, func() error {
		switch {
		case f.Language != "plpgsql" && f.Language != "sql":
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicLanguage})
		case !decoded:
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicEscape})
		case backslashBeforeQuote(f.Body):
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicBackslash})
		case f.Language == "plpgsql":
			return s.r.readPlpgsql(f.Body)
		default:
			return s.r.readSQL(f.Body)
		}
		return nil
	})
}

// functionArgs is CreateFunction.Args of the parameters from up to to, and whether one of those
// parameters copies a column's type (%type).
func (s *stmt) functionArgs(from, to int) (string, bool) {
	modes := map[string]bool{"in": true, "out": true, "inout": true, "variadic": true}
	var args []string
	copies := false
	for _, item := range s.items(from, to) {
		end := item.to
		for i := item.from; i < item.to; i++ {
			if s.punct(i, "(") || s.punct(i, "[") {
				i = s.closing(i)
				continue
			}
			if s.is(i, "default") || s.punct(i, "=") {
				end = i
				break
			}
		}
		i, mode := item.from, ""
		if modes[s.word(i)] && i+1 < end {
			mode = s.word(i)
			i++
		}
		t, next, ok := s.typeAt(i)
		if !ok || next != end {
			i++
			if modes[s.word(i)] && i+1 < end {
				mode = s.word(i)
				i++
			}
			t, _, _ = s.typeAt(i)
		}
		if mode == "out" {
			continue
		}
		args = append(args, t.identity())
		copies = copies || t.pct
	}
	return strings.Join(args, ", "), copies
}

// ArgTypes is each type f's Args writes, as Args writes it but for an array's [], so that an array
// parameter names its element's type, whose array type it is.
func (f CreateFunction) ArgTypes() []string {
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

// pgType is a type name as PostgreSQL's grammar reads it: int reads int4, double precision float8.
type pgType struct {
	parts      []string // a written schema, then the name
	mods       []string
	dimensions int
	pct        bool // %type
}

// identity is the type as CreateFunction.Args writes it: each part of its name as quotedPart writes
// it, its schema where written, but a pg_catalog, and a public before a name no pg_catalog type
// bears, then %type, and [] for an array. An unqualified name reaches pg_catalog's type of its name
// before public's, so public.int4, the row type of a table of public named int4, is a type apart
// from int4.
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

// quotedPart is a decoded name part as PostgreSQL's quote_ident writes it, but that a keyword stays
// bare, since no parser reads an identity, which is only compared: bare where it is a plain
// lower-case identifier, else in double quotes with each " doubled, so no part's bytes read as a
// schema's dot, %type, an array's [], the comma between two types or another part.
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

// name is the type's decoded last name, which may hold any byte a quoted identifier holds.
func (t pgType) name() string { return t.parts[len(t.parts)-1] }

// schema is the schema written before the type's name, pg_catalog for a keyword type, or "".
func (t pgType) schema() string {
	if len(t.parts) == 2 {
		return t.parts[0]
	}
	return ""
}

// catalog says whether the type is pg_catalog's whatever the search_path: a keyword type, which
// typeAt writes pg_catalog-qualified as the grammar does, or one written so.
func (t pgType) catalog() bool { return len(t.parts) == 2 && t.parts[0] == "pg_catalog" }

// typeAt reads the type name at i, and says where it ends.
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
	switch s.word(i) {
	case "double":
		if !s.is(i+1, "precision") {
			return t, i, false
		}
		system("float8", i+2)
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
	case "national", "character", "char", "nchar":
		j := i
		if s.is(j, "national") {
			j++
		}
		j++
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
	default:
		n := s.name(i)
		if !n.ok {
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

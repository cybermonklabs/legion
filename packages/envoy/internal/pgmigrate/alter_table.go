package pgmigrate

import (
	"cmp"
	"slices"
	"strings"
)

func (s *stmt) renamedTo(from nameRef, i int) RelationName {
	if p := s.r.placeholderAt(s.toks, i); p != "" {
		return RelationName{Schema: from.name.Schema, SchemaPlaceholder: from.name.SchemaPlaceholder, Placeholder: p}
	}
	return RelationName{Schema: from.name.Schema, SchemaPlaceholder: from.name.SchemaPlaceholder, Placeholder: from.name.SchemaPlaceholder, Name: s.single(i)}
}

func (s *stmt) movedTo(from nameRef, i int) RelationName {
	if p := s.r.placeholderAt(s.toks, i); p != "" {
		return RelationName{SchemaPlaceholder: p, Name: from.name.Name, Placeholder: p}
	}
	if from.name.Placeholder != "" || from.name.SchemaPlaceholder != "" {
		schema := s.single(i)
		if schema == "public" {
			schema = ""
		}
		return RelationName{Schema: schema, Name: from.name.Name, Placeholder: from.name.Placeholder}
	}
	return nameOfParts([]string{s.single(i), from.name.Name}, "")
}

func (s *stmt) alter() {
	switch {
	case s.is(1, "table"):
		s.alterTable()
	case s.is(1, "index"):
		s.alterIndex()
	case s.is(1, "view"):
		s.alterRelation(2, true, true)
	case s.is(1, "sequence"):
		s.alterRelation(2, false, true)
	case s.is(1, "materialized", "view"):
		s.alterRelation(3, true, false)
	case s.is(1, "foreign", "table"):
		s.alterRelation(3, true, false)
	case s.is(1, "type"):
		s.alterType()
	case s.is(1, "domain"):
		n := s.name(2)
		switch {
		case s.is(n.to, "rename", "to"):
			s.emit(RenameType{From: n.name, To: s.renamedTo(n, n.to+2)}, s.all())
		case s.is(n.to, "set", "schema"):
			s.emit(RenameType{From: n.name, To: s.movedTo(n, n.to+2)}, s.all())
		default:
			movesNoName := slices.ContainsFunc(domainSubcommandsMovingNoName, func(words []string) bool { return s.is(n.to, words...) })
			s.emit(AlterDomain{Domain: n.name, refusal: domainRefusal(s.appliedFunctions(n.to, len(s.toks))), movesNoName: movesNoName}, s.all())
		}
	case s.is(1, "operator", "family"):
		s.functionObject("alter operator family", altersOperatorFamily)
	case s.is(1, "operator") && !s.is(2, "class"):
		s.functionObject("alter operator", altersOperator)
	case s.is(1, "function"), s.is(1, "procedure"), s.is(1, "routine"):
		n := s.name(2)
		next := n.to
		if s.punct(next, "(") {
			next = s.closing(next) + 1
		}
		switch {
		case s.is(next, "rename", "to"):
			s.emit(RenameFunction{Function: n.name, To: s.renamedTo(n, next+2)}, s.all())
		case s.is(next, "set", "schema"):
			s.emit(RenameFunction{Function: n.name, To: s.movedTo(n, next+2)}, s.all())
		case s.is(next, "depends"), s.is(next, "no", "depends"):
			s.unclassified()
		default:
			f := AlterFunction{Function: n.name}
			for j := next; j < len(s.toks); j++ {
				if (s.is(j, "set") || s.is(j, "reset")) && !s.is(j, "reset", "all") {
					f.refusal = cmp.Or(f.refusal, functionSettingRefusal(s.settingAt(j+1)))
				}
			}
			s.emit(f, s.all())
		}
	case s.is(1, "schema"):
		if s.is(3, "rename", "to") {
			s.emit(RenameSchema{Schema: s.single(2), To: s.single(5)}, s.all())
			return
		}
		s.noTable()
	case s.is(1, "trigger"):
		s.onTable(TableRename, 2)
	case s.is(1, "policy"):
		s.onTable(TablePolicy, 2)
	case s.is(1, "user", "mapping"), s.is(1, "system"):
		s.unclassified()
	case s.is(1, "role"), s.is(1, "user"), s.is(1, "group"):
		s.alterRole()
	case s.is(1, "database"):
		s.alterDatabase()
	case s.is(1, "extension"), s.is(1, "default", "privileges"):
		s.noTable()
	case s.word(1) != "" && (s.find(2, "rename", "to") >= 0 || s.find(2, "owner", "to") >= 0):
		s.noTable()
	default:
		s.unclassified()
	}
}

func (s *stmt) alterRelation(i int, columns, classified bool) {
	if s.is(i, "if", "exists") {
		i += 2
	}
	n := s.name(i)
	switch {
	case !n.ok:
		s.unclassified()
	case s.is(n.to, "rename", "to"):
		s.emit(RenameRelation{Relation: n.name, To: s.renamedTo(n, n.to+2)}, s.all())
	case s.is(n.to, "set", "schema"):
		s.emit(RenameRelation{Relation: n.name, To: s.movedTo(n, n.to+2)}, s.all())
	case columns && s.is(n.to, "rename"):
		s.renameColumn(n, n.to+1)
	case classified:
		s.emit(NoTable{Head: s.head(), refusal: relationRefusal("alters", n.name, false)}, s.all())
	default:
		s.unclassified()
	}
}

func (s *stmt) renameColumn(table nameRef, i int) {
	if s.is(i, "column") {
		i++
	}
	s.emit(RenameColumn{Table: table.name, From: s.single(i), To: s.single(i + 2)}, s.all())
}

func (s *stmt) alterTable() {
	i := 2
	if s.is(i, "all", "in") {
		s.unclassified()
		return
	}
	if s.is(i, "if", "exists") {
		i += 2
	}
	if s.is(i, "only") {
		i++
	}
	table := s.name(i)
	if !table.ok {
		s.unclassified()
		return
	}
	next := table.to
	if s.punct(next, "*") {
		next++
	}
	switch {
	case s.is(next, "rename", "to"):
		s.emit(RenameRelation{Relation: table.name, To: s.renamedTo(table, next+2)}, s.all())
	case s.is(next, "rename", "constraint"):
		s.emit(TableStatement{Kind: TableRename, Table: table.name}, s.all())
	case s.is(next, "rename"):
		s.renameColumn(table, next+1)
	case s.is(next, "set", "schema"):
		s.emit(RenameRelation{Relation: table.name, To: s.movedTo(table, next+2)}, s.all())
	default:
		for _, item := range s.items(next, len(s.toks)) {
			s.subcommand(table, item.from, item.to)
		}
	}
}

func (s *stmt) subcommand(table nameRef, a, b int) {
	scope := []span{table.span(), {a, b}}
	t := table.name
	unclassified := func() { s.emit(UnclassifiedAlter{Table: t, Words: s.words(a, b)}, scope, table.span()) }
	var index RelationName
	var references []RelationName
	withIndex := func(n RelationName) { index = n }
	withReference := func(n RelationName) { references = append(references, n) }
	var changesOwner bool
	safe := func(form, column string, end int) {
		if !slices.Contains(noBuildSubcommands, form) {
			unclassified()
			return
		}
		s.emit(TableStatement{Kind: TableSafeAlter, Table: t, Column: column, Index: index, ChangesOwner: changesOwner, References: references, partial: s.unplaced(end, b, form)}, scope)
	}
	switch s.word(a) {
	case "add":
		i := a + 1
		if !s.is(i, "column") && (s.is(i, "constraint") || s.is(i, "check") || s.is(i, "unique") || s.is(i, "primary") ||
			s.is(i, "foreign") || s.is(i, "exclude") && (s.punct(i+1, "(") || s.is(i+1, "using"))) {
			s.addConstraint(table, a, b, safe, withIndex, withReference, unclassified)
			return
		}
		if s.is(i, "column") {
			i++
		}
		if s.is(i, "if", "not", "exists") {
			i += 3
		}
		column, refs, partial, ok := s.columnDefinition(i, b)
		if !ok {
			s.unclassified()
			return
		}
		s.emit(AddColumn{Table: t, Column: column, References: refs, partial: partial}, scope, table.span())
	case "drop":
		if s.is(a+1, "constraint") {
			i := a + 2
			if s.is(i, "if", "exists") {
				i += 2
			}
			s.emit(DropConstraint{Table: t, Name: s.single(i)}, scope)
			return
		}
		i := a + 1
		if s.is(i, "column") {
			i++
		}
		if s.is(i, "if", "exists") {
			i += 2
		}
		end := i + 1
		if s.is(end, "restrict") || s.is(end, "cascade") {
			end++
		}
		s.emit(TableStatement{Kind: TableSafeAlter, Table: t, Column: s.single(i), DropsColumn: true, partial: s.unplaced(end, b, "drop column")}, scope)
	case "alter":
		s.alterColumn(table, a, b, safe, unclassified)
	case "validate":
		if s.is(a+1, "constraint") {
			safe("validate constraint", "", a+3)
			return
		}
		unclassified()
	case "set":
		switch {
		case s.punct(a+1, "("):
			safe("set (...)", "", s.closing(a+1)+1)
		case s.is(a+1, "logged"), s.is(a+1, "unlogged"):
			s.emit(TableRewrite{Table: t, Kind: RewriteSetLogged}, scope, table.span())
		case s.is(a+1, "access", "method"):
			s.emit(TableRewrite{Table: t, Kind: RewriteSetAccessMethod}, scope, table.span())
		default:
			unclassified()
		}
	case "reset":
		if s.punct(a+1, "(") {
			safe("reset (...)", "", s.closing(a+1)+1)
			return
		}
		unclassified()
	case "enable", "disable":
		form, j := s.word(a), a+1
		if form == "enable" && (s.is(j, "always") || s.is(j, "replica")) {
			form += " " + s.word(j)
			j++
		}
		switch {
		case s.is(j, "trigger"), s.is(j, "rule"):
			safe(form+" "+s.word(j), "", j+2)
		case j == a+1 && s.is(j, "row", "level", "security"):
			safe(form+" row level security", "", j+3)
		default:
			unclassified()
		}
	case "force", "no", "owner", "replica":
		switch {
		case s.is(a, "force", "row", "level", "security"):
			safe("force row level security", "", a+4)
		case s.is(a, "no", "force", "row", "level", "security"):
			safe("no force row level security", "", a+5)
		case s.is(a, "owner", "to"):
			changesOwner = true
			safe("owner to", "", a+3)
		case s.is(a, "replica", "identity", "using", "index"):
			withIndex(s.name(a + 4).name)
			safe("replica identity", "", a+5)
		case s.is(a, "replica", "identity"):
			safe("replica identity", "", a+3)
		default:
			unclassified()
		}
	case "detach":
		if partition := s.name(a + 2); s.is(a+1, "partition") && partition.ok {
			end := partition.to
			if s.is(end, "concurrently") || s.is(end, "finalize") {
				end++
			}
			s.emit(TableStatement{Kind: TableSafeAlter, Table: t, Detached: partition.name, partial: s.unplaced(end, b, "detach partition")}, scope)
			return
		}
		unclassified()
	case "attach":
		if s.is(a+1, "partition") {
			partition := s.relationObject(a + 2)
			if !partition.ok || partition.to > b {
				s.unclassified()
				return
			}
			st := AttachPartition{Table: t, Partition: partition.name}
			end, ok := s.partitionBound(partition.to)
			if s.is(partition.to, "default") {
				end, ok = partition.to+1, true
			}
			if !ok {
				end = partition.to
			}
			st.partial = s.unplaced(end, b, "attach partition")
			s.emit(st, scope, table.span(), span{partition.to, end})
			return
		}
		unclassified()
	case "inherit":
		if parent := s.name(a + 1); parent.ok {
			s.emit(UnclassifiedAlter{Table: t, Words: s.words(a, b), Inherits: parent.name}, scope, table.span())
			return
		}
		unclassified()
	default:
		unclassified()
	}
}

func (s *stmt) unplaced(end, b int, form string) string {
	if end >= b {
		return ""
	}
	return "a token of " + form + " the reader does not place: " + s.words(end, end+1)
}

func (s *stmt) addConstraint(table nameRef, a, b int, safe func(form, column string, end int), withIndex func(RelationName), withReference func(RelationName), unclassified func()) {
	scope := []span{table.span(), {a, b}}
	i, name := a+1, ""
	if s.is(i, "constraint") {
		name = s.single(i + 1)
		i += 2
	}
	switch placeholder := s.r.placeholderAt(s.toks, i); {
	case placeholder != "" && name != "":
		named := cmp.Or(s.r.placeholderAt(s.toks, i-1), name)
		s.emit(PlaceholderConstraint{Table: table.name, Name: named, Placeholder: placeholder}, scope, table.span(), span{i - 1, i + 1})
	case s.is(i, "check") && s.punct(i+1, "("):
		i = s.closing(i+1) + 1
		if s.is(i, "no", "inherit") {
			i += 2
		}
		safe("add check", "", s.constraintAttributes(i))
	case s.is(i, "foreign", "key") && s.punct(i+2, "("):
		i = s.closing(i+2) + 1
		if !s.clause(i, "references") {
			s.unclassified()
			return
		}
		ref, end, ok := s.references(i, b)
		if !ok {
			s.unclassified()
			return
		}
		withReference(ref)
		safe("add foreign key", "", s.constraintAttributes(end))
	case s.is(i, "unique"), s.is(i, "primary", "key"):
		form, kind, j := "add unique using index", ConstraintUnique, i+1
		if s.is(i, "primary") {
			form, kind, j = "add primary key using index", ConstraintPrimaryKey, i+2
		}
		if s.is(j, "nulls", "not", "distinct") {
			j += 3
		} else if s.is(j, "nulls", "distinct") {
			j += 2
		}
		if s.is(j, "using", "index") {
			used := s.name(j + 2)
			withIndex(used.name)
			safe(form, "", s.constraintAttributes(used.to))
			return
		}
		s.emit(AddIndexConstraint{Table: table.name, Kind: kind, Name: name}, scope, table.span())
	case s.is(i, "exclude"):
		s.emit(AddIndexConstraint{Table: table.name, Kind: ConstraintExclusion, Name: name}, scope, table.span())
	default:
		unclassified()
	}
}

func (s *stmt) references(i, b int) (RelationName, int, bool) {
	n := s.relationObject(i + 1)
	if !n.ok || n.to > b {
		return RelationName{}, i, false
	}
	if i = n.to; s.punct(i, "(") {
		i = s.closing(i) + 1
	}
	if s.clause(i, "match") {
		i += 2
	}
	for s.clause(i, "on", "delete") || s.clause(i, "on", "update") {
		switch i += 2; {
		case s.clause(i, "no", "action"):
			i += 2
		case s.clause(i, "restrict"), s.clause(i, "cascade"):
			i++
		case s.clause(i, "set", "null"), s.clause(i, "set", "default"):
			if i += 2; s.punct(i, "(") {
				i = s.closing(i) + 1
			}
		default:
			return RelationName{}, i, false
		}
	}
	return n.name, i, i <= b
}

func (s *stmt) constraintAttributes(i int) int {
	for {
		switch {
		case s.is(i, "deferrable"), s.is(i, "enforced"):
			i++
		case s.is(i, "not", "deferrable"), s.is(i, "not", "enforced"), s.is(i, "not", "valid"),
			s.is(i, "initially", "deferred"), s.is(i, "initially", "immediate"):
			i += 2
		default:
			return i
		}
	}
}

func (s *stmt) alterColumn(table nameRef, a, b int, safe func(form, column string, end int), unclassified func()) {
	scope := []span{table.span(), {a, b}}
	if s.is(a+1, "constraint") {
		unclassified()
		return
	}
	i := a + 1
	if s.is(i, "column") {
		i++
	}
	column := s.single(i)
	i++
	switch {
	case s.is(i, "type"), s.is(i, "set", "data", "type"):
		if s.is(i, "set") {
			i += 2
		}
		typ, next, ok := s.typeAt(i + 1)
		if !ok {
			unclassified()
			return
		}
		st := AlterColumnType{Table: table.name, Column: column, Type: typ.name(), TypeSchema: typ.schema(),
			TypeArrayDimensions: typ.dimensions, TypeModifiers: typ.mods}
		if s.is(next, "collate") {
			collation := s.name(next + 1)
			if collation.ok {
				st.Collate = collation.parts[len(collation.parts)-1]
				next = collation.to
			}
		}
		if st.Using = s.is(next, "using"); st.Using {
			next = b
		}
		st.partial = s.unplaced(next, b, "alter column … type")
		s.emit(st, scope, table.span())
	case s.is(i, "set", "default"):
		safe("alter column set default", column, b)
	case s.is(i, "drop", "default"), s.is(i, "set", "not", "null"), s.is(i, "drop", "not", "null"):
		form := "alter column " + s.word(i) + " not null"
		end := i + 3
		if s.is(i+1, "default") {
			form, end = "alter column drop default", i+2
		}
		safe(form, column, end)
	case s.is(i, "set", "statistics"), s.is(i, "set", "storage"), s.is(i, "set", "compression"):
		end := i + 3
		if s.punct(i+2, "-") {
			end++
		}
		safe("alter column set "+s.word(i+1), column, end)
	case s.is(i, "drop", "identity"), s.is(i, "drop", "expression"):
		end := i + 2
		if s.is(end, "if", "exists") {
			end += 2
		}
		safe("alter column drop "+s.word(i+1), column, end)
	case s.is(i, "add", "generated"):
		end := i + 2
		if s.is(end, "always") {
			end++
		} else if s.is(end, "by", "default") {
			end += 2
		}
		if s.is(end, "as", "identity") {
			if end += 2; s.punct(end, "(") {
				end = s.closing(end) + 1
			}
		}
		safe("alter column add generated as identity", column, end)
	case s.is(i, "set", "expression"):
		s.emit(TableRewrite{Table: table.name, Kind: RewriteSetExpression}, scope, table.span())
	case s.is(i, "set", "generated"), s.is(i, "restart"):
		form, end := "alter column set generated", i
		if s.is(i, "restart") {
			form = "alter column restart"
		}
		for end < b {
			switch {
			case s.is(end, "set", "generated", "always"):
				end += 3
			case s.is(end, "set", "generated", "by", "default"):
				end += 4
			case s.is(end, "restart", "with") && end+2 < b && s.toks[end+2].kind == sqlNumber:
				end += 3
			case s.is(end, "restart") && end+1 < b && s.toks[end+1].kind == sqlNumber:
				end += 2
			case s.is(end, "restart"):
				end++
			case s.is(end, "set"):
				unclassified()
				return
			default:
				safe(form, column, end)
				return
			}
		}
		safe(form, column, end)
	default:
		unclassified()
	}
}

func (s *stmt) columnReferences(i, b int) ([]RelationName, bool) {
	var refs []RelationName
	if s.clause(i, "storage") {
		if i+1 >= b || s.single(i+1) == "" {
			return nil, false
		}
		i += 2
	}
	if s.clause(i, "compression") {
		if i+1 >= b || s.single(i+1) == "" {
			return nil, false
		}
		i += 2
	}
	if s.clause(i, "options") && s.punct(i+1, "(") {
		i = s.closing(i+1) + 1
		if i > b {
			return nil, false
		}
	}
	for i < b {
		if end, nested, complete := s.expressionScope(i, b); nested {
			if !complete {
				return nil, false
			}
			i = end
			continue
		}
		switch {
		case s.clause(i, "constraint"):
			if i+1 >= b || s.single(i+1) == "" {
				return nil, false
			}
			i += 2
		case s.clause(i, "collate"), s.clause(i, "using", "index", "tablespace"):
			at := i + 1
			if s.clause(i, "using") {
				at += 2
			}
			n := s.name(at)
			if !n.ok || n.to > b || s.punct(n.to, ".") {
				return nil, false
			}
			i = n.to
		case s.clause(i, "references"):
			ref, end, ok := s.references(i, b)
			if !ok {
				return nil, false
			}
			refs = append(refs, ref)
			i = end
		default:
			i++
		}
	}
	return refs, true
}

func (s *stmt) columnDefinition(i, b int) (AddedColumn, []RelationName, string, bool) {
	var refs []RelationName
	column := AddedColumn{Name: s.single(i)}
	typ, next, ok := s.typeAt(i + 1)
	if column.Name == "" || !ok || next > b {
		return column, refs, "", false
	}
	column.Type, column.TypeSchema, column.Catalog = typ.name(), typ.schema(), typ.catalog()
	column.TypeArrayDimensions, column.TypeModifiers = typ.dimensions, typ.mods
	refs, ok = s.columnReferences(next, b)
	if !ok {
		return column, refs, "", false
	}
	i = next
	if s.is(i, "storage") {
		i += 2
	}
	if s.is(i, "compression") {
		i += 2
	}
	if s.is(i, "options") && s.punct(i+1, "(") {
		i = s.closing(i+1) + 1
	}
	for i < b {
		if s.is(i, "constraint") {
			i += 2
		}
		switch {
		case s.is(i, "not", "null"), s.is(i, "null"):
			if s.is(i, "not") {
				i++
			}
			if i++; s.is(i, "no", "inherit") {
				i += 2
			}
		case s.is(i, "check") && s.punct(i+1, "("):
			if i = s.closing(i+1) + 1; s.is(i, "no", "inherit") {
				i += 2
			}
		case s.is(i, "default"):
			end, ok := s.bExpr(i+1, b)
			if !ok {
				return column, refs, "a default the reader does not read whole", true
			}
			column.DefaultCalls = append(column.DefaultCalls, s.defaultCalls(i+1, end)...)
			i = end
		case s.is(i, "generated", "always", "as"), s.is(i, "generated", "by", "default", "as"):
			if i += 3; s.is(i-1, "default") {
				i++
			}
			switch {
			case s.is(i, "identity"):
				column.Identity = true
				if i++; s.punct(i, "(") {
					i = s.closing(i) + 1
				}
			case s.punct(i, "("):
				i = s.closing(i) + 1
				switch {
				case s.is(i, "stored"):
					column.StoredGenerated = true
					i++
				case s.is(i, "virtual"):
					i++
				}
			default:
				return column, refs, s.unplaced(i, b, "a generated column"), true
			}
		case s.is(i, "unique"), s.is(i, "primary", "key"):
			if s.is(i, "unique") {
				column.Unique = true
				i++
			} else {
				column.PrimaryKey = true
				i += 2
			}
			if s.is(i, "nulls", "not", "distinct") {
				i += 3
			} else if s.is(i, "nulls", "distinct") {
				i += 2
			}
			if s.is(i, "with") && s.punct(i+1, "(") {
				i = s.closing(i+1) + 1
			}
			if s.is(i, "using", "index", "tablespace") {
				i = s.name(i + 3).to
			}
		case s.is(i, "references"):
			_, end, ok := s.references(i, b)
			if !ok {
				return column, refs, "", false
			}
			i = end
		case s.is(i, "collate"):
			i = s.name(i + 1).to
		default:
			if end := s.constraintAttributes(i); end > i {
				i = end
				continue
			}
			return column, refs, s.unplaced(i, b, "a column's definition"), true
		}
	}
	return column, refs, "", true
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
	bounded := *s
	bounded.toks = s.toks[:b]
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
	case routineLiteral(s.toks[i].kind):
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
		if typ, next, ok := s.typeAt(i); ok && next < b && routineLiteral(s.toks[next].kind) && typ.dimensions == 0 {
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
			if t, end, ok := s.typeAt(i); ok && t.dimensions == 0 && end < to && (s.toks[end].kind == sqlString || s.toks[end].kind == sqlDollarString || s.toks[end].kind == sqlUnicodeEscape) {
				i = castTo(i) - 1
			}
		}
	}
	return applied
}

func catalogOperator(symbol string) bool { return symbol == "!=" || catalogOperatorNames[symbol] }

func (s *stmt) alterIndex() {
	i := 2
	if s.is(i, "all", "in") {
		s.unclassified()
		return
	}
	if s.is(i, "if", "exists") {
		i += 2
	}
	index := s.name(i)
	switch {
	case !index.ok:
		s.unclassified()
	case s.is(index.to, "rename", "to"):
		s.emit(RenameRelation{Relation: index.name, To: s.renamedTo(index, index.to+2)}, s.all())
	case s.is(index.to, "set", "schema"):
		s.emit(RenameRelation{Relation: index.name, To: s.movedTo(index, index.to+2)}, s.all())
	case s.is(index.to, "depends"), s.is(index.to, "no", "depends"):
		s.unclassified()
	default:
		items := s.items(index.to, len(s.toks))
		setOnly := len(items) != 0
		for _, item := range items {
			if !(s.is(item.from, "set") || s.is(item.from, "reset")) || !s.punct(item.from+1, "(") {
				setOnly = false
			}
		}
		if !setOnly {
			s.emit(AlterIndexOther{Index: index.name}, s.all(), index.span())
			return
		}
		s.emit(TableStatement{Kind: TableAlterIndexSet, Table: index.name}, s.all())
	}
}

func (s *stmt) alterType() {
	n := s.name(2)
	switch {
	case !n.ok:
		s.unclassified()
	case s.is(n.to, "rename", "to"):
		s.emit(RenameType{From: n.name, To: s.renamedTo(n, n.to+2)}, s.all())
	case s.is(n.to, "set", "schema"):
		s.emit(RenameType{From: n.name, To: s.movedTo(n, n.to+2)}, s.all())
	case s.is(n.to, "rename", "attribute"):
		s.emit(AlterTypeAttribute{Type: n.name}, s.all())
	case s.is(n.to, "owner", "to"), s.is(n.to, "add", "value"), s.is(n.to, "rename", "value"):
		s.noTable()
	default:
		for _, item := range s.items(n.to, len(s.toks)) {
			if s.is(item.from+1, "attribute") && (s.is(item.from, "add") || s.is(item.from, "drop") || s.is(item.from, "alter")) {
				s.emit(AlterTypeAttribute{Type: n.name}, s.all())
				return
			}
		}
		s.unclassified()
	}
}

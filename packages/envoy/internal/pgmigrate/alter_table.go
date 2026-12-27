package pgmigrate

import (
	"cmp"
	"slices"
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
	return nameOfParts([]string{s.single(i), from.name.Name}, nil)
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
			if s.is(n.to, "set", "default") {
				s.admitWholeExpression(n.to+2, len(s.toks))
			} else {
				s.admitDefinitionValues(n.to, len(s.toks))
			}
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
		case s.is(next, "set", "schema") && !s.literalOrigin(next+2) && (next+2 >= len(s.toks) || !isStringLiteral(s.toks[next+2].kind)):
			s.emit(RenameFunction{Function: n.name, To: s.movedTo(n, next+2)}, s.all())
		case s.is(next, "depends"), s.is(next, "no", "depends"):
			s.unclassified()
		default:
			f := AlterFunction{Function: n.name}
			for j := next; j < len(s.toks); j++ {
				if !s.is(j, "set") && !s.is(j, "reset") {
					continue
				}
				option := s.setReset(j, true)
				if option.complete && option.setting == "search_path" && s.is(j, "set", "schema") && !s.literalOrigin(j+2) {
					_, option.complete = literalValue(s.sql, s.toks[j+2])
				}
				setting := option.setting
				if !option.complete {
					setting = eitherSetting
				}
				if !option.all {
					f.refusal = cmp.Or(f.refusal, functionSettingRefusal(setting))
				}
				j = max(j, option.end-1)
			}
			s.emit(f, s.all())
		}
	case s.is(1, "schema"):
		if s.is(3, "rename", "to") {
			s.emit(RenameSchema{Schema: s.single(2), To: s.single(5)}, s.all())
			return
		}
		if s.r.template {
			s.admitName(2, 3)
			if s.is(3, "owner", "to") {
				s.admitName(5, 6)
			}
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
	case s.is(1, "extension"):
		s.extension(2)
	case s.is(1, "default", "privileges"):
		s.defaultPrivileges()
	case s.word(1) != "" && (s.find(2, "rename", "to") >= 0 || s.find(2, "owner", "to") >= 0):
		s.ownedObject()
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
	s.admitName(n.from, n.to)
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
		if s.is(n.to, "owner", "to") {
			s.admitName(n.to+2, n.to+3)
		}
		if s.is(1, "sequence") {
			s.sequenceOptions(n.to, len(s.toks))
		}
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

func (s *stmt) storageOptions(open, end int) {
	if !s.r.template {
		return
	}
	for _, item := range s.items(open+1, end) {
		n := s.name(item.from)
		if !n.ok {
			continue
		}
		s.admitName(n.from, n.to)
		if s.punct(n.to, "=") {
			s.admitExpression(n.to+1, item.to)
		}
	}
}

func (s *stmt) admitDefinitionValues(i, b int) {
	for i < b {
		switch {
		case s.clause(i, "default") && !s.is(i-1, "set") && !s.is(i-1, "by"):
			mark := len(s.r.claims)
			if end, ok := s.bExpr(i+1, b); ok {
				s.admitExpression(i+1, end)
				i = end
				continue
			}
			s.unclaim(mark)
			i++
		case s.punct(i+1, "(") && (s.clause(i, "check") || s.clause(i, "as") || s.clause(i, "where")):
			end := s.closing(i + 1)
			s.admitExpression(i+2, end)
			i = end + 1
		case s.clause(i, "identity") && s.punct(i+1, "("):
			end := s.closing(i + 1)
			s.sequenceOptions(i+2, end)
			i = end + 1
		case s.clause(i, "with") && s.punct(i+1, "("):
			s.storageOptions(i+1, s.closing(i+1))
			i = s.closing(i+1) + 1
		case s.clause(i, "exclude"):
			if i++; s.is(i, "using") {
				i += 2
			}
			if s.punct(i, "(") {
				s.indexElements(i+1, s.closing(i))
				i = s.closing(i) + 1
			}
		case s.punct(i, "("), s.punct(i, "["):
			i = s.closing(i) + 1
		default:
			i++
		}
	}
}

func (s *stmt) sequenceOptions(i, to int) {
	if !s.r.template {
		return
	}
	for i < to {
		switch {
		case s.is(i, "as"):
			_, next, ok := s.bounded(to).typeAt(i + 1)
			if !ok {
				return
			}
			s.admitName(i+1, next)
			i = next
		case s.is(i, "owned", "by"):
			n := s.name(i + 2)
			s.admitName(n.from, n.to)
			i = max(n.to, i+3)
		case s.is(i, "increment"), s.is(i, "minvalue"), s.is(i, "maxvalue"), s.is(i, "start"), s.is(i, "restart"), s.is(i, "cache"):
			if i++; s.is(i, "by") || s.is(i, "with") {
				i++
			}
			if s.punct(i, "-") || s.punct(i, "+") {
				i++
			}
			s.admitValue(i)
			i++
		default:
			i++
		}
	}
}

func (s *stmt) extension(i int) {
	if s.r.template {
		if s.is(i, "if", "not", "exists") {
			i += 3
		}
		n := s.name(i)
		s.admitName(n.from, n.to)
		for k := n.to; k < len(s.toks); k++ {
			switch {
			case s.is(k, "schema"):
				s.admitName(k+1, k+2)
			case s.is(k, "version"), s.is(k, "update", "to"):
				if s.is(k, "update") {
					k++
				}
				s.admitName(k+1, k+2)
				s.admitValue(k + 1)
			}
		}
	}
	s.noTable()
}

func (s *stmt) defaultPrivileges() {
	if s.r.template {
		i := 3
		for {
			if s.is(i, "for", "role") || s.is(i, "for", "user") {
				i = s.roleList(i + 2)
			} else if s.is(i, "in", "schema") {
				names := s.names(i + 2)
				if len(names) == 0 {
					break
				}
				i = names[len(names)-1].to
			} else {
				break
			}
		}
		s.privileges(i)
	}
	s.noTable()
}

func (s *stmt) ownedObject() {
	if !s.r.template {
		return
	}
	k := s.find(2, "owner", "to")
	if k < 0 {
		k = s.find(2, "rename", "to")
	}
	n := s.name(1 + s.objectKind(1))
	end := n.to
	if s.punct(end, "(") {
		end = s.closing(end) + 1
	}
	if n.ok && end == k {
		s.admitName(n.from, n.to)
		if end > n.to {
			s.argumentTypes(n.to+1, end-1)
		}
	}
	s.admitName(k+2, k+3)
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
	s.admitName(table.from, table.to)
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
		s.admitName(next+2, next+3)
		s.admitName(next+4, next+5)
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
		s.admitName(i, end)
		if s.is(end, "restrict") || s.is(end, "cascade") {
			end++
		}
		s.emit(TableStatement{Kind: TableSafeAlter, Table: t, Column: s.single(i), DropsColumn: true, partial: s.unplaced(end, b, "drop column")}, scope)
	case "alter":
		s.alterColumn(table, a, b, safe, unclassified)
	case "validate":
		if s.is(a+1, "constraint") {
			s.admitName(a+2, a+3)
			safe("validate constraint", "", a+3)
			return
		}
		unclassified()
	case "set":
		switch {
		case s.punct(a+1, "("):
			s.storageOptions(a+1, s.closing(a+1))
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
			s.storageOptions(a+1, s.closing(a+1))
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
			s.admitName(j+1, j+2)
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
			s.admitName(a+2, a+3)
			safe("owner to", "", a+3)
		case s.is(a, "replica", "identity", "using", "index"):
			n := s.name(a + 4)
			s.admitName(n.from, n.to)
			withIndex(n.name)
			safe("replica identity", "", a+5)
		case s.is(a, "replica", "identity"):
			safe("replica identity", "", a+3)
		default:
			unclassified()
		}
	case "detach":
		if partition := s.name(a + 2); s.is(a+1, "partition") && partition.ok {
			s.admitName(partition.from, partition.to)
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
		s.admitName(i+1, i+2)
		i += 2
	}
	switch placeholder := s.r.placeholderAt(s.toks, i); {
	case placeholder != "" && name != "":
		named := cmp.Or(s.r.placeholderAt(s.toks, i-1), name)
		s.account(i-1, i+1)
		s.emit(PlaceholderConstraint{Table: table.name, Name: named, Placeholder: placeholder}, scope, table.span(), span{i - 1, i + 1})
	case s.is(i, "check") && s.punct(i+1, "("):
		end := s.closing(i + 1)
		s.admitExpression(i+2, end)
		i = end + 1
		if s.is(i, "no", "inherit") {
			i += 2
		}
		safe("add check", "", s.constraintAttributes(i))
	case s.is(i, "foreign", "key") && s.punct(i+2, "("):
		s.admitNames(i+3, s.closing(i+2))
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
			s.admitName(used.from, used.to)
			withIndex(used.name)
			safe(form, "", s.constraintAttributes(used.to))
			return
		}
		s.admitDefinitionValues(j, b)
		s.emit(AddIndexConstraint{Table: table.name, Kind: kind, Name: name}, scope, table.span())
	case s.is(i, "exclude"):
		s.admitDefinitionValues(i, b)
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
		s.admitNames(i+1, s.closing(i))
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
	s.admitName(i, i+1)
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
			s.admitWholeExpression(next+1, b)
			next = b
		}
		st.partial = s.unplaced(next, b, "alter column … type")
		s.emit(st, scope, table.span())
	case s.is(i, "set", "default"):
		s.admitWholeExpression(i+2, b)
		safe("alter column set default", column, b)
	case s.is(i, "drop", "default"), s.is(i, "set", "not", "null"), s.is(i, "drop", "not", "null"):
		form := "alter column " + s.word(i) + " not null"
		end := i + 3
		if s.is(i+1, "default") {
			form, end = "alter column drop default", i+2
		}
		safe(form, column, end)
	case s.is(i, "set", "statistics"), s.is(i, "set", "storage"), s.is(i, "set", "compression"):
		s.admitValue(i + 2)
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
				s.sequenceOptions(end+1, s.closing(end))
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
				s.admitValue(end + 2)
				end += 3
			case s.is(end, "restart") && end+1 < b && s.toks[end+1].kind == sqlNumber:
				s.admitValue(end + 1)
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
	mark := len(s.r.claims)
	s.admitDefinitionValues(next, b)
	partial := func(why string) (AddedColumn, []RelationName, string, bool) {
		if why != "" {
			s.unclaim(mark)
		}
		return column, refs, why, true
	}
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
				return partial("a default the reader does not read whole")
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
				return partial(s.unplaced(i, b, "a generated column"))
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
			return partial(s.unplaced(i, b, "a column's definition"))
		}
	}
	return column, refs, "", true
}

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
	s.admitName(index.from, index.to)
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
			} else {
				s.storageOptions(item.from+1, s.closing(item.from+1))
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
		if s.r.template {
			s.admitName(n.from, n.to)
			switch k := n.to + 2; {
			case s.is(n.to, "owner", "to"):
				s.admitName(k, k+1)
			case s.is(n.to, "rename", "value"):
				s.admitValue(k)
				if s.is(k+1, "to") {
					s.admitValue(k + 2)
				}
			default:
				if s.is(k, "if", "not", "exists") {
					k += 3
				}
				s.admitValue(k)
				if s.is(k+1, "before") || s.is(k+1, "after") {
					s.admitValue(k + 2)
				}
			}
		}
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

package pgmigrate

import (
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type columnIdentity struct {
	relation string
	number   int32
}

type expressionColumn struct {
	name           string
	attribute      columnIdentity
	typeID         uint32
	defaultExpr    *pg_query.Node
	defaultUnknown bool
	generated      bool
	source         columnIdentity
}

type expressionRelation struct {
	columns []expressionColumn
	source  string
}

type expressionCatalog struct {
	types      map[uint32]expressionType
	named      map[string]uint32
	parameters map[int32]uint32
	operators  map[*pg_query.A_Expr]uint32
	candidates map[expressionOperatorKey][]expressionOperator
	executed   map[string]bool
	functions  map[string][]lockFunction
	calls      map[*pg_query.FuncCall]uint32
	casts      map[expressionCastKey][]expressionCast
	outputs    map[*pg_query.Node][]expressionColumn
	compatible map[expressionCastKey]bool
}

type expressionType struct {
	category                 string
	preferred                bool
	base, element, array     uint32
	input, output, subscript string
}

func newExpressionScope(w *relationWalk, entry *StatementLock, bound *EffectiveLockTimeout) *expressionScope {
	s := &expressionScope{
		walk: w, entry: entry, bound: bound, types: map[*pg_query.Node]uint32{},
		bindings: map[string]expressionRelation{}, ctes: map[string][]expressionColumn{},
		catalog: &expressionCatalog{
			types: map[uint32]expressionType{}, named: map[string]uint32{},
			parameters: map[int32]uint32{}, operators: map[*pg_query.A_Expr]uint32{},
			candidates: map[expressionOperatorKey][]expressionOperator{}, executed: map[string]bool{},
			outputs:   map[*pg_query.Node][]expressionColumn{},
			functions: map[string][]lockFunction{}, calls: map[*pg_query.FuncCall]uint32{},
			casts: map[expressionCastKey][]expressionCast{}, compatible: map[expressionCastKey]bool{},
		},
	}
	for number, typeID := range w.expressionParameters {
		s.catalog.parameters[number] = typeID
	}
	return s
}

func (s *expressionScope) child() *expressionScope {
	return &expressionScope{
		walk: s.walk, parent: s, entry: s.entry, bound: s.bound, catalog: s.catalog,
		types: map[*pg_query.Node]uint32{}, bindings: map[string]expressionRelation{}, ctes: map[string][]expressionColumn{},
	}
}

func (s *expressionScope) relationColumns(name string) ([]expressionColumn, error) {
	return s.walk.relationColumns(name)
}

func (s *expressionScope) typeInfo(oid uint32) (expressionType, error) {
	if oid == 0 {
		return expressionType{}, nil
	}
	if info, ok := s.catalog.types[oid]; ok {
		return info, nil
	}
	if s.walk.q == nil {
		return expressionType{}, nil
	}
	var info expressionType
	err := s.walk.q.QueryRow(s.walk.ctx, `select t.typcategory::pg_catalog.text,t.typispreferred,t.typbasetype,t.typelem,t.typarray,
		case when i.pronamespace OPERATOR(pg_catalog.=) 'pg_catalog'::pg_catalog.regnamespace::pg_catalog.oid and l.lanname OPERATOR(pg_catalog.=) 'internal' then '0' else t.typinput::pg_catalog.oid::pg_catalog.text end,
		case when o.pronamespace OPERATOR(pg_catalog.=) 'pg_catalog'::pg_catalog.regnamespace::pg_catalog.oid and ol.lanname OPERATOR(pg_catalog.=) 'internal' then '0' else t.typoutput::pg_catalog.oid::pg_catalog.text end,
		case when h.pronamespace OPERATOR(pg_catalog.=) 'pg_catalog'::pg_catalog.regnamespace::pg_catalog.oid and hl.lanname OPERATOR(pg_catalog.=) 'internal' then '0' else t.typsubscript::pg_catalog.oid::pg_catalog.text end
		from pg_catalog.pg_type t left join pg_catalog.pg_proc i on i.oid OPERATOR(pg_catalog.=) t.typinput left join pg_catalog.pg_language l on l.oid OPERATOR(pg_catalog.=) i.prolang
		left join pg_catalog.pg_proc o on o.oid OPERATOR(pg_catalog.=) t.typoutput left join pg_catalog.pg_language ol on ol.oid OPERATOR(pg_catalog.=) o.prolang
		left join pg_catalog.pg_proc h on h.oid OPERATOR(pg_catalog.=) t.typsubscript left join pg_catalog.pg_language hl on hl.oid OPERATOR(pg_catalog.=) h.prolang
		where t.oid OPERATOR(pg_catalog.=) $1::pg_catalog.oid`, oid).Scan(
		&info.category, &info.preferred, &info.base, &info.element, &info.array, &info.input, &info.output, &info.subscript)
	if err == nil {
		s.catalog.types[oid] = info
	}
	return info, err
}

func (s *expressionScope) bind(name string, columns []expressionColumn) {
	s.bindings[name] = expressionRelation{columns: columns}
	if slices.Contains(s.order, name) {
		return
	}
	s.order = append(s.order, name)
}

func (s *expressionScope) bindRelation(key string, columns []expressionColumn) {
	stored, _ := relationIdentifier(s.walk.requestRelation(key))
	s.bind(stored[len(stored)-1], columns)
	current, _ := relationIdentifier(s.walk.relationLabel(key))
	s.bindings[current[len(current)-1]] = expressionRelation{columns: columns}
}

func renameExpressionColumns(columns []expressionColumn, names []*pg_query.Node) []expressionColumn {
	if len(names) == 0 {
		return columns
	}
	columns = slices.Clone(columns)
	for i, name := range names {
		if i < len(columns) {
			columns[i].name = name.GetString_().GetSval()
		}
	}
	return columns
}

func (s *expressionScope) cte(name string) ([]expressionColumn, bool) {
	for scope := s; scope != nil; scope = scope.parent {
		if columns, ok := scope.ctes[name]; ok {
			return columns, true
		}
	}
	return nil, false
}

func (s *expressionScope) column(parts pgx.Identifier) (uint32, error) {
	if len(parts) == 0 {
		return 0, nil
	}
	column := parts[len(parts)-1]
	if len(parts) > 1 {
		qualifier := parts[len(parts)-2]
		for scope := s; scope != nil; scope = scope.parent {
			if relation, ok := scope.bindings[qualifier]; ok {
				for _, candidate := range relation.columns {
					if candidate.name == column {
						return candidate.typeID, nil
					}
				}
				return s.systemColumn(relation.source, column)
			}
		}
		return 0, nil
	}
	for scope := s; scope != nil; scope = scope.parent {
		var found uint32
		matches := 0
		for _, alias := range scope.order {
			relation := scope.bindings[alias]
			typeID := uint32(0)
			matched := false
			for _, candidate := range relation.columns {
				if candidate.name == column {
					typeID, matched = candidate.typeID, true
					break
				}
			}
			if !matched {
				var err error
				typeID, err = s.systemColumn(relation.source, column)
				if err != nil {
					return 0, err
				}
				matched = typeID != 0
			}
			if matched {
				found = typeID
				matches++
			}
		}
		if matches != 0 {
			if matches == 1 {
				return found, nil
			}
			return 0, nil
		}
	}
	return s.walk.expressionBindings[column], nil
}

func (s *expressionScope) systemColumn(relation, column string) (uint32, error) {
	if relation == "" {
		return 0, nil
	}
	switch column {
	case "ctid", "tableoid", "xmin", "xmax", "cmin", "cmax":
	default:
		return 0, nil
	}
	if s.walk.created[relation] {
		if s.walk.views[relation] != nil {
			return 0, nil
		}
		switch column {
		case "ctid":
			return 27, nil
		case "tableoid":
			return 26, nil
		case "xmin", "xmax":
			return 28, nil
		default:
			return 29, nil
		}
	}
	if s.walk.q == nil {
		return 0, nil
	}
	var typeID uint32
	err := s.walk.q.QueryRow(s.walk.ctx, `select coalesce((select atttypid from pg_catalog.pg_attribute
		where attrelid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid and attname OPERATOR(pg_catalog.=) $2::pg_catalog.name and attnum OPERATOR(pg_catalog.<) 0 and not attisdropped),0)`, relation, column).Scan(&typeID)
	return typeID, err
}

func (s *expressionScope) physicalFrom(relation *pg_query.RangeVar) error {
	columns, err := s.relationColumns(s.walk.relationRef(relation))
	if err != nil {
		return err
	}
	name := relation.GetRelname()
	if alias := relation.GetAlias(); alias != nil {
		name = alias.GetAliasname()
		columns = renameExpressionColumns(columns, alias.GetColnames())
	}
	s.bind(name, columns)
	binding := s.bindings[name]
	binding.source = s.walk.relationRef(relation)
	s.bindings[name] = binding
	return nil
}

func (s *expressionScope) from(node *pg_query.Node) error {
	if node == nil {
		return nil
	}
	switch {
	case node.GetRangeVar() != nil:
		relation := node.GetRangeVar()
		name := relation.GetRelname()
		source := ""
		columns, cte := s.cte(name)
		if !cte || relation.GetSchemaname() != "" {
			var err error
			source = s.walk.relationRef(relation)
			columns, err = s.relationColumns(source)
			if err != nil {
				return err
			}
		}
		if alias := relation.GetAlias(); alias != nil {
			name = alias.GetAliasname()
			columns = renameExpressionColumns(columns, alias.GetColnames())
		}
		s.bind(name, columns)
		binding := s.bindings[name]
		binding.source = source
		s.bindings[name] = binding
	case node.GetRangeSubselect() != nil:
		subquery := node.GetRangeSubselect()
		columns, err := s.child().query(subquery.GetSubquery())
		if err != nil {
			return err
		}
		s.bind(subquery.GetAlias().GetAliasname(), renameExpressionColumns(columns, subquery.GetAlias().GetColnames()))
	case node.GetJoinExpr() != nil:
		join := node.GetJoinExpr()
		start := len(s.order)
		if err := s.from(join.GetLarg()); err != nil {
			return err
		}
		middle := len(s.order)
		if err := s.from(join.GetRarg()); err != nil {
			return err
		}
		columns, err := s.joinColumns(join, s.order[start:middle], s.order[middle:], true)
		if err != nil {
			return err
		}
		if err := s.visit(join.GetQuals()); err != nil {
			return err
		}
		s.bindJoin(join, start, columns)
	case node.GetRangeFunction() != nil:
		function := node.GetRangeFunction()
		var columns []expressionColumn
		for _, definition := range function.GetColdeflist() {
			column := definition.GetColumnDef()
			typeID, err := s.namedType(column.GetTypeName())
			if err != nil {
				return err
			}
			columns = append(columns, expressionColumn{name: column.GetColname(), typeID: typeID})
		}
		for _, pair := range function.GetFunctions() {
			items := pair.GetList().GetItems()
			if len(items) == 0 {
				continue
			}
			call := items[0].GetFuncCall()
			if len(items) == 2 && len(items[1].GetList().GetItems()) == 0 && multiArrayUnnest(call) {
				for _, argument := range call.GetArgs() {
					if err := s.visit(argument); err != nil {
						return err
					}
					typeID, err := s.typeOf(argument)
					if err != nil {
						return err
					}
					info, err := s.typeInfo(typeID)
					if err != nil {
						return err
					}
					columns = append(columns, expressionColumn{name: "unnest", typeID: info.element})
				}
				continue
			}
			if err := s.visit(items[0]); err != nil {
				return err
			}
			if len(columns) == 0 {
				typeID, err := s.typeOf(items[0])
				if err != nil {
					return err
				}
				name := expressionOutputName(items[0])
				columns = append(columns, expressionColumn{name: name, typeID: typeID})
			}
		}
		name := function.GetAlias().GetAliasname()
		if name == "" && len(columns) != 0 {
			name = columns[0].name
		}
		s.bind(name, renameExpressionColumns(columns, function.GetAlias().GetColnames()))
	}
	return nil
}

func (s *expressionScope) with(with *pg_query.WithClause) error {
	for _, item := range with.GetCtes() {
		cte := item.GetCommonTableExpr()
		query := cte.GetCtequery().GetSelectStmt()
		if with.GetRecursive() && query.GetLarg() != nil {
			columns, err := s.child().query(&pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: query.GetLarg()}})
			if err != nil {
				return err
			}
			s.ctes[cte.GetCtename()] = renameExpressionColumns(columns, cte.GetAliascolnames())
		}
		columns, err := s.child().query(cte.GetCtequery())
		if err != nil {
			return err
		}
		s.ctes[cte.GetCtename()] = renameExpressionColumns(columns, cte.GetAliascolnames())
	}
	return nil
}

func (s *expressionScope) query(node *pg_query.Node) ([]expressionColumn, error) {
	if node == nil {
		return nil, nil
	}
	if columns, ok := s.catalog.outputs[node]; ok {
		return columns, nil
	}
	query := node.GetSelectStmt()
	if query == nil {
		return nil, s.visit(node)
	}
	if err := s.with(query.GetWithClause()); err != nil {
		return nil, err
	}
	if query.GetLarg() != nil {
		left, err := s.child().query(&pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: query.GetLarg()}})
		if err != nil {
			return nil, err
		}
		right, err := s.child().query(&pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: query.GetRarg()}})
		if err != nil {
			return nil, err
		}
		columns := slices.Clone(left)
		for i := range columns {
			if i >= len(right) {
				return nil, s.walk.fallback(s.entry, s.bound, "unresolved set-operation column types")
			}
			columns[i].typeID, err = s.commonTypes([]uint32{left[i].typeID, right[i].typeID})
			if err != nil {
				return nil, err
			}
		}
		s.catalog.outputs[node] = columns
		return columns, nil
	}
	for _, from := range query.GetFromClause() {
		if err := s.from(from); err != nil {
			return nil, err
		}
	}
	if err := s.visitQueryFields(query.ProtoReflect()); err != nil {
		return nil, err
	}
	if len(query.GetValuesLists()) != 0 {
		columns := make([]expressionColumn, len(query.GetValuesLists()[0].GetList().GetItems()))
		for i := range columns {
			types := make([]uint32, len(query.GetValuesLists()))
			for j, row := range query.GetValuesLists() {
				values := row.GetList().GetItems()
				if i >= len(values) {
					return nil, s.walk.fallback(s.entry, s.bound, "unresolved VALUES column types")
				}
				typeID, err := s.typeOf(values[i])
				if err != nil {
					return nil, err
				}
				types[j] = typeID
			}
			typeID, err := s.commonTypes(types)
			if err != nil {
				return nil, err
			}
			columns[i].typeID = typeID
		}
		s.catalog.outputs[node] = columns
		return columns, nil
	}
	var columns []expressionColumn
	for _, item := range query.GetTargetList() {
		target := item.GetResTarget()
		if fields := target.GetVal().GetColumnRef().GetFields(); len(fields) != 0 && fields[len(fields)-1].GetAStar() != nil {
			columns = append(columns, s.starColumns(fields)...)
			continue
		}
		typeID, err := s.typeOf(target.GetVal())
		if err != nil {
			return nil, err
		}
		if typeID == 705 {
			typeID = 25
		}
		name := target.GetName()
		if name == "" {
			name = expressionOutputName(target.GetVal())
		}
		columns = append(columns, expressionColumn{name: name, typeID: typeID})
	}
	s.catalog.outputs[node] = columns
	return columns, nil
}

func (s *expressionScope) starColumns(fields []*pg_query.Node) []expressionColumn {
	if len(fields) > 1 {
		name := fields[len(fields)-2].GetString_().GetSval()
		return s.bindings[name].columns
	}
	var columns []expressionColumn
	for _, name := range s.order {
		columns = append(columns, s.bindings[name].columns...)
	}
	return columns
}

func expressionOutputName(node *pg_query.Node) string {
	if column := node.GetColumnRef(); column != nil && len(column.GetFields()) != 0 {
		return column.GetFields()[len(column.GetFields())-1].GetString_().GetSval()
	}
	if function := node.GetFuncCall(); function != nil && len(function.GetFuncname()) != 0 {
		return function.GetFuncname()[len(function.GetFuncname())-1].GetString_().GetSval()
	}
	return ""
}

func (s *expressionScope) visitQueryFields(message protoreflect.Message) error {
	return s.visitFields(message, "")
}

func (s *expressionScope) visitFields(message protoreflect.Message, skip protoreflect.Name) error {
	var failure error
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind || field.Name() == skip || field.Name() == "with_clause" || field.Name() == "from_clause" || field.Name() == "relation" {
			return true
		}
		if field.IsList() {
			list := value.List()
			for i := 0; i < list.Len() && failure == nil; i++ {
				failure = s.visitMessage(list.Get(i).Message())
			}
		} else {
			failure = s.visitMessage(value.Message())
		}
		return failure == nil
	})
	return failure
}

func (s *expressionScope) visitMessage(message protoreflect.Message) error {
	if !message.IsValid() {
		return nil
	}
	if call, ok := message.Interface().(*pg_query.FuncCall); ok {
		if _, err := s.functionType(call); err != nil {
			return err
		}
		return s.visitFields(call.ProtoReflect(), "args")
	}
	if node, ok := message.Interface().(*pg_query.Node); ok {
		return s.visit(node)
	}
	return s.visitQueryFields(message)
}

func (s *expressionScope) visit(node *pg_query.Node) error {
	if node == nil || node.GetNode() == nil {
		return nil
	}
	if command := node.GetAlterTableCmd(); command != nil && command.GetSubtype() == pg_query.AlterTableType_AT_ColumnDefault {
		return nil
	}
	if command := node.GetAlterTableCmd(); command != nil && command.GetSubtype() == pg_query.AlterTableType_AT_AddColumn {
		column := command.GetDef().GetColumnDef()
		if column == nil {
			return nil
		}
		if command.GetMissingOk() {
			for _, alias := range s.order {
				if slices.ContainsFunc(s.bindings[alias].columns, func(existing expressionColumn) bool { return existing.name == column.GetColname() }) {
					return nil
				}
			}
		}
		target, err := s.namedType(column.GetTypeName())
		if err != nil {
			return err
		}
		value := expressionColumn{typeID: target}
		value.setDefault(column)
		if err := s.walk.typeDefault(&value); err != nil {
			return err
		}
		if err := s.visit(value.defaultExpr); err != nil {
			return err
		}
		source, err := s.typeOf(value.defaultExpr)
		if err != nil {
			return err
		}
		if value.defaultExpr == nil {
			err = s.nullDomainConstraints(target)
		} else {
			err = s.cast(source, target, false)
		}
		if err != nil {
			return err
		}
		return s.visitQueryFields(column.ProtoReflect())
	}
	if node.GetSelectStmt() != nil {
		_, err := s.child().query(node)
		return err
	}
	if expression := node.GetAExpr(); expression != nil {
		_, err := s.operator(expression)
		return err
	}
	if cast := node.GetTypeCast(); cast != nil {
		if err := s.visit(cast.GetArg()); err != nil {
			return err
		}
		source, err := s.typeOf(cast.GetArg())
		if err != nil {
			return err
		}
		target, err := s.namedType(cast.GetTypeName())
		if err != nil {
			return err
		}
		if source == 0 && cast.GetArg().GetParamRef() != nil {
			s.catalog.parameters[cast.GetArg().GetParamRef().GetNumber()] = target
			source = target
		}
		return s.cast(source, target, true)
	}
	if call := node.GetFuncCall(); call != nil {
		if _, err := s.functionType(call); err != nil {
			return err
		}
		return s.visitFields(call.ProtoReflect(), "args")
	}
	if link := node.GetSubLink(); link != nil {
		if err := s.visit(link.GetTestexpr()); err != nil {
			return err
		}
		columns, err := s.child().query(link.GetSubselect())
		if err != nil {
			return err
		}
		operators := names(link.GetOperName())
		if len(operators) == 0 && (link.GetSubLinkType() == pg_query.SubLinkType_ANY_SUBLINK || link.GetSubLinkType() == pg_query.SubLinkType_ALL_SUBLINK) {
			operators = pgx.Identifier{"="}
		}
		if len(operators) != 0 {
			tests := []*pg_query.Node{link.GetTestexpr()}
			if row := link.GetTestexpr().GetRowExpr(); row != nil {
				tests = row.GetArgs()
			}
			if len(columns) != len(tests) {
				return s.walk.fallback(s.entry, s.bound, "unresolved operator subquery")
			}
			for i, test := range tests {
				if err := s.operatorTypes(operators, test, nil, columns[i].typeID); err != nil {
					return err
				}
			}
			return nil
		}
		return nil
	}
	if indirection := node.GetAIndirection(); indirection != nil {
		if err := s.visit(indirection.GetArg()); err != nil {
			return err
		}
		for _, item := range indirection.GetIndirection() {
			if err := s.visit(item); err != nil {
				return err
			}
		}
		oid, err := s.typeOf(indirection.GetArg())
		if err != nil {
			return err
		}
		return s.typeSupport(oid, "typsubscript")
	}
	if node.GetCaseExpr() != nil || node.GetCoalesceExpr() != nil || node.GetMinMaxExpr() != nil || node.GetAArrayExpr() != nil {
		if err := s.visitQueryFields(node.ProtoReflect()); err != nil {
			return err
		}
		_, err := s.typeOf(node)
		return err
	}
	if update := node.GetUpdateStmt(); update != nil {
		if err := s.with(update.GetWithClause()); err != nil {
			return err
		}
		if err := s.physicalFrom(update.GetRelation()); err != nil {
			return err
		}
		for _, from := range update.GetFromClause() {
			if err := s.from(from); err != nil {
				return err
			}
		}
		for _, target := range update.GetTargetList() {
			set := target.GetResTarget()
			if err := s.assignment(s.walk.relationRef(update.GetRelation()), set.GetName(), set.GetVal()); err != nil {
				return err
			}
		}
		return s.visitQueryFields(update.ProtoReflect())
	}
	if insert := node.GetInsertStmt(); insert != nil {
		if err := s.with(insert.GetWithClause()); err != nil {
			return err
		}
		return s.insert(insert)
	}
	if delete := node.GetDeleteStmt(); delete != nil {
		if err := s.with(delete.GetWithClause()); err != nil {
			return err
		}
		if err := s.physicalFrom(delete.GetRelation()); err != nil {
			return err
		}
		for _, from := range delete.GetUsingClause() {
			if err := s.from(from); err != nil {
				return err
			}
		}
		return s.visitQueryFields(delete.ProtoReflect())
	}
	if merge := node.GetMergeStmt(); merge != nil {
		return s.merge(merge)
	}
	if alter := node.GetAlterTableStmt(); alter != nil {
		if err := s.from(&pg_query.Node{Node: &pg_query.Node_RangeVar{RangeVar: alter.GetRelation()}}); err != nil {
			return err
		}
	}
	_, message, ok := nodeOf(node)
	if !ok {
		return fmt.Errorf("unreadable expression node")
	}
	return s.visitQueryFields(message)
}

func (s *expressionScope) merge(merge *pg_query.MergeStmt) error {
	if err := s.with(merge.GetWithClause()); err != nil {
		return err
	}
	if err := s.physicalFrom(merge.GetRelation()); err != nil {
		return err
	}
	if err := s.from(merge.GetSourceRelation()); err != nil {
		return err
	}
	if err := s.visit(merge.GetJoinCondition()); err != nil {
		return err
	}
	target := s.walk.relationRef(merge.GetRelation())
	for _, action := range merge.GetMergeWhenClauses() {
		clause := action.GetMergeWhenClause()
		if err := s.visit(clause.GetCondition()); err != nil {
			return err
		}
		if clause.GetCommandType() == pg_query.CmdType_CMD_UPDATE {
			for _, item := range clause.GetTargetList() {
				set := item.GetResTarget()
				if err := s.assignment(target, set.GetName(), set.GetVal()); err != nil {
					return err
				}
			}
			continue
		}
		columns := targetColumns(clause.GetTargetList())
		if len(columns) == 0 && len(clause.GetValues()) != 0 {
			stored, err := s.relationColumns(target)
			if err != nil {
				return err
			}
			for _, column := range stored {
				columns = append(columns, column.name)
			}
		}
		for i, value := range clause.GetValues() {
			if i >= len(columns) {
				return s.walk.fallback(s.entry, s.bound, "unresolved MERGE insert columns")
			}
			if err := s.assignment(target, columns[i], value); err != nil {
				return err
			}
		}
	}
	for _, item := range merge.GetReturningList() {
		if err := s.visit(item); err != nil {
			return err
		}
	}
	return nil
}

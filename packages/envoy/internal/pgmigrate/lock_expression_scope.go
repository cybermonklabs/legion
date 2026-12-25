package pgmigrate

import (
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type expressionColumn struct {
	name   string
	typeID uint32
}

type expressionRelation struct {
	columns []expressionColumn
}

type expressionCatalog struct {
	columns    map[string][]expressionColumn
	types      map[uint32]expressionType
	named      map[string]uint32
	parameters map[int32]uint32
	operators  map[*pg_query.A_Expr]uint32
	visited    map[*pg_query.A_Expr]bool
	candidates map[expressionOperatorKey][]expressionOperator
	executed   map[string]bool
	outputs    map[*pg_query.Node][]expressionColumn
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
			columns: map[string][]expressionColumn{}, types: map[uint32]expressionType{}, named: map[string]uint32{},
			parameters: map[int32]uint32{}, operators: map[*pg_query.A_Expr]uint32{}, visited: map[*pg_query.A_Expr]bool{},
			candidates: map[expressionOperatorKey][]expressionOperator{}, executed: map[string]bool{},
			outputs: map[*pg_query.Node][]expressionColumn{},
		},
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
	if columns, ok := s.catalog.columns[name]; ok {
		return columns, nil
	}
	rows, err := s.walk.q.Query(s.walk.ctx, `select attname::text,atttypid from pg_attribute
		where attrelid=to_regclass($1) and attnum>0 and not attisdropped order by attnum`, name)
	if err != nil {
		return nil, err
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (expressionColumn, error) {
		var column expressionColumn
		err := row.Scan(&column.name, &column.typeID)
		return column, err
	})
	if err == nil {
		s.catalog.columns[name] = columns
	}
	return columns, err
}

func (s *expressionScope) typeInfo(oid uint32) (expressionType, error) {
	if oid == 0 {
		return expressionType{}, nil
	}
	if info, ok := s.catalog.types[oid]; ok {
		return info, nil
	}
	var info expressionType
	err := s.walk.q.QueryRow(s.walk.ctx, `select t.typcategory::text,t.typispreferred,t.typbasetype,t.typelem,t.typarray,
		case when i.pronamespace='pg_catalog'::regnamespace and l.lanname='internal' then '0' else t.typinput::oid::text end,
		case when o.pronamespace='pg_catalog'::regnamespace and ol.lanname='internal' then '0' else t.typoutput::oid::text end,
		case when h.pronamespace='pg_catalog'::regnamespace and hl.lanname='internal' then '0' else t.typsubscript::oid::text end
		from pg_type t left join pg_proc i on i.oid=t.typinput left join pg_language l on l.oid=i.prolang
		left join pg_proc o on o.oid=t.typoutput left join pg_language ol on ol.oid=o.prolang
		left join pg_proc h on h.oid=t.typsubscript left join pg_language hl on hl.oid=h.prolang
		where t.oid=$1`, oid).Scan(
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
				return 0, nil
			}
		}
		return 0, nil
	}
	for scope := s; scope != nil; scope = scope.parent {
		var found uint32
		matches := 0
		for _, alias := range scope.order {
			for _, candidate := range scope.bindings[alias].columns {
				if candidate.name == column {
					found = candidate.typeID
					matches++
				}
			}
		}
		if matches != 0 {
			if matches == 1 {
				return found, nil
			}
			return 0, nil
		}
	}
	return 0, nil
}

func (s *expressionScope) from(node *pg_query.Node) error {
	if node == nil {
		return nil
	}
	switch {
	case node.GetRangeVar() != nil:
		relation := node.GetRangeVar()
		name := relation.GetRelname()
		columns, cte := s.cte(name)
		if !cte || relation.GetSchemaname() != "" {
			var err error
			columns, err = s.relationColumns(relationName(relation))
			if err != nil {
				return err
			}
		}
		if alias := relation.GetAlias(); alias != nil {
			name = alias.GetAliasname()
			columns = renameExpressionColumns(columns, alias.GetColnames())
		}
		s.bind(name, columns)
	case node.GetRangeSubselect() != nil:
		subquery := node.GetRangeSubselect()
		columns, err := s.child().query(subquery.GetSubquery())
		if err != nil {
			return err
		}
		s.bind(subquery.GetAlias().GetAliasname(), renameExpressionColumns(columns, subquery.GetAlias().GetColnames()))
	case node.GetJoinExpr() != nil:
		join := node.GetJoinExpr()
		if err := s.from(join.GetLarg()); err != nil {
			return err
		}
		if err := s.from(join.GetRarg()); err != nil {
			return err
		}
		if err := s.visit(join.GetQuals()); err != nil {
			return err
		}
		if join.GetAlias() != nil {
			var columns []expressionColumn
			for _, name := range s.order {
				columns = append(columns, s.bindings[name].columns...)
			}
			s.bind(join.GetAlias().GetAliasname(), renameExpressionColumns(columns, join.GetAlias().GetColnames()))
		}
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
		if _, err := s.child().query(&pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: query.GetRarg()}}); err != nil {
			return nil, err
		}
		s.catalog.outputs[node] = left
		return left, nil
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
		var columns []expressionColumn
		for _, value := range query.GetValuesLists()[0].GetList().GetItems() {
			typeID, err := s.typeOf(value)
			if err != nil {
				return nil, err
			}
			columns = append(columns, expressionColumn{typeID: typeID})
		}
		s.catalog.outputs[node] = columns
		return columns, nil
	}
	var columns []expressionColumn
	for _, item := range query.GetTargetList() {
		target := item.GetResTarget()
		if fields := target.GetVal().GetColumnRef().GetFields(); len(fields) != 0 && fields[len(fields)-1].GetAStar() != nil {
			for _, name := range s.order {
				if len(fields) == 1 || fields[len(fields)-2].GetString_().GetSval() == name {
					columns = append(columns, s.bindings[name].columns...)
				}
			}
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
	var failure error
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind || field.Name() == "with_clause" || field.Name() == "from_clause" || field.Name() == "relation" {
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
	if node, ok := message.Interface().(*pg_query.Node); ok {
		return s.visit(node)
	}
	return s.visitQueryFields(message)
}

func (s *expressionScope) visit(node *pg_query.Node) error {
	if node == nil || node.GetNode() == nil {
		return nil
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
		for _, argument := range call.GetArgs() {
			if err := s.visit(argument); err != nil {
				return err
			}
		}
		_, err := s.functionType(call)
		if err != nil {
			return err
		}
		_, message, _ := nodeOf(node)
		return s.visitQueryFields(message)
	}
	if link := node.GetSubLink(); link != nil {
		if err := s.visit(link.GetTestexpr()); err != nil {
			return err
		}
		columns, err := s.child().query(link.GetSubselect())
		if err != nil {
			return err
		}
		if len(link.GetOperName()) != 0 {
			if len(columns) != 1 {
				return s.walk.fallback(s.entry, s.bound, "unresolved operator subquery")
			}
			return s.operatorTypes(names(link.GetOperName()), link.GetTestexpr(), nil, columns[0].typeID)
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
	if update := node.GetUpdateStmt(); update != nil {
		if err := s.with(update.GetWithClause()); err != nil {
			return err
		}
		if err := s.from(&pg_query.Node{Node: &pg_query.Node_RangeVar{RangeVar: update.GetRelation()}}); err != nil {
			return err
		}
		for _, from := range update.GetFromClause() {
			if err := s.from(from); err != nil {
				return err
			}
		}
		for _, target := range update.GetTargetList() {
			set := target.GetResTarget()
			if err := s.assignment(relationName(update.GetRelation()), set.GetName(), set.GetVal()); err != nil {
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
		if err := s.from(&pg_query.Node{Node: &pg_query.Node_RangeVar{RangeVar: delete.GetRelation()}}); err != nil {
			return err
		}
		for _, from := range delete.GetUsingClause() {
			if err := s.from(from); err != nil {
				return err
			}
		}
		return s.visitQueryFields(delete.ProtoReflect())
	}
	_, message, ok := nodeOf(node)
	if !ok {
		return fmt.Errorf("unreadable expression node")
	}
	return s.visitQueryFields(message)
}

package pgmigrate

import (
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func (w *relationWalk) typeDefault(column *expressionColumn) error {
	if column.defaultExpr != nil || column.defaultUnknown || column.typeID == 0 || w.q == nil {
		return nil
	}
	var expression string
	if err := w.q.QueryRow(w.ctx, `select coalesce(pg_catalog.pg_get_expr(typdefaultbin,0),'') from pg_catalog.pg_type where oid OPERATOR(pg_catalog.=) $1::pg_catalog.oid`, column.typeID).Scan(&expression); err != nil {
		return err
	}
	if expression == "" {
		return nil
	}
	parsed, ok := parseStatements("select " + expression)
	if !ok || len(parsed) != 1 || len(parsed[0].tree.GetSelectStmt().GetTargetList()) != 1 {
		column.defaultUnknown = true
		return nil
	}
	column.defaultExpr = parsed[0].tree.GetSelectStmt().GetTargetList()[0].GetResTarget().GetVal()
	return nil
}

func (w *relationWalk) skipColumnNoops(s statement) error {
	alter := s.tree.GetAlterTableStmt()
	if alter == nil {
		return nil
	}
	for _, node := range alter.GetCmds() {
		cmd := node.GetAlterTableCmd()
		if cmd.GetSubtype() != pg_query.AlterTableType_AT_AddColumn || !cmd.GetMissingOk() {
			continue
		}
		columns, err := w.relationColumns(relationName(alter.GetRelation()))
		if err != nil {
			return fmt.Errorf("read existing columns: %w", err)
		}
		column := cmd.GetDef().GetColumnDef()
		if column != nil && slices.ContainsFunc(columns, func(existing expressionColumn) bool { return existing.name == column.GetColname() }) {
			column.Constraints = nil
			column.RawDefault = nil
		}
	}
	return nil
}

func (w *relationWalk) newColumnIdentity(name string) columnIdentity {
	w.columnSequence--
	return columnIdentity{relation: name, number: w.columnSequence}
}

func (w *relationWalk) columnByIdentity(identity columnIdentity) (expressionColumn, bool) {
	if identity.number != 0 {
		for _, column := range w.columns[identity.relation] {
			if column.attribute == identity {
				return column, true
			}
		}
	}
	return expressionColumn{}, false
}

func (w *relationWalk) columnName(identity columnIdentity) string {
	column, _ := w.columnByIdentity(identity)
	return column.name
}

func (w *relationWalk) columnIdentities(name string, names []string) ([]columnIdentity, error) {
	columns, err := w.relationColumns(name)
	if err != nil {
		return nil, err
	}
	identities := make([]columnIdentity, len(names))
	for i, name := range names {
		for _, column := range columns {
			if column.name == name {
				identities[i] = column.attribute
				break
			}
		}
	}
	return identities, nil
}

func (w *relationWalk) bindColumnExpression(name string, expression *pg_query.Node, catalog bool) error {
	if expression == nil {
		return nil
	}
	columns, err := w.relationColumns(name)
	if err != nil {
		return err
	}
	if catalog {
		columns = w.catalogColumns[name]
	}
	walk(expression.ProtoReflect(), func(message protoreflect.Message) {
		ref, ok := message.Interface().(*pg_query.ColumnRef)
		if !ok {
			return
		}
		if _, bound := w.columnReferences[ref]; bound {
			return
		}
		fields := ref.GetFields()
		if len(fields) == 0 {
			return
		}
		for _, column := range columns {
			if column.name == fields[len(fields)-1].GetString_().GetSval() {
				w.columnReferences[ref] = column.attribute
				break
			}
		}
	})
	return nil
}

func (w *relationWalk) effectiveColumnExpression(expression *pg_query.Node) *pg_query.Node {
	if expression == nil {
		return nil
	}
	changed := false
	walk(expression.ProtoReflect(), func(message protoreflect.Message) {
		if ref, ok := message.Interface().(*pg_query.ColumnRef); ok {
			fields := ref.GetFields()
			if name := w.columnName(w.columnReferences[ref]); name != "" && len(fields) != 0 && name != fields[len(fields)-1].GetString_().GetSval() {
				changed = true
			}
		}
	})
	if !changed {
		return expression
	}
	result := proto.Clone(expression).(*pg_query.Node)
	w.rewriteColumnReferences(expression.ProtoReflect(), result.ProtoReflect())
	return result
}

func (w *relationWalk) rewriteColumnReferences(source, target protoreflect.Message) {
	if ref, ok := source.Interface().(*pg_query.ColumnRef); ok {
		fields := target.Interface().(*pg_query.ColumnRef).GetFields()
		if name := w.columnName(w.columnReferences[ref]); name != "" && len(fields) != 0 {
			fields[len(fields)-1].GetString_().Sval = name
		}
		return
	}
	source.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind {
			return true
		}
		if field.IsList() {
			from, to := value.List(), target.Get(field).List()
			for i := range from.Len() {
				w.rewriteColumnReferences(from.Get(i).Message(), to.Get(i).Message())
			}
		} else {
			w.rewriteColumnReferences(value.Message(), target.Get(field).Message())
		}
		return true
	})
}

func (w *relationWalk) bindViewColumns(query *pg_query.Node, catalog bool) error {
	scope := newExpressionScope(w, nil, nil)
	_, err := scope.bindStoredQuery(query, catalog)
	return err
}

func (w *relationWalk) bindStoredExpression(name string, expression *pg_query.Node, catalog bool) error {
	if expression == nil {
		return nil
	}
	columns, err := w.relationColumns(name)
	if err != nil {
		return err
	}
	if catalog {
		columns = w.catalogColumns[name]
	}
	scope := newExpressionScope(w, nil, nil)
	parts, _ := relationIdentifier(name)
	scope.bind(parts[len(parts)-1], columns)
	return scope.bindStoredFields(expression.ProtoReflect(), catalog)
}

func (w *relationWalk) expressionHasDroppedColumn(expression *pg_query.Node) bool {
	if expression == nil {
		return false
	}
	dropped := false
	walk(expression.ProtoReflect(), func(message protoreflect.Message) {
		if ref, ok := message.Interface().(*pg_query.ColumnRef); ok {
			if identity, bound := w.columnReferences[ref]; bound && w.columnName(identity) == "" {
				dropped = true
			}
		}
	})
	return dropped
}

func (s *expressionScope) bindStoredQuery(node *pg_query.Node, catalog bool) ([]expressionColumn, error) {
	query := node.GetSelectStmt()
	if query == nil {
		return nil, nil
	}
	for _, item := range query.GetWithClause().GetCtes() {
		cte := item.GetCommonTableExpr()
		columns, err := s.child().bindStoredQuery(cte.GetCtequery(), catalog)
		if err != nil {
			return nil, err
		}
		s.ctes[cte.GetCtename()] = renameExpressionColumns(columns, cte.GetAliascolnames())
	}
	if query.GetLarg() != nil {
		columns, err := s.child().bindStoredQuery(&pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: query.GetLarg()}}, catalog)
		if err != nil {
			return nil, err
		}
		_, err = s.child().bindStoredQuery(&pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: query.GetRarg()}}, catalog)
		return columns, err
	}
	for _, from := range query.GetFromClause() {
		if err := s.bindStoredFrom(from, catalog); err != nil {
			return nil, err
		}
	}
	if err := s.bindStoredFields(query.ProtoReflect(), catalog); err != nil {
		return nil, err
	}
	var columns []expressionColumn
	for _, item := range query.GetTargetList() {
		target := item.GetResTarget()
		fields := target.GetVal().GetColumnRef().GetFields()
		if len(fields) != 0 && fields[len(fields)-1].GetAStar() != nil {
			for _, alias := range s.order {
				if len(fields) == 1 || fields[len(fields)-2].GetString_().GetSval() == alias {
					for _, column := range s.bindings[alias].columns {
						columns = append(columns, expressionColumn{name: column.name, typeID: column.typeID})
					}
				}
			}
			continue
		}
		name := target.GetName()
		if name == "" {
			name = expressionOutputName(target.GetVal())
			target.Name = name
		}
		columns = append(columns, expressionColumn{name: name})
	}
	return columns, nil
}

func (s *expressionScope) bindStoredFrom(node *pg_query.Node, catalog bool) error {
	switch {
	case node.GetRangeVar() != nil:
		relation := node.GetRangeVar()
		columns, cte := s.cte(relation.GetRelname())
		if !cte || relation.GetSchemaname() != "" {
			name := relationName(relation)
			var err error
			columns, err = s.walk.relationColumns(name)
			if err != nil {
				return err
			}
			if catalog {
				columns = s.walk.catalogColumns[name]
			}
		}
		name := relation.GetRelname()
		if alias := relation.GetAlias(); alias != nil {
			name = alias.GetAliasname()
			columns = renameExpressionColumns(columns, alias.GetColnames())
			if len(alias.GetColnames()) != 0 {
				columns = slices.Clone(columns)
				for i := range min(len(columns), len(alias.GetColnames())) {
					columns[i].attribute = columnIdentity{}
				}
			}
		}
		s.bind(name, columns)
	case node.GetRangeSubselect() != nil:
		subquery := node.GetRangeSubselect()
		columns, err := s.child().bindStoredQuery(subquery.GetSubquery(), catalog)
		if err != nil {
			return err
		}
		s.bind(subquery.GetAlias().GetAliasname(), renameExpressionColumns(columns, subquery.GetAlias().GetColnames()))
	case node.GetJoinExpr() != nil:
		join := node.GetJoinExpr()
		start := len(s.order)
		if err := s.bindStoredFrom(join.GetLarg(), catalog); err != nil {
			return err
		}
		if err := s.bindStoredFrom(join.GetRarg(), catalog); err != nil {
			return err
		}
		if join.GetAlias() != nil {
			var columns []expressionColumn
			for _, alias := range s.order[start:] {
				columns = append(columns, s.bindings[alias].columns...)
			}
			s.bind(join.GetAlias().GetAliasname(), renameExpressionColumns(columns, join.GetAlias().GetColnames()))
		}
	}
	return nil
}

func (s *expressionScope) bindStoredFields(message protoreflect.Message, catalog bool) error {
	if !message.IsValid() {
		return nil
	}
	if ref, ok := message.Interface().(*pg_query.ColumnRef); ok {
		fields := ref.GetFields()
		if len(fields) == 0 {
			return nil
		}
		name := fields[len(fields)-1].GetString_().GetSval()
		for scope := s; scope != nil; scope = scope.parent {
			var identity columnIdentity
			matches := 0
			for _, alias := range scope.order {
				if len(fields) > 1 && fields[len(fields)-2].GetString_().GetSval() != alias {
					continue
				}
				for _, column := range scope.bindings[alias].columns {
					if column.name == name {
						identity = column.attribute
						matches++
					}
				}
			}
			if matches != 0 {
				if matches == 1 && identity.number != 0 {
					s.walk.columnReferences[ref] = identity
				}
				return nil
			}
		}
		return nil
	}
	var failure error
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind || field.Name() == "with_clause" || field.Name() == "larg" || field.Name() == "rarg" {
			return true
		}
		visit := func(child protoreflect.Message) {
			if query, ok := child.Interface().(*pg_query.SelectStmt); ok {
				_, failure = s.child().bindStoredQuery(&pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: query}}, catalog)
			} else {
				failure = s.bindStoredFields(child, catalog)
			}
		}
		if field.IsList() {
			list := value.List()
			for i := 0; i < list.Len() && failure == nil; i++ {
				visit(list.Get(i).Message())
			}
		} else {
			visit(value.Message())
		}
		return failure == nil
	})
	return failure
}

func (w *relationWalk) dropColumn(name string, columns []expressionColumn, columnName string, cascade bool) ([]expressionColumn, error) {
	dropped := map[columnIdentity]bool{}
	for _, column := range columns {
		if column.name == columnName {
			dropped[column.attribute] = true
		}
	}
	if len(dropped) == 0 {
		return columns, nil
	}
	changed := true
	for changed {
		changed = false
		for _, column := range columns {
			if dropped[column.attribute] || !column.generated || column.defaultExpr == nil {
				continue
			}
			walk(column.defaultExpr.ProtoReflect(), func(message protoreflect.Message) {
				if ref, ok := message.Interface().(*pg_query.ColumnRef); ok && dropped[w.columnReferences[ref]] {
					dropped[column.attribute], changed = true, true
				}
			})
		}
	}
	w.columns[name] = columns
	w.triggers[name] = slices.DeleteFunc(w.triggers[name], func(trigger localLockTrigger) bool {
		if slices.ContainsFunc(trigger.columns, func(identity columnIdentity) bool { return dropped[identity] }) {
			return true
		}
		return expressionUsesColumns(trigger.when, w.columnReferences, dropped)
	})
	if cascade {
		if err := w.dropColumnViews(name, dropped); err != nil {
			return nil, err
		}
	}
	columns = slices.DeleteFunc(columns, func(column expressionColumn) bool { return dropped[column.attribute] })
	w.columns[name] = columns
	return columns, nil
}

func expressionUsesColumns(expression *pg_query.Node, references map[*pg_query.ColumnRef]columnIdentity, columns map[columnIdentity]bool) bool {
	if expression == nil {
		return false
	}
	found := false
	walk(expression.ProtoReflect(), func(message protoreflect.Message) {
		if ref, ok := message.Interface().(*pg_query.ColumnRef); ok && columns[references[ref]] {
			found = true
		}
	})
	return found
}

func (w *relationWalk) dropColumnViews(name string, dropped map[columnIdentity]bool) error {
	if w.q != nil && !w.created[name] {
		var numbers []int32
		for identity := range dropped {
			if identity.number > 0 {
				numbers = append(numbers, identity.number)
			}
		}
		if len(numbers) != 0 {
			rows, err := w.q.Query(w.ctx, `with recursive dependent(oid) as (
				select r.ev_class from pg_catalog.pg_depend d join pg_catalog.pg_rewrite r on r.oid OPERATOR(pg_catalog.=) d.objid
				where r.rulename OPERATOR(pg_catalog.=) '_RETURN' and d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_rewrite'::pg_catalog.regclass::pg_catalog.oid
				and d.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_class'::pg_catalog.regclass::pg_catalog.oid
				and d.refobjid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid
				and d.refobjsubid OPERATOR(pg_catalog.=) any($2::pg_catalog.int4[])
				union select r.ev_class from dependent p join pg_catalog.pg_depend d on d.refobjid OPERATOR(pg_catalog.=) p.oid
				join pg_catalog.pg_rewrite r on r.oid OPERATOR(pg_catalog.=) d.objid
				where r.rulename OPERATOR(pg_catalog.=) '_RETURN' and d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_rewrite'::pg_catalog.regclass::pg_catalog.oid
				and d.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_class'::pg_catalog.regclass::pg_catalog.oid)
				select pg_catalog.format('%I.%I',n.nspname,c.relname) from dependent d
				join pg_catalog.pg_class c on c.oid OPERATOR(pg_catalog.=) d.oid join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) c.relnamespace`, name, numbers)
			if err != nil {
				return err
			}
			views, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for _, view := range views {
				view = canonicalRelationIdentity(view)
				for _, column := range w.columns[view] {
					dropped[column.attribute] = true
				}
				w.dropped[view] = true
				delete(w.views, view)
				delete(w.columns, view)
			}
		}
	}
	changed := true
	for changed {
		changed = false
		for view, query := range w.views {
			dependent := w.dropped[singleViewTarget(query)] || expressionUsesColumns(query, w.columnReferences, dropped)
			if !dependent {
				for _, column := range w.columns[view] {
					if dropped[column.source] {
						dependent = true
						break
					}
				}
			}
			if dependent {
				for _, column := range w.columns[view] {
					dropped[column.attribute] = true
				}
				w.dropped[view] = true
				delete(w.views, view)
				delete(w.columns, view)
				changed = true
			}
		}
	}
	return nil
}

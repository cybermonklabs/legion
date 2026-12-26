package pgmigrate

import (
	"fmt"
	"slices"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type defaultUse struct {
	known, insert, positional bool
	supplied, explicit        []string
	positions                 []int
	count                     int
}

func targetColumns(targets []*pg_query.Node) []string {
	out := make([]string, 0, len(targets))
	for _, target := range targets {
		set := target.GetResTarget()
		if set == nil || set.GetName() == "" {
			return nil
		}
		out = append(out, set.GetName())
	}
	return out
}

func containsDefault(node *pg_query.Node) bool {
	if node == nil {
		return false
	}
	found := false
	walk(node.ProtoReflect(), func(m protoreflect.Message) {
		if _, ok := m.Interface().(*pg_query.SetToDefault); ok {
			found = true
		}
	})
	return found
}

func updateDefaultUse(targets []*pg_query.Node) defaultUse {
	out := defaultUse{known: true}
	for _, target := range targets {
		set := target.GetResTarget()
		if set == nil || set.GetName() == "" {
			return defaultUse{}
		}
		if containsDefault(set.GetVal()) {
			out.explicit = append(out.explicit, set.GetName())
		}
	}
	return out
}

func insertDefaultUse(insert *pg_query.InsertStmt) defaultUse {
	out := defaultUse{known: true, insert: true, positional: len(insert.GetCols()) == 0}
	for _, column := range insert.GetCols() {
		set := column.GetResTarget()
		if set == nil || set.GetName() == "" {
			return defaultUse{}
		}
		out.supplied = append(out.supplied, set.GetName())
	}
	query := insert.GetSelectStmt().GetSelectStmt()
	if insert.GetSelectStmt() == nil {
		return out
	}
	if query == nil {
		return defaultUse{}
	}
	if len(query.GetValuesLists()) == 0 {
		if out.positional {
			if query.GetLarg() != nil || query.GetRarg() != nil {
				return defaultUse{}
			}
			out.count = len(query.GetTargetList())
			for _, target := range query.GetTargetList() {
				column := target.GetResTarget().GetVal().GetColumnRef()
				if column != nil && slices.ContainsFunc(column.GetFields(), func(field *pg_query.Node) bool { return field.GetAStar() != nil }) {
					return defaultUse{}
				}
			}
		}
	} else {
		for _, row := range query.GetValuesLists() {
			values := row.GetList().GetItems()
			out.count = max(out.count, len(values))
			for i, value := range values {
				if !containsDefault(value) {
					continue
				}
				if out.positional {
					out.positions = append(out.positions, i)
				} else if i < len(out.supplied) {
					out.explicit = append(out.explicit, out.supplied[i])
				}
			}
		}
	}
	if conflict := insert.GetOnConflictClause(); conflict != nil {
		out.explicit = append(out.explicit, updateDefaultUse(conflict.GetTargetList()).explicit...)
	}
	return out
}

func mergeInsertDefaultUse(clause *pg_query.MergeWhenClause) defaultUse {
	use := defaultUse{known: true, insert: true, positional: len(clause.GetTargetList()) == 0, count: len(clause.GetValues())}
	use.supplied = targetColumns(clause.GetTargetList())
	for i, value := range clause.GetValues() {
		if !containsDefault(value) {
			continue
		}
		if use.positional {
			use.positions = append(use.positions, i)
		} else if i < len(use.supplied) {
			use.explicit = append(use.explicit, use.supplied[i])
		}
	}
	return use
}

func (use defaultUse) invokes(column string, position int, generated bool) bool {
	if generated || !use.known {
		return true
	}
	if slices.Contains(use.explicit, column) {
		return true
	}
	if !use.insert {
		return false
	}
	if use.positional {
		return position >= use.count || slices.Contains(use.positions, position)
	}
	return !slices.Contains(use.supplied, column)
}

func (column *expressionColumn) setDefault(definition *pg_query.ColumnDef) {
	for _, item := range definition.GetConstraints() {
		constraint := item.GetConstraint()
		if constraint.GetContype() == pg_query.ConstrType_CONSTR_DEFAULT || constraint.GetContype() == pg_query.ConstrType_CONSTR_GENERATED {
			column.defaultExpr = constraint.GetRawExpr()
			column.generated = constraint.GetContype() == pg_query.ConstrType_CONSTR_GENERATED
		}
	}
}

func (w *relationWalk) columnDefaults(name string, request rawRelationRequest, entry *StatementLock, bound *EffectiveLockTimeout) error {
	columns, err := w.relationColumns(name)
	if err != nil {
		return fmt.Errorf("read column defaults of %s: %w", name, err)
	}
	scope := newExpressionScope(w, entry, bound)
	for position, column := range columns {
		if !request.defaults.invokes(column.name, position, column.generated) {
			continue
		}
		if column.defaultUnknown {
			return w.fallback(entry, bound, "unreadable column default of "+name+"."+column.name)
		}
		if column.defaultExpr == nil {
			if err := scope.nullDomainConstraints(column.typeID); err != nil {
				return err
			}
			continue
		}
		if err := w.columnExpression(name, column.defaultExpr, column.typeID, entry, bound); err != nil {
			return err
		}
	}
	return nil
}

func (w *relationWalk) expression(node *pg_query.Node, entry *StatementLock, bound *EffectiveLockTimeout, source string) error {
	if node == nil {
		return nil
	}
	query := &pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: &pg_query.SelectStmt{
		TargetList: []*pg_query.Node{{Node: &pg_query.Node_ResTarget{ResTarget: &pg_query.ResTarget{Val: node}}}},
	}}}
	return w.typedBody(query, entry, bound, source)
}

func (w *relationWalk) columnExpression(name string, expression *pg_query.Node, target uint32, entry *StatementLock, bound *EffectiveLockTimeout) error {
	query := &pg_query.Node{Node: &pg_query.Node_SelectStmt{SelectStmt: &pg_query.SelectStmt{
		TargetList: []*pg_query.Node{{Node: &pg_query.Node_ResTarget{ResTarget: &pg_query.ResTarget{Val: w.effectiveColumnExpression(expression)}}}},
	}}}
	n, ok := treeNamesOf(query)
	return w.statement(statement{node: "SelectStmt", tree: query, text: "column default of " + name, names: n, namesOK: ok, expressionRelation: name, targetType: target}, entry, bound, true)
}

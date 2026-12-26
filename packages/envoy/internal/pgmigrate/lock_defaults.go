package pgmigrate

import (
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type defaultUse struct {
	known, insert, positional bool
	supplied, explicit        []string
	positions                 []int
	count                     int
}

type columnDefault struct {
	column     string
	expression *pg_query.Node
	position   int
	generated  bool
}

func stringNodes(nodes []*pg_query.Node) []string {
	out := make([]string, len(nodes))
	for i, node := range nodes {
		out[i] = node.GetString_().GetSval()
	}
	return out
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
		return position < 0 || position >= use.count || slices.Contains(use.positions, position)
	}
	return !slices.Contains(use.supplied, column)
}

func (w *relationWalk) columnDefaults(name string, request rawRelationRequest, entry *StatementLock, bound *EffectiveLockTimeout) error {
	defaults := w.defaults[name]
	if w.q != nil && !w.created[name] {
		rows, err := w.q.Query(w.ctx, `select a.attname::text, a.attgenerated <> '', pg_get_expr(d.adbin,d.adrelid),
			(select count(*)::int from pg_attribute preceding where preceding.attrelid=a.attrelid and preceding.attnum > 0 and preceding.attnum < a.attnum and not preceding.attisdropped)
			from pg_attrdef d join pg_attribute a on a.attrelid=d.adrelid and a.attnum=d.adnum
			where d.adrelid=to_regclass($1) order by a.attnum`, name)
		if err != nil {
			return fmt.Errorf("read column defaults of %s: %w", name, err)
		}
		type storedDefault struct {
			column, sql string
			generated   bool
			position    int
		}
		stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedDefault, error) {
			var d storedDefault
			err := row.Scan(&d.column, &d.generated, &d.sql, &d.position)
			return d, err
		})
		if err != nil {
			return fmt.Errorf("read column defaults of %s: %w", name, err)
		}
		for _, d := range stored {
			if slices.ContainsFunc(defaults, func(local columnDefault) bool { return local.column == d.column }) ||
				!request.defaults.invokes(d.column, d.position, d.generated) {
				continue
			}
			if err := w.sqlBody("select "+d.sql, entry, bound, "column default of "+name); err != nil {
				return err
			}
		}
	}
	for _, d := range defaults {
		if d.expression == nil {
			continue
		}
		position := d.position
		if position < 0 {
			if w.columnPositions[name] == nil {
				if _, err := w.relationColumns(name); err != nil {
					return err
				}
			}
			if known, ok := w.columnPositions[name][d.column]; ok {
				position = known
			}
		}
		if request.defaults.invokes(d.column, position, d.generated) {
			if err := w.expression(d.expression, entry, bound, "column default of "+name); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *relationWalk) rememberDefaults(s statement) {
	set := func(name string, value columnDefault) {
		list := w.defaults[name]
		for i, prior := range list {
			if prior.column == value.column {
				list[i] = value
				w.defaults[name] = list
				return
			}
		}
		w.defaults[name] = append(list, value)
	}
	if create := s.tree.GetCreateStmt(); create != nil {
		name := relationName(create.GetRelation())
		position := 0
		for _, element := range create.GetTableElts() {
			column := element.GetColumnDef()
			if column == nil {
				continue
			}
			value := columnDefault{column: column.GetColname(), position: position}
			position++
			for _, constraint := range column.GetConstraints() {
				c := constraint.GetConstraint()
				if c.GetContype() == pg_query.ConstrType_CONSTR_DEFAULT || c.GetContype() == pg_query.ConstrType_CONSTR_GENERATED {
					value.expression, value.generated = c.GetRawExpr(), c.GetContype() == pg_query.ConstrType_CONSTR_GENERATED
				}
			}
			set(name, value)
		}
	}
	if alter := s.tree.GetAlterTableStmt(); alter != nil {
		name := relationName(alter.GetRelation())
		for _, node := range alter.GetCmds() {
			cmd := node.GetAlterTableCmd()
			switch cmd.GetSubtype() {
			case pg_query.AlterTableType_AT_ColumnDefault:
				set(name, columnDefault{column: cmd.GetName(), expression: cmd.GetDef(), position: -1})
			case pg_query.AlterTableType_AT_AddColumn:
				column := cmd.GetDef().GetColumnDef()
				if column == nil {
					continue
				}
				value := columnDefault{column: column.GetColname(), position: -1}
				for _, constraint := range column.GetConstraints() {
					c := constraint.GetConstraint()
					if c.GetContype() == pg_query.ConstrType_CONSTR_DEFAULT || c.GetContype() == pg_query.ConstrType_CONSTR_GENERATED {
						value.expression, value.generated = c.GetRawExpr(), c.GetContype() == pg_query.ConstrType_CONSTR_GENERATED
					}
				}
				set(name, value)
			case pg_query.AlterTableType_AT_DropColumn:
				w.defaults[name] = slices.DeleteFunc(w.defaults[name], func(d columnDefault) bool { return d.column == cmd.GetName() })
			}
		}
	}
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

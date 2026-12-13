package sourcetest

import (
	"fmt"
	"regexp"

	pg "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// CopyColumns are the added columns named by R1 and R6. Output aliases are not reads.
var CopyColumns = map[string]bool{
	"rule_project": true, "target_rule_project": true,
	"from_rule_project": true, "to_rule_project": true,
	"source_rule_project": true, "from_source_rule_project": true, "to_source_rule_project": true,
	"check_rule_project": true, "from_check_rule_project": true, "to_check_rule_project": true,
	"rule_projects": true,
}

// rowValue follows whole rows through CTEs, subqueries, record/JSON conversions and aliases.
// Named base fields are safe; an opaque value that still includes the row is not.
type rowValue struct {
	whole  bool
	member bool
	fields map[string]rowValue
}

// InheritedRead identifies one base-table read inside an already verified consumer and gate.
// Query paths distinguish a CTE or FROM subquery from another use of the same relation alias.
type InheritedRead struct {
	Scope, Relation, Clause string
}

type copyReader struct {
	class     map[string]bool
	columns   map[string]map[string]bool
	problems  []string
	inherited map[InheritedRead]bool
	path      string
	clause    string
}
type rowScope map[string]rowValue

// The unqualified star expands local FROM rows, never a correlated outer scope.
const localRows = "\x00local rows"

func containsWholeRow(v rowValue) bool {
	if v.whole {
		return true
	}
	for _, field := range v.fields {
		if containsWholeRow(field) {
			return true
		}
	}
	return false
}

func (r *copyReader) field(v rowValue, name, relation string) rowValue {
	if CopyColumns[name] {
		r.problems = append(r.problems, "reads "+name)
		return rowValue{}
	}
	if name == "inherited" && v.member {
		site := InheritedRead{Scope: r.path, Relation: relation, Clause: r.clause}
		if !r.inherited[site] {
			r.problems = append(r.problems, "reads inherited outside reviewed site "+r.path+" "+r.clause)
		} else {
			r.inherited[site] = false
		}
		return rowValue{}
	}
	if v.fields != nil {
		if field, ok := v.fields[name]; ok {
			return field
		}
	}
	return rowValue{}
}
func (r *copyReader) sink(v rowValue, where string) {
	if containsWholeRow(v) {
		r.problems = append(r.problems, "whole copied row reaches "+where)
	}
}
func columnNames(c *pg.ColumnRef) []string {
	var names []string
	for _, field := range c.GetFields() {
		if field.GetAStar() != nil {
			names = append(names, "*")
		} else {
			names = append(names, field.GetString_().GetSval())
		}
	}
	return names
}
func (r *copyReader) expression(n *pg.Node, scope rowScope, ctes rowScope) rowValue {
	if n == nil {
		return rowValue{}
	}
	switch {
	case n.GetColumnRef() != nil:
		names := columnNames(n.GetColumnRef())
		if len(names) == 0 {
			return rowValue{}
		}
		last := names[len(names)-1]
		if CopyColumns[last] {
			r.problems = append(r.problems, "reads "+last)
			return rowValue{}
		}
		if last == "*" {
			if len(names) > 1 {
				return scope[names[len(names)-2]]
			}
			return scope[localRows]
		}
		if len(names) > 1 {
			return r.field(scope[names[len(names)-2]], last, names[len(names)-2])
		}
		column := false
		for _, relation := range scope {
			if _, known := relation.fields[last]; known {
				column = true
				break
			}
		}
		// PostgreSQL resolves a column before the same-named whole-row relation reference.
		if alias, ok := scope[last]; ok && !column {
			return alias
		}
		// An unqualified column names one FROM item's field; keep that field's shape (whole
		// row, priority_members row, named fields) so a JSON key read from it is still checked.
		v := rowValue{}
		for _, a := range scope {
			f := r.field(a, last, "")
			v.whole = v.whole || f.whole
			v.member = v.member || f.member
			for name, field := range f.fields {
				if v.fields == nil {
					v.fields = map[string]rowValue{}
				}
				v.fields[name] = field
			}
		}
		return v
	case n.GetAExpr() != nil:
		e := n.GetAExpr()
		op := ""
		for _, part := range e.GetName() {
			op += part.GetString_().GetSval()
		}
		left := r.expression(e.GetLexpr(), scope, ctes)
		if (op == "->" || op == "->>") && containsWholeRow(left) {
			if constant := e.GetRexpr().GetAConst(); constant != nil && constant.GetSval() != nil {
				return r.field(left, constant.GetSval().GetSval(), "")
			}
		}
		right := r.expression(e.GetRexpr(), scope, ctes)
		r.sink(left, "operator "+op)
		r.sink(right, "operator "+op)
		return rowValue{whole: containsWholeRow(left) || containsWholeRow(right)}
	case n.GetFuncCall() != nil:
		f := n.GetFuncCall()
		name := ""
		for _, part := range f.GetFuncname() {
			name = part.GetString_().GetSval()
		}
		v := rowValue{}
		for index, arg := range f.GetArgs() {
			a := r.expression(arg, scope, ctes)
			if name == "to_jsonb" || name == "row_to_json" || name == "jsonb_populate_record" {
				if index == 0 {
					v = a
				} else {
					v.whole = v.whole || containsWholeRow(a)
					v.member = v.member || a.member
				}
			} else {
				r.sink(a, "argument of "+name)
				v.whole = v.whole || containsWholeRow(a)
			}
		}
		clauses := r.expressionFields(f.ProtoReflect(), scope, ctes, "args")
		r.sink(clauses, "function clause")
		v.whole = v.whole || containsWholeRow(clauses)
		return v
	case n.GetAIndirection() != nil:
		a := n.GetAIndirection()
		v := r.expression(a.GetArg(), scope, ctes)
		for _, field := range a.GetIndirection() {
			if field.GetString_() != nil {
				v = r.field(v, field.GetString_().GetSval(), "")
			} else {
				r.sink(v, "unreadable field extraction")
			}
		}
		return v
	case n.GetSubLink() != nil:
		v := r.query(n.GetSubLink().GetSubselect(), scope, ctes, r.path+"/sublink")
		out := rowValue{whole: v.whole}
		for _, f := range v.fields {
			out.whole = out.whole || containsWholeRow(f)
		}
		return out
	case n.GetSelectStmt() != nil:
		return r.query(n, scope, ctes, r.path+"/select")
	case n.GetRowExpr() != nil:
		v := rowValue{fields: map[string]rowValue{}}
		for index, arg := range n.GetRowExpr().GetArgs() {
			v.fields[fmt.Sprintf("f%d", index+1)] = r.expression(arg, scope, ctes)
		}
		return v
	case n.GetTypeCast() != nil:
		cast := n.GetTypeCast()
		v := r.expression(cast.GetArg(), scope, ctes)
		for _, name := range cast.GetTypeName().GetNames() {
			if r.class[name.GetString_().GetSval()] {
				v.whole = true
				v.member = v.member || name.GetString_().GetSval() == "priority_members"
			}
		}
		return v
	}
	return r.expressionFields(n.ProtoReflect(), scope, ctes, "")
}

func (r *copyReader) inClause(n *pg.Node, scope, ctes rowScope, clause string) rowValue {
	before := r.clause
	r.clause = clause
	defer func() { r.clause = before }()
	return r.expression(n, scope, ctes)
}

func (r *copyReader) expressionFields(message protoreflect.Message, scope, ctes rowScope, skip protoreflect.Name) rowValue {
	v := rowValue{}
	var descend func(protoreflect.Message)
	descend = func(m protoreflect.Message) {
		if node, ok := m.Interface().(*pg.Node); ok {
			a := r.expression(node, scope, ctes)
			v.whole = v.whole || containsWholeRow(a)
			return
		}
		m.Range(func(f protoreflect.FieldDescriptor, x protoreflect.Value) bool {
			if f.Kind() == protoreflect.MessageKind {
				if f.IsList() {
					l := x.List()
					for i := range l.Len() {
						descend(l.Get(i).Message())
					}
				} else {
					descend(x.Message())
				}
			}
			return true
		})
	}
	message.Range(func(f protoreflect.FieldDescriptor, x protoreflect.Value) bool {
		if f.Name() != skip && f.Kind() == protoreflect.MessageKind {
			if f.IsList() {
				list := x.List()
				for index := range list.Len() {
					descend(list.Get(index).Message())
				}
			} else {
				descend(x.Message())
			}
		}
		return true
	})
	return v
}
func (r *copyReader) table(name string) rowValue {
	value := rowValue{whole: r.class[name], member: name == "priority_members"}
	if columns, known := r.columns[name]; known {
		value.fields = make(map[string]rowValue, len(columns))
		for column := range columns {
			value.fields[column] = rowValue{}
		}
	}
	return value
}

func (r *copyReader) relation(n *pg.Node, scope, ctes rowScope) {
	if n == nil {
		return
	}
	switch {
	case n.GetRangeVar() != nil:
		table := n.GetRangeVar()
		v, ok := ctes[table.GetRelname()]
		if !ok {
			v = r.table(table.GetRelname())
		}
		name := table.GetRelname()
		if table.GetAlias() != nil {
			name = table.GetAlias().GetAliasname()
		}
		scope[name] = v
		local := scope[localRows]
		local.whole = local.whole || v.whole
		local.member = local.member || v.member
		if local.fields == nil {
			local.fields = map[string]rowValue{}
		}
		for field, value := range v.fields {
			local.fields[field] = value
		}
		scope[localRows] = local
	case n.GetRangeSubselect() != nil:
		s := n.GetRangeSubselect()
		v := r.query(s.GetSubquery(), scope, ctes, r.path+"/from:"+s.GetAlias().GetAliasname())
		scope[s.GetAlias().GetAliasname()] = v
		local := scope[localRows]
		local.whole = local.whole || v.whole
		local.member = local.member || v.member
		if local.fields == nil {
			local.fields = map[string]rowValue{}
		}
		for field, value := range v.fields {
			local.fields[field] = value
		}
		scope[localRows] = local
	case n.GetJoinExpr() != nil:
		j := n.GetJoinExpr()
		r.relation(j.GetLarg(), scope, ctes)
		r.relation(j.GetRarg(), scope, ctes)
		r.sink(r.expression(j.GetQuals(), scope, ctes), "join")
	case n.GetRangeFunction() != nil:
		for _, function := range n.GetRangeFunction().GetFunctions() {
			r.sink(r.expression(function, scope, ctes), "FROM function argument")
		}
	}
}
func copyScope(in rowScope) rowScope {
	out := rowScope{}
	for k, v := range in {
		out[k] = v
	}
	return out
}
func (r *copyReader) query(n *pg.Node, outer, known rowScope, path string) rowValue {
	if n == nil {
		return rowValue{}
	}
	beforePath, beforeClause := r.path, r.clause
	r.path, r.clause = path, ""
	defer func() { r.path, r.clause = beforePath, beforeClause }()
	scope, ctes := copyScope(outer), copyScope(known)
	scope[localRows] = rowValue{}
	var with *pg.WithClause
	var target *pg.RangeVar
	var outputs []*pg.Node
	switch {
	case n.GetSelectStmt() != nil:
		with = n.GetSelectStmt().GetWithClause()
	case n.GetUpdateStmt() != nil:
		u := n.GetUpdateStmt()
		with = u.GetWithClause()
		target = u.GetRelation()
		outputs = u.GetReturningList()
	case n.GetDeleteStmt() != nil:
		d := n.GetDeleteStmt()
		with = d.GetWithClause()
		target = d.GetRelation()
		outputs = d.GetReturningList()
	case n.GetInsertStmt() != nil:
		i := n.GetInsertStmt()
		with = i.GetWithClause()
		target = i.GetRelation()
		outputs = i.GetReturningList()
	}
	if with != nil {
		for _, item := range with.GetCtes() {
			c := item.GetCommonTableExpr()
			v := r.query(c.GetCtequery(), scope, ctes, r.path+"/cte:"+c.GetCtename())
			if len(c.GetAliascolnames()) > 0 {
				renamed := map[string]rowValue{} // aliases are applied in select-list order below
				if q := c.GetCtequery().GetSelectStmt(); q != nil {
					for i, column := range c.GetAliascolnames() {
						if i < len(q.GetTargetList()) {
							old := q.GetTargetList()[i].GetResTarget().GetName()
							if old == "" {
								if cr := q.GetTargetList()[i].GetResTarget().GetVal().GetColumnRef(); cr != nil {
									names := columnNames(cr)
									old = names[len(names)-1]
								}
							}
							renamed[column.GetString_().GetSval()] = v.fields[old]
						}
					}
				}
				v.fields = renamed
			}
			ctes[c.GetCtename()] = v
		}
	}
	if target != nil {
		name := target.GetRelname()
		if target.GetAlias() != nil {
			name = target.GetAlias().GetAliasname()
		}
		scope[name] = r.table(target.GetRelname())
		scope[localRows] = scope[name]
	}
	out := rowValue{fields: map[string]rowValue{}}
	project := func(list []*pg.Node, clause string) {
		for _, item := range list {
			t := item.GetResTarget()
			name := t.GetName()
			if cr := t.GetVal().GetColumnRef(); cr != nil && name == "" {
				names := columnNames(cr)
				if len(names) > 0 {
					name = names[len(names)-1]
				}
			}
			v := r.inClause(t.GetVal(), scope, ctes, clause+":"+name)
			if t.GetVal().GetColumnRef() != nil {
				if name == "*" {
					out.whole = out.whole || v.whole
					out.member = out.member || v.member
					for k, field := range v.fields {
						out.fields[k] = field
					}
					continue
				}
			}
			v.whole = v.whole || containsWholeRow(out.fields[name])
			out.fields[name] = v
		}
	}
	if q := n.GetSelectStmt(); q != nil {
		for _, from := range q.GetFromClause() {
			r.relation(from, scope, ctes)
		}
		if q.GetLarg() != nil {
			a := r.query(&pg.Node{Node: &pg.Node_SelectStmt{SelectStmt: q.GetLarg()}}, scope, ctes, r.path+"/left")
			b := r.query(&pg.Node{Node: &pg.Node_SelectStmt{SelectStmt: q.GetRarg()}}, scope, ctes, r.path+"/right")
			a.whole = a.whole || b.whole
			for k, v := range b.fields {
				if v.whole {
					a.fields[k] = v
				}
			}
			return a
		}
		project(q.GetTargetList(), "select")
		r.sink(r.inClause(q.GetWhereClause(), scope, ctes, "where"), "predicate")
		r.sink(r.expression(q.GetHavingClause(), scope, ctes), "having")
		for _, order := range q.GetSortClause() {
			r.sink(r.expression(order, scope, ctes), "order")
		}
		for _, group := range q.GetGroupClause() {
			r.sink(r.expression(group, scope, ctes), "group")
		}
		for _, distinct := range q.GetDistinctClause() {
			r.sink(r.expression(distinct, scope, ctes), "distinct")
		}
		for _, window := range q.GetWindowClause() {
			r.sink(r.expression(window, scope, ctes), "window")
		}
		r.sink(r.expression(q.GetLimitCount(), scope, ctes), "limit")
		r.sink(r.expression(q.GetLimitOffset(), scope, ctes), "offset")
	} else {
		switch {
		case n.GetUpdateStmt() != nil:
			u := n.GetUpdateStmt()
			for _, f := range u.GetFromClause() {
				r.relation(f, scope, ctes)
			}
			r.sink(r.expression(u.GetWhereClause(), scope, ctes), "predicate")
			for _, t := range u.GetTargetList() {
				r.sink(r.expression(t.GetResTarget().GetVal(), scope, ctes), "assignment")
			}
		case n.GetDeleteStmt() != nil:
			d := n.GetDeleteStmt()
			for _, f := range d.GetUsingClause() {
				r.relation(f, scope, ctes)
			}
			r.sink(r.expression(d.GetWhereClause(), scope, ctes), "predicate")
		case n.GetInsertStmt() != nil:
			i := n.GetInsertStmt()
			if conflict := i.GetOnConflictClause(); conflict != nil {
				r.sink(r.expression(conflict.GetWhereClause(), scope, ctes), "conflict predicate")
				for _, target := range conflict.GetTargetList() {
					r.sink(r.expression(target.GetResTarget().GetVal(), scope, ctes), "conflict assignment")
				}
			}
			v := r.query(i.GetSelectStmt(), scope, ctes, r.path+"/insert")
			r.sink(v, "insert input")
			for _, a := range v.fields {
				r.sink(a, "insert input")
			}
		}
		if target != nil {
			name := target.GetRelname()
			if target.GetAlias() != nil {
				name = target.GetAlias().GetAliasname()
			}
			scope[localRows] = scope[name]
		}
		project(outputs, "returning")
	}
	return out
}

// CopyReads fails a copy-column reference, not an output alias, and follows whole rows to
// every sink. The outer list may extract named base fields from an inner whole-row value.
func CopyReads(sql string, class map[string]bool, columns map[string]map[string]bool, inherited []InheritedRead) ([]string, error) {
	tree, err := ParseSQL(sql)
	if err != nil {
		return nil, err
	}
	r := copyReader{class: class, columns: columns, inherited: map[InheritedRead]bool{}}
	for _, site := range inherited {
		if _, duplicate := r.inherited[site]; duplicate {
			return nil, fmt.Errorf("duplicate reviewed inherited read %+v", site)
		}
		r.inherited[site] = true
	}
	WalkSQL(tree.ProtoReflect(), func(message protoreflect.Message) {
		if column, ok := message.Interface().(*pg.ColumnRef); ok {
			fields := columnNames(column)
			if len(fields) > 0 && CopyColumns[fields[len(fields)-1]] {
				r.problems = append(r.problems, "reads "+fields[len(fields)-1])
			}
		}
	})
	for _, stmt := range tree.GetStmts() {
		v := r.query(stmt.GetStmt(), rowScope{}, rowScope{}, "$")
		r.sink(v, "output or RETURNING")
		for _, a := range v.fields {
			r.sink(a, "output or RETURNING")
		}
	}
	for site, unused := range r.inherited {
		if unused {
			r.problems = append(r.problems, "reviewed inherited read absent from "+site.Scope+" "+site.Clause)
		}
	}
	return r.problems, nil
}

var copiedColumnName = regexp.MustCompile(`(?i)\b(?:rule_project|target_rule_project|from_rule_project|to_rule_project|source_rule_project|from_source_rule_project|to_source_rule_project|check_rule_project|from_check_rule_project|to_check_rule_project|rule_projects|inherited)\b`)

// NamesColumn is only a candidate filter; CopyReads resolves references and ignores aliases.
func NamesColumn(sql string) bool { return copiedColumnName.MatchString(sql) }

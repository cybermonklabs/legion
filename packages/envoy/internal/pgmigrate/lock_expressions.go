package pgmigrate

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type expressionScope struct {
	walk      *relationWalk
	relations map[string]string
	types     map[*pg_query.Node]uint32
	entry     *StatementLock
	bound     *EffectiveLockTimeout
}

func (w *relationWalk) implicitExpressions(statement statement, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if w.q == nil {
		return nil
	}
	switch statement.node {
	case "CreateFunctionStmt", "DoStmt", "CreateTrigStmt", "CreateEventTrigStmt", "RuleStmt", "ViewStmt", "CreateStmt":
		return nil
	}
	scope := expressionScope{walk: w, relations: map[string]string{}, types: map[*pg_query.Node]uint32{}, entry: entry, bound: bound}
	if w.rowRelation != "" {
		scope.relations["new"], scope.relations["old"] = w.rowRelation, w.rowRelation
	}
	walk(statement.tree.ProtoReflect(), func(message protoreflect.Message) {
		if relation, ok := message.Interface().(*pg_query.RangeVar); ok {
			key := relation.GetRelname()
			if relation.GetAlias() != nil {
				key = relation.GetAlias().GetAliasname()
			}
			scope.relations[key] = relationName(relation)
		}
	})
	var failure error
	walk(statement.tree.ProtoReflect(), func(message protoreflect.Message) {
		if failure != nil {
			return
		}
		switch node := message.Interface().(type) {
		case *pg_query.A_Expr:
			_, failure = scope.operator(node)
		case *pg_query.TypeCast:
			source, err := scope.typeOf(node.GetArg())
			if err != nil {
				failure = err
				return
			}
			target, err := scope.namedType(node.GetTypeName())
			if err != nil {
				failure = err
				return
			}
			failure = scope.cast(source, target, true)
		case *pg_query.UpdateStmt:
			for _, target := range node.GetTargetList() {
				set := target.GetResTarget()
				failure = scope.assignment(relationName(node.GetRelation()), set.GetName(), set.GetVal())
				if failure != nil {
					return
				}
			}
		case *pg_query.InsertStmt:
			failure = scope.insert(node)
		case *pg_query.SortBy:
			if len(node.GetUseOp()) != 0 {
				_, failure = scope.operator(&pg_query.A_Expr{Name: node.GetUseOp(), Lexpr: node.GetNode(), Rexpr: node.GetNode()})
			}
		case *pg_query.SubLink:
			if len(node.GetOperName()) != 0 {
				query := node.GetSubselect().GetSelectStmt()
				if query == nil || len(query.GetTargetList()) != 1 {
					failure = w.fallback(entry, bound, "unresolved operator subquery in "+firstLine(statement.text))
					return
				}
				_, failure = scope.operator(&pg_query.A_Expr{Name: node.GetOperName(), Lexpr: node.GetTestexpr(), Rexpr: query.GetTargetList()[0].GetResTarget().GetVal()})
			}
		case *pg_query.A_Indirection:
			typeID, err := scope.typeOf(node.GetArg())
			if err != nil {
				failure = err
				return
			}
			if typeID != 0 {
				failure = scope.typeSupport(typeID, "typsubscript")
			}
		}
	})
	return failure
}

func (s *expressionScope) insert(insert *pg_query.InsertStmt) error {
	query := insert.GetSelectStmt().GetSelectStmt()
	if query == nil {
		return nil
	}
	columns := targetColumns(insert.GetCols())
	if len(columns) == 0 {
		rows, err := s.walk.q.Query(s.walk.ctx, `select attname::text from pg_attribute where attrelid=to_regclass($1) and attnum>0 and not attisdropped order by attnum`, relationName(insert.GetRelation()))
		if err != nil {
			return err
		}
		columns, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
	}
	values := make([][]*pg_query.Node, 0, len(query.GetValuesLists())+1)
	for _, row := range query.GetValuesLists() {
		values = append(values, row.GetList().GetItems())
	}
	if len(values) == 0 && len(query.GetTargetList()) != 0 {
		row := make([]*pg_query.Node, len(query.GetTargetList()))
		for i, target := range query.GetTargetList() {
			row[i] = target.GetResTarget().GetVal()
		}
		values = append(values, row)
	}
	for _, row := range values {
		for i, value := range row {
			if i >= len(columns) {
				break
			}
			if err := s.assignment(relationName(insert.GetRelation()), columns[i], value); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *expressionScope) namedType(node *pg_query.TypeName) (uint32, error) {
	if node == nil {
		return 0, nil
	}
	name := identifierName(names(node.GetNames()))
	if len(node.GetArrayBounds()) != 0 {
		name += "[]"
	}
	var oid uint32
	err := s.walk.q.QueryRow(s.walk.ctx, `select coalesce(to_regtype($1)::oid,0)`, name).Scan(&oid)
	return oid, err
}

func (s *expressionScope) columnType(relation, column string) (uint32, error) {
	if relation == "" || column == "" {
		return 0, nil
	}
	var oid uint32
	err := s.walk.q.QueryRow(s.walk.ctx, `select coalesce((select atttypid from pg_attribute where attrelid=to_regclass($1) and attname=$2 and attnum>0 and not attisdropped),0)`, relation, column).Scan(&oid)
	return oid, err
}

func (s *expressionScope) typeOf(node *pg_query.Node) (uint32, error) {
	if node == nil {
		return 0, nil
	}
	if oid, ok := s.types[node]; ok {
		return oid, nil
	}
	var oid uint32
	var err error
	switch {
	case node.GetAConst() != nil:
		constant := node.GetAConst()
		switch {
		case constant.GetIval() != nil:
			oid = 23
		case constant.GetBoolval() != nil:
			oid = 16
		case constant.GetFval() != nil:
			if _, parseErr := strconv.ParseInt(constant.GetFval().GetFval(), 10, 64); parseErr == nil {
				oid = 20
			} else {
				oid = 1700
			}
		case constant.GetSval() != nil || constant.GetIsnull():
			oid = 705
		}
	case node.GetTypeCast() != nil:
		oid, err = s.namedType(node.GetTypeCast().GetTypeName())
	case node.GetColumnRef() != nil:
		parts := names(node.GetColumnRef().GetFields())
		if len(parts) > 1 {
			oid, err = s.columnType(s.relations[parts[len(parts)-2]], parts[len(parts)-1])
		} else if len(parts) == 1 {
			for _, relation := range s.relations {
				candidate, readErr := s.columnType(relation, parts[0])
				if readErr != nil {
					return 0, readErr
				}
				if candidate != 0 {
					if oid != 0 && oid != candidate {
						return 0, nil
					}
					oid = candidate
				}
			}
		}
	case node.GetAExpr() != nil:
		oid, err = s.operator(node.GetAExpr())
	case node.GetFuncCall() != nil:
		call := node.GetFuncCall()
		name := names(call.GetFuncname())
		if len(name) == 0 {
			return 0, nil
		}
		var schema *string
		if len(name) > 1 {
			schema = &name[len(name)-2]
		}
		rows, queryErr := s.walk.q.Query(s.walk.ctx, `select distinct prorettype from pg_proc p join pg_namespace n on n.oid=p.pronamespace where p.proname=$1
			and (($2::text is null and pg_function_is_visible(p.oid)) or n.nspname=$2)
			and $3>=p.pronargs-p.pronargdefaults-case when p.provariadic<>0 then 1 else 0 end and ($3<=p.pronargs or p.provariadic<>0)`, name[len(name)-1], schema, len(call.GetArgs()))
		if queryErr != nil {
			return 0, queryErr
		}
		types, queryErr := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if queryErr != nil {
			return 0, queryErr
		}
		if len(types) == 1 {
			oid = types[0]
		}
	case node.GetAArrayExpr() != nil:
		items := node.GetAArrayExpr().GetElements()
		if len(items) > 0 {
			element, readErr := s.typeOf(items[0])
			if readErr != nil {
				return 0, readErr
			}
			if element != 0 {
				err = s.walk.q.QueryRow(s.walk.ctx, `select typarray from pg_type where oid=$1`, element).Scan(&oid)
			}
		}
	}
	if err == nil {
		s.types[node] = oid
	}
	return oid, err
}

func (s *expressionScope) assignment(relation, column string, value *pg_query.Node) error {
	if value == nil || value.GetSetToDefault() != nil {
		return nil
	}
	source, err := s.typeOf(value)
	if err != nil {
		return err
	}
	target, err := s.columnType(relation, column)
	if err != nil {
		return err
	}
	return s.cast(source, target, false)
}

func (s *expressionScope) operator(node *pg_query.A_Expr) (uint32, error) {
	name := names(node.GetName())
	if len(name) == 0 {
		return 0, nil
	}
	if node.GetKind() == pg_query.A_Expr_Kind_AEXPR_BETWEEN || node.GetKind() == pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN ||
		node.GetKind() == pg_query.A_Expr_Kind_AEXPR_BETWEEN_SYM || node.GetKind() == pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN_SYM {
		for _, operator := range []string{">=", "<="} {
			for _, argument := range node.GetRexpr().GetList().GetItems() {
				if _, err := s.operator(&pg_query.A_Expr{Name: []*pg_query.Node{{Node: &pg_query.Node_String_{String_: &pg_query.String{Sval: operator}}}}, Lexpr: node.GetLexpr(), Rexpr: argument}); err != nil {
					return 0, err
				}
			}
		}
		return 16, nil
	}
	var schema *string
	if len(name) > 1 {
		schema = &name[len(name)-2]
	}
	left, err := s.typeOf(node.GetLexpr())
	if err != nil {
		return 0, err
	}
	rightNode := node.GetRexpr()
	if list := rightNode.GetList(); list != nil && len(list.GetItems()) > 0 {
		rightNode = list.GetItems()[0]
	}
	right, err := s.typeOf(rightNode)
	if err != nil {
		return 0, err
	}
	if node.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP_ANY || node.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP_ALL {
		if right != 0 {
			if err := s.walk.q.QueryRow(s.walk.ctx, `select typelem from pg_type where oid=$1`, right).Scan(&right); err != nil {
				return 0, err
			}
		}
	}
	if left == 705 && right != 0 && right != 705 {
		left = right
	}
	if right == 705 && left != 0 && left != 705 {
		right = left
	}
	rows, err := s.walk.q.Query(s.walk.ctx, `select o.oprcode::oid::text,o.oprleft,o.oprright,o.oprresult,n.nspname='pg_catalog'
		from pg_operator o join pg_namespace n on n.oid=o.oprnamespace where o.oprname=$1
		and (($2::text is null and pg_operator_is_visible(o.oid)) or n.nspname=$2)
		and ((o.oprleft=0)=$3) and o.oprcode<>0 order by o.oid`, name[len(name)-1], schema, node.GetLexpr() == nil)
	if err != nil {
		return 0, fmt.Errorf("resolve operator %s: %w", strings.Join(name, "."), err)
	}
	type candidate struct {
		id                  string
		left, right, result uint32
		builtin             bool
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.id, &c.left, &c.right, &c.result, &c.builtin)
		return c, err
	})
	if err != nil {
		return 0, err
	}
	exact := slices.IndexFunc(candidates, func(c candidate) bool {
		return (left != 0 || node.GetLexpr() == nil) && right != 0 && c.left == left && c.right == right
	})
	if exact >= 0 {
		candidates = candidates[exact : exact+1]
	}
	var result uint32
	matched := false
	for _, c := range candidates {
		if exact < 0 {
			compatible, readErr := s.implicitCastable(left, c.left)
			if readErr != nil {
				return 0, readErr
			}
			if !compatible {
				continue
			}
			compatible, readErr = s.implicitCastable(right, c.right)
			if readErr != nil {
				return 0, readErr
			}
			if !compatible {
				continue
			}
		}
		matched = true
		if result == 0 {
			result = c.result
		} else if result != c.result {
			result = 705
		}
		if err := s.cast(left, c.left, false); err != nil {
			return 0, err
		}
		if err := s.cast(right, c.right, false); err != nil {
			return 0, err
		}
		if !c.builtin {
			if err := s.walk.functionOID(c.id, s.entry, s.bound); err != nil {
				return 0, err
			}
		}
	}
	if !matched {
		return 0, s.walk.fallback(s.entry, s.bound, "unresolved operator "+strings.Join(name, "."))
	}
	return result, nil
}

func (s *expressionScope) implicitCastable(source, target uint32) (bool, error) {
	if source == 0 || source == 705 || target == 0 || source == target {
		return true, nil
	}
	var ok bool
	err := s.walk.q.QueryRow(s.walk.ctx, `select exists(select from pg_cast where castsource=$1 and casttarget=$2 and castcontext='i')
		or exists(select from pg_type where oid=$2 and typtype='p') or exists(select from pg_type where oid=$1 and typbasetype=$2)`, source, target).Scan(&ok)
	return ok, err
}

func (s *expressionScope) cast(source, target uint32, explicit bool) error {
	if target == 0 {
		return nil
	}
	if source == 705 {
		if err := s.typeSupport(target, "typinput"); err != nil {
			return err
		}
		return s.domainConstraints(target)
	}
	rows, err := s.walk.q.Query(s.walk.ctx, `select c.castfunc::oid::text,c.castmethod::text from pg_cast c
		where ($1::oid=0 or c.castsource=$1) and c.casttarget=$2 and ($3 or c.castcontext in ('a','i'))`, source, target, explicit)
	if err != nil {
		return err
	}
	type cast struct {
		id, method string
	}
	casts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (cast, error) {
		var c cast
		err := row.Scan(&c.id, &c.method)
		return c, err
	})
	if err != nil {
		return err
	}
	for _, c := range casts {
		if c.method == "f" {
			if err := s.walk.functionOID(c.id, s.entry, s.bound); err != nil {
				return err
			}
		}
		if c.method == "i" {
			if err := s.typeSupport(source, "typoutput"); err != nil {
				return err
			}
			if err := s.typeSupport(target, "typinput"); err != nil {
				return err
			}
		}
	}
	if len(casts) == 0 && source != target {
		if err := s.typeSupport(source, "typoutput"); err != nil {
			return err
		}
		if err := s.typeSupport(target, "typinput"); err != nil {
			return err
		}
	}
	return s.domainConstraints(target)
}

func (s *expressionScope) typeSupport(oid uint32, column string) error {
	if oid == 0 {
		return nil
	}
	var id string
	if err := s.walk.q.QueryRow(s.walk.ctx, `select `+column+`::oid::text from pg_type where oid=$1`, oid).Scan(&id); err != nil {
		return err
	}
	return s.walk.functionOID(id, s.entry, s.bound)
}

func (s *expressionScope) domainConstraints(oid uint32) error {
	rows, err := s.walk.q.Query(s.walk.ctx, `select pg_get_expr(conbin,0) from pg_constraint where contypid=$1 and contype='c'`, oid)
	if err != nil {
		return err
	}
	expressions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, expression := range expressions {
		if err := s.walk.sqlBody("select "+expression, s.entry, s.bound, "domain constraint"); err != nil {
			return err
		}
	}
	return nil
}

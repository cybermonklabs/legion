package pgmigrate

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

type expressionScope struct {
	walk     *relationWalk
	parent   *expressionScope
	bindings map[string]expressionRelation
	order    []string
	ctes     map[string][]expressionColumn
	catalog  *expressionCatalog
	types    map[*pg_query.Node]uint32
	entry    *StatementLock
	bound    *EffectiveLockTimeout
}

func (w *relationWalk) implicitExpressions(statement statement, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if w.q == nil {
		return nil
	}
	switch statement.node {
	case "CreateFunctionStmt", "DoStmt", "CreateTrigStmt", "CreateEventTrigStmt", "RuleStmt", "ViewStmt", "CreateStmt":
		return nil
	}
	scope := newExpressionScope(w, entry, bound)
	if w.rowRelation != "" {
		columns, err := scope.relationColumns(w.rowRelation)
		if err != nil {
			return err
		}
		scope.bind("new", columns)
		scope.bindings["old"] = expressionRelation{columns: columns}
	}
	return scope.visit(statement.tree)
}

func (s *expressionScope) insert(insert *pg_query.InsertStmt) error {
	query := insert.GetSelectStmt().GetSelectStmt()
	if query == nil {
		return nil
	}
	source := s.child()
	columns, err := source.query(insert.GetSelectStmt())
	if err != nil {
		return err
	}
	targets := targetColumns(insert.GetCols())
	if len(targets) == 0 {
		stored, err := s.relationColumns(relationName(insert.GetRelation()))
		if err != nil {
			return err
		}
		for _, column := range stored {
			targets = append(targets, column.name)
		}
	}
	for i, column := range columns {
		if i >= len(targets) {
			break
		}
		target, err := s.columnType(relationName(insert.GetRelation()), targets[i])
		if err != nil {
			return err
		}
		if err := s.cast(column.typeID, target, false); err != nil {
			return err
		}
	}
	if conflict := insert.GetOnConflictClause(); conflict != nil {
		if err := s.from(&pg_query.Node{Node: &pg_query.Node_RangeVar{RangeVar: insert.GetRelation()}}); err != nil {
			return err
		}
		for _, target := range conflict.GetTargetList() {
			set := target.GetResTarget()
			if err := s.assignment(relationName(insert.GetRelation()), set.GetName(), set.GetVal()); err != nil {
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
	if oid, ok := s.catalog.named[name]; ok {
		return oid, nil
	}
	var oid uint32
	err := s.walk.q.QueryRow(s.walk.ctx, `select coalesce(to_regtype($1)::oid,0)`, name).Scan(&oid)
	if err == nil {
		s.catalog.named[name] = oid
	}
	return oid, err
}

func (s *expressionScope) columnType(relation, column string) (uint32, error) {
	columns, err := s.relationColumns(relation)
	if err != nil {
		return 0, err
	}
	for _, candidate := range columns {
		if candidate.name == column {
			return candidate.typeID, nil
		}
	}
	return 0, nil
}

func (s *expressionScope) typeOf(node *pg_query.Node) (uint32, error) {
	if node == nil {
		return 0, nil
	}
	if node.GetParamRef() != nil {
		return s.catalog.parameters[node.GetParamRef().GetNumber()], nil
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
		default:
			oid = 705
		}
	case node.GetTypeCast() != nil:
		oid, err = s.namedType(node.GetTypeCast().GetTypeName())
		if argument := node.GetTypeCast().GetArg().GetParamRef(); argument != nil && err == nil {
			s.catalog.parameters[argument.GetNumber()] = oid
		}
	case node.GetColumnRef() != nil:
		oid, err = s.column(names(node.GetColumnRef().GetFields()))
	case node.GetAExpr() != nil:
		oid, err = s.operator(node.GetAExpr())
	case node.GetFuncCall() != nil:
		oid, err = s.functionType(node.GetFuncCall())
	case node.GetAArrayExpr() != nil:
		var element uint32
		element, err = s.commonType(node.GetAArrayExpr().GetElements())
		if err == nil && element != 0 {
			var info expressionType
			info, err = s.typeInfo(element)
			oid = info.array
		}
	case node.GetCoalesceExpr() != nil:
		oid, err = s.commonType(node.GetCoalesceExpr().GetArgs())
	case node.GetMinMaxExpr() != nil:
		oid, err = s.commonType(node.GetMinMaxExpr().GetArgs())
	case node.GetCaseExpr() != nil:
		caseExpr := node.GetCaseExpr()
		values := make([]*pg_query.Node, 0, len(caseExpr.GetArgs())+1)
		values = append(values, caseExpr.GetDefresult())
		for _, item := range caseExpr.GetArgs() {
			values = append(values, item.GetCaseWhen().GetResult())
		}
		oid, err = s.commonType(values)
	case node.GetCollateClause() != nil:
		oid, err = s.typeOf(node.GetCollateClause().GetArg())
	case node.GetBoolExpr() != nil || node.GetNullTest() != nil || node.GetBooleanTest() != nil:
		oid = 16
	case node.GetSubLink() != nil:
		link := node.GetSubLink()
		if link.GetSubLinkType() == pg_query.SubLinkType_EXISTS_SUBLINK || link.GetSubLinkType() == pg_query.SubLinkType_ANY_SUBLINK || link.GetSubLinkType() == pg_query.SubLinkType_ALL_SUBLINK {
			oid = 16
		} else {
			var columns []expressionColumn
			columns, err = s.child().query(link.GetSubselect())
			if len(columns) == 1 {
				oid = columns[0].typeID
				if link.GetSubLinkType() == pg_query.SubLinkType_ARRAY_SUBLINK {
					var info expressionType
					info, err = s.typeInfo(oid)
					oid = info.array
				}
			}
		}
	case node.GetAIndirection() != nil:
		oid, err = s.typeOf(node.GetAIndirection().GetArg())
		if err == nil && oid != 0 {
			var info expressionType
			info, err = s.typeInfo(oid)
			if info.element != 0 {
				oid = info.element
			}
		}
	}
	if err == nil && oid != 0 {
		s.types[node] = oid
	}
	return oid, err
}

func (s *expressionScope) commonType(nodes []*pg_query.Node) (uint32, error) {
	var result uint32
	for _, node := range nodes {
		typeID, err := s.typeOf(node)
		if err != nil {
			return 0, err
		}
		if typeID == 0 || typeID == 705 {
			continue
		}
		if result == 0 {
			result = typeID
			continue
		}
		if result != typeID {
			forward, err := s.implicitCastable(result, typeID)
			if err != nil {
				return 0, err
			}
			backward, err := s.implicitCastable(typeID, result)
			if err != nil {
				return 0, err
			}
			if forward && !backward {
				result = typeID
			}
		}
	}
	if result == 0 {
		result = 25
	}
	return result, nil
}

func (s *expressionScope) functionType(call *pg_query.FuncCall) (uint32, error) {
	name := names(call.GetFuncname())
	if len(name) == 0 {
		return 0, nil
	}
	arguments := make([]uint32, len(call.GetArgs()))
	for i, argument := range call.GetArgs() {
		typeID, err := s.typeOf(argument)
		if err != nil {
			return 0, err
		}
		arguments[i] = typeID
	}
	var schema *string
	if len(name) > 1 {
		schema = &name[len(name)-2]
	}
	rows, err := s.walk.q.Query(s.walk.ctx, `select p.prorettype,p.proargtypes::oid[],p.provariadic from pg_proc p
		join pg_namespace n on n.oid=p.pronamespace where p.proname=$1
		and (($2::text is null and pg_function_is_visible(p.oid)) or n.nspname=$2)
		and $3>=p.pronargs-p.pronargdefaults-case when p.provariadic<>0 then 1 else 0 end and ($3<=p.pronargs or p.provariadic<>0)`, name[len(name)-1], schema, len(arguments))
	if err != nil {
		return 0, err
	}
	type function struct {
		result    uint32
		arguments []uint32
		variadic  uint32
	}
	functions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (function, error) {
		var f function
		err := row.Scan(&f.result, &f.arguments, &f.variadic)
		return f, err
	})
	if err != nil {
		return 0, err
	}
	best := -1
	var result uint32
	for _, f := range functions {
		score := 0
		compatible := true
		for i, argument := range arguments {
			target := f.variadic
			if i < len(f.arguments) {
				target = f.arguments[i]
			}
			if argument == target {
				score++
				continue
			}
			ok, err := s.implicitCastable(argument, target)
			if err != nil {
				return 0, err
			}
			if !ok {
				compatible = false
				break
			}
		}
		if !compatible || score < best {
			continue
		}
		returned := f.result
		if returned == 2283 || returned == 2776 || returned == 5077 || returned == 3831 {
			if len(arguments) > 0 {
				returned = arguments[0]
				info, err := s.typeInfo(returned)
				if err != nil {
					return 0, err
				}
				if info.element != 0 {
					returned = info.element
				}
			}
			if len(arguments) > 0 && returned == arguments[0] && f.result == 2283 {
				var subtype uint32
				if err := s.walk.q.QueryRow(s.walk.ctx, `select coalesce((select rngsubtype from pg_range where rngtypid=$1),0)`, arguments[0]).Scan(&subtype); err != nil {
					return 0, err
				}
				if subtype != 0 {
					returned = subtype
				}
			}
		} else if returned == 2277 || returned == 5078 {
			if len(arguments) > 0 {
				info, err := s.typeInfo(arguments[0])
				if err != nil {
					return 0, err
				}
				returned = info.array
			}
		}
		if score > best {
			best, result = score, returned
		} else if result != returned {
			result = 0
		}
	}
	return result, nil
}

func (s *expressionScope) assignment(relation, column string, value *pg_query.Node) error {
	if value == nil || value.GetSetToDefault() != nil {
		return nil
	}
	if err := s.visit(value); err != nil {
		return err
	}
	source, err := s.typeOf(value)
	if err != nil {
		return err
	}
	target, err := s.columnType(relation, column)
	if err != nil {
		return err
	}
	if source == 0 && value.GetParamRef() != nil {
		s.catalog.parameters[value.GetParamRef().GetNumber()] = target
		source = target
	}
	return s.cast(source, target, false)
}

func (s *expressionScope) operator(node *pg_query.A_Expr) (uint32, error) {
	if s.catalog.visited[node] {
		return s.catalog.operators[node], nil
	}
	if err := s.visit(node.GetLexpr()); err != nil {
		return 0, err
	}
	if err := s.visit(node.GetRexpr()); err != nil {
		return 0, err
	}
	if node.GetKind() == pg_query.A_Expr_Kind_AEXPR_BETWEEN || node.GetKind() == pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN ||
		node.GetKind() == pg_query.A_Expr_Kind_AEXPR_BETWEEN_SYM || node.GetKind() == pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN_SYM {
		for _, operator := range []string{">=", "<="} {
			for _, argument := range node.GetRexpr().GetList().GetItems() {
				if err := s.operatorTypes(pgx.Identifier{operator}, node.GetLexpr(), argument, 0); err != nil {
					return 0, err
				}
			}
		}
		s.catalog.visited[node], s.catalog.operators[node] = true, 16
		return 16, nil
	}
	name := names(node.GetName())
	if len(name) == 0 {
		return 0, nil
	}
	right := node.GetRexpr()
	if list := right.GetList(); list != nil && len(list.GetItems()) > 0 {
		right = list.GetItems()[0]
	}
	rightType, err := s.typeOf(right)
	if err != nil {
		return 0, err
	}
	if node.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP_ANY || node.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP_ALL {
		info, err := s.typeInfo(rightType)
		if err != nil {
			return 0, err
		}
		rightType = info.element
	}
	result, err := s.resolveOperator(name, node.GetLexpr(), right, rightType)
	if err == nil {
		s.catalog.visited[node], s.catalog.operators[node] = true, result
	}
	return result, err
}

func (s *expressionScope) operatorTypes(name pgx.Identifier, left, right *pg_query.Node, rightType uint32) error {
	_, err := s.resolveOperator(name, left, right, rightType)
	return err
}

type expressionOperator struct {
	id                            string
	left, right, result           uint32
	builtin                       bool
	leftCategory, rightCategory   string
	leftPreferred, rightPreferred bool
}

type expressionOperatorKey struct {
	name        string
	left, right uint32
	unary       bool
}

func (s *expressionScope) resolveOperator(name pgx.Identifier, leftNode, rightNode *pg_query.Node, right uint32) (uint32, error) {
	left, err := s.typeOf(leftNode)
	if err != nil {
		return 0, err
	}
	if right == 0 {
		right, err = s.typeOf(rightNode)
		if err != nil {
			return 0, err
		}
	}
	var schema *string
	if len(name) > 1 {
		schema = &name[len(name)-2]
	}
	key := expressionOperatorKey{name: strings.Join(name, "."), left: left, right: right, unary: leftNode == nil}
	candidates, cached := s.catalog.candidates[key]
	if !cached {
		rows, err := s.walk.q.Query(s.walk.ctx, `select o.oprcode::oid::text,o.oprleft,o.oprright,o.oprresult,n.nspname='pg_catalog',
			coalesce(l.typcategory::text,''),r.typcategory::text,coalesce(l.typispreferred,false),r.typispreferred
			from pg_operator o join pg_namespace n on n.oid=o.oprnamespace
			left join pg_type l on l.oid=o.oprleft join pg_type r on r.oid=o.oprright
			where o.oprname=$1 and (($2::text is null and pg_operator_is_visible(o.oid)) or n.nspname=$2)
			and ((o.oprleft=0)=$3) and o.oprcode<>0
			and ($4::oid in (0,705) or o.oprleft=$4 or l.typtype='p' or exists(select from pg_cast where castsource=$4 and casttarget=o.oprleft and castcontext='i') or exists(select from pg_type where oid=$4 and typbasetype=o.oprleft))
			and ($5::oid in (0,705) or o.oprright=$5 or r.typtype='p' or exists(select from pg_cast where castsource=$5 and casttarget=o.oprright and castcontext='i') or exists(select from pg_type where oid=$5 and typbasetype=o.oprright))
			order by o.oid`, name[len(name)-1], schema, leftNode == nil, left, right)
		if err != nil {
			return 0, fmt.Errorf("resolve operator %s: %w", strings.Join(name, "."), err)
		}
		candidates, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (expressionOperator, error) {
			var c expressionOperator
			err := row.Scan(&c.id, &c.left, &c.right, &c.result, &c.builtin, &c.leftCategory, &c.rightCategory, &c.leftPreferred, &c.rightPreferred)
			return c, err
		})
		if err != nil {
			return 0, err
		}
		s.catalog.candidates[key] = candidates
	}
	candidates = slices.Clone(candidates)
	exactLeft, exactRight := left, right
	if (left == 0 || left == 705) && right != 0 && right != 705 {
		exactLeft = right
	}
	if (right == 0 || right == 705) && left != 0 && left != 705 {
		exactRight = left
	}
	exact := slices.IndexFunc(candidates, func(c expressionOperator) bool {
		return exactRight != 0 && exactRight != 705 && c.left == exactLeft && c.right == exactRight
	})
	if exact >= 0 {
		candidates = candidates[exact : exact+1]
	} else {
		best := -1
		for _, c := range candidates {
			score := 0
			if left != 0 && left != 705 && c.left == left {
				score++
			}
			if right != 0 && right != 705 && c.right == right {
				score++
			}
			best = max(best, score)
		}
		candidates = slices.DeleteFunc(candidates, func(c expressionOperator) bool {
			score := 0
			if left != 0 && left != 705 && c.left == left {
				score++
			}
			if right != 0 && right != 705 && c.right == right {
				score++
			}
			return score < best
		})
		for _, leftSide := range []bool{true, false} {
			operand := right
			if leftSide {
				operand = left
			}
			if operand != 0 && operand != 705 {
				continue
			}
			category := ""
			for _, c := range candidates {
				current := c.rightCategory
				if leftSide {
					current = c.leftCategory
				}
				if current == "S" {
					category = "S"
					break
				}
				if category == "" {
					category = current
				} else if category != current {
					category = "?"
				}
			}
			if category != "?" {
				candidates = slices.DeleteFunc(candidates, func(c expressionOperator) bool {
					if leftSide {
						return c.leftCategory != category
					}
					return c.rightCategory != category
				})
			}
			preferred := slices.ContainsFunc(candidates, func(c expressionOperator) bool {
				if leftSide {
					return c.leftPreferred
				}
				return c.rightPreferred
			})
			if preferred {
				candidates = slices.DeleteFunc(candidates, func(c expressionOperator) bool {
					if leftSide {
						return !c.leftPreferred
					}
					return !c.rightPreferred
				})
			}
		}
	}
	if len(candidates) == 0 {
		return 0, s.walk.fallback(s.entry, s.bound, "unresolved operator "+strings.Join(name, "."))
	}
	if len(candidates) > 1 && slices.ContainsFunc(candidates, func(c expressionOperator) bool { return !c.builtin }) {
		return 0, s.walk.fallback(s.entry, s.bound, "ambiguous executable operator "+strings.Join(name, "."))
	}
	result := candidates[0].result
	for _, c := range candidates {
		if leftNode != nil && (left == 0 || left == 705) && leftNode.GetParamRef() != nil {
			s.catalog.parameters[leftNode.GetParamRef().GetNumber()] = c.left
		}
		if rightNode != nil && (right == 0 || right == 705) && rightNode.GetParamRef() != nil {
			s.catalog.parameters[rightNode.GetParamRef().GetNumber()] = c.right
		}
		if left != 0 && left != 705 {
			if err := s.cast(left, c.left, false); err != nil {
				return 0, err
			}
		} else if leftNode != nil {
			if err := s.typeSupport(c.left, "typinput"); err != nil {
				return 0, err
			}
		}
		if right != 0 && right != 705 {
			if err := s.cast(right, c.right, false); err != nil {
				return 0, err
			}
		} else {
			if err := s.typeSupport(c.right, "typinput"); err != nil {
				return 0, err
			}
		}
		if !c.builtin && !s.catalog.executed[c.id] {
			s.catalog.executed[c.id] = true
			if err := s.walk.functionOID(c.id, s.entry, s.bound); err != nil {
				return 0, err
			}
		}
		if result != c.result {
			result = 0
		}
	}
	return result, nil
}

func (s *expressionScope) implicitCastable(source, target uint32) (bool, error) {
	if source == 0 || source == 705 || target == 0 || source == target {
		return true, nil
	}
	info, err := s.typeInfo(target)
	if err != nil {
		return false, err
	}
	if info.category == "P" {
		return true, nil
	}
	var ok bool
	err = s.walk.q.QueryRow(s.walk.ctx, `select exists(select from pg_cast where castsource=$1 and casttarget=$2 and castcontext='i')
		or exists(select from pg_type where oid=$1 and typbasetype=$2)`, source, target).Scan(&ok)
	return ok, err
}

func (s *expressionScope) cast(source, target uint32, explicit bool) error {
	if target == 0 {
		return nil
	}
	if source == target {
		return s.domainConstraints(target)
	}
	if source == 705 {
		if err := s.typeSupport(target, "typinput"); err != nil {
			return err
		}
		return s.domainConstraints(target)
	}
	if source == 0 {
		var custom bool
		if err := s.walk.q.QueryRow(s.walk.ctx, `select exists(select from pg_cast c join pg_proc p on p.oid=c.castfunc join pg_namespace n on n.oid=p.pronamespace
			where c.casttarget=$1 and ($2 or c.castcontext in ('a','i')) and n.nspname <> 'pg_catalog')`, target, explicit).Scan(&custom); err != nil {
			return err
		}
		if custom {
			return s.walk.fallback(s.entry, s.bound, "unresolved source type for executable cast to "+strconv.FormatUint(uint64(target), 10))
		}
		return s.domainConstraints(target)
	}
	rows, err := s.walk.q.Query(s.walk.ctx, `select c.castfunc::oid::text,c.castmethod::text from pg_cast c
		where c.castsource=$1 and c.casttarget=$2 and ($3 or c.castcontext in ('a','i'))`, source, target, explicit)
	if err != nil {
		return err
	}
	type cast struct{ id, method string }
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
	if len(casts) == 0 {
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
	info, err := s.typeInfo(oid)
	if err != nil {
		return err
	}
	id := info.input
	if column == "typoutput" {
		id = info.output
	}
	if column == "typsubscript" {
		id = info.subscript
	}
	if id == "" || id == "0" || s.catalog.executed[id] {
		return nil
	}
	s.catalog.executed[id] = true
	return s.walk.functionOID(id, s.entry, s.bound)
}

func (s *expressionScope) domainConstraints(oid uint32) error {
	info, err := s.typeInfo(oid)
	if err != nil || info.base == 0 {
		return err
	}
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

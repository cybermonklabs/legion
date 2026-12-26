package pgmigrate

import (
	"fmt"
	"maps"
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

func expressionStatement(s statement) bool {
	switch s.node {
	case "CreateFunctionStmt", "DoStmt", "CreateTrigStmt", "CreateEventTrigStmt", "RuleStmt", "ViewStmt", "CreateStmt":
		return false
	case "CreateTableAsStmt":
		return !s.tree.GetCreateTableAsStmt().GetInto().GetSkipData()
	case "ExplainStmt":
		return explainExecutes(s.tree.GetExplainStmt())
	}
	return true
}

func explainExecutes(node *pg_query.ExplainStmt) bool {
	for _, item := range node.GetOptions() {
		if def := item.GetDefElem(); def.GetDefname() == "analyze" {
			if def.GetArg() == nil {
				return true
			}
			if b := def.GetArg().GetBoolean(); b != nil {
				return b.GetBoolval()
			}
			if s := def.GetArg().GetString_(); s != nil {
				return !strings.EqualFold(s.GetSval(), "false") && !strings.EqualFold(s.GetSval(), "off") && s.GetSval() != "0"
			}
			if n := def.GetArg().GetInteger(); n != nil {
				return n.GetIval() != 0
			}
			return true
		}
	}
	return false
}

func multiArrayUnnest(call *pg_query.FuncCall) bool {
	return len(call.GetFuncname()) == 1 && call.GetFuncname()[0].GetString_().GetSval() == "unnest" &&
		len(call.GetArgs()) > 1 && len(call.GetAggOrder()) == 0 && call.GetAggFilter() == nil && call.GetOver() == nil &&
		!call.GetAggStar() && !call.GetAggDistinct() && !call.GetFuncVariadic()
}

func (w *relationWalk) implicitExpressions(statement statement, calls []functionCall, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if w.q == nil || !expressionStatement(statement) {
		return nil
	}
	scope := newExpressionScope(w, entry, bound)
	if w.rowRelation != "" {
		columns, err := scope.relationColumns(w.rowRelation)
		if err != nil {
			return err
		}
		scope.bindings["new"] = expressionRelation{columns: columns}
		scope.bindings["old"] = expressionRelation{columns: columns}
	}
	if statement.expressionRelation != "" {
		columns, err := scope.relationColumns(statement.expressionRelation)
		if err != nil {
			return err
		}
		scope.bindRelation(statement.expressionRelation, columns)
	}
	if err := scope.visit(statement.tree); err != nil {
		return err
	}
	if statement.assignment || statement.target != "" || statement.targetType != 0 {
		targets := statement.tree.GetSelectStmt().GetTargetList()
		index := 0
		if statement.assignment {
			if len(targets) != 2 {
				return w.fallback(entry, bound, "unreadable procedural assignment")
			}
			index = 1
		}
		if len(targets) <= index {
			return w.fallback(entry, bound, "missing procedural value")
		}
		source, err := scope.typeOf(targets[index].GetResTarget().GetVal())
		if err != nil {
			return err
		}
		target := statement.targetType
		if statement.assignment {
			target, err = scope.typeOf(targets[0].GetResTarget().GetVal())
		} else if statement.target != "" {
			target, err = w.bodyType(statement.target)
		}
		if err != nil {
			return err
		}
		if err := scope.cast(source, target, false); err != nil {
			return err
		}
	}
	return scope.checkDeferredCalls(calls)
}

func (s *expressionScope) checkDeferredCalls(calls []functionCall) error {
	for _, call := range calls {
		_, done := s.catalog.calls[call.node]
		if call.expression && !call.stored && !done {
			if err := s.walk.fallback(s.entry, s.bound, "unresolved expression call "+identifierName(call.name)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *expressionScope) insert(insert *pg_query.InsertStmt) error {
	source := s.child()
	columns, err := source.query(insert.GetSelectStmt())
	if err != nil {
		return err
	}
	targets := targetColumns(insert.GetCols())
	if len(targets) == 0 {
		stored, err := s.relationColumns(s.walk.relationRef(insert.GetRelation()))
		if err != nil {
			return err
		}
		for _, column := range stored {
			targets = append(targets, column.name)
		}
	}
	for i, column := range columns {
		if rows := insert.GetSelectStmt().GetSelectStmt().GetValuesLists(); len(rows) != 0 && !slices.ContainsFunc(rows, func(row *pg_query.Node) bool {
			values := row.GetList().GetItems()
			return i < len(values) && values[i].GetSetToDefault() == nil
		}) {
			continue
		}
		if i >= len(targets) {
			break
		}
		target, err := s.columnType(s.walk.relationRef(insert.GetRelation()), targets[i])
		if err != nil {
			return err
		}
		if err := s.cast(column.typeID, target, false); err != nil {
			return err
		}
	}
	if err := s.physicalFrom(insert.GetRelation()); err != nil {
		return err
	}
	if conflict := insert.GetOnConflictClause(); conflict != nil {
		stored, err := s.relationColumns(s.walk.relationRef(insert.GetRelation()))
		if err != nil {
			return err
		}
		s.bindings["excluded"] = expressionRelation{columns: stored}
		for _, target := range conflict.GetTargetList() {
			set := target.GetResTarget()
			if err := s.assignment(s.walk.relationRef(insert.GetRelation()), set.GetName(), set.GetVal()); err != nil {
				return err
			}
		}
	}
	return s.visitFields(insert.ProtoReflect(), "select_stmt")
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
	if s.walk.q == nil {
		return 0, nil
	}
	var oid uint32
	err := s.walk.q.QueryRow(s.walk.ctx, `select coalesce(pg_catalog.to_regtype($1)::pg_catalog.oid,0)`, name).Scan(&oid)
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
			when := item.GetCaseWhen()
			values = append(values, when.GetResult())
			if caseExpr.GetArg() != nil && err == nil {
				err = s.operatorTypes(pgx.Identifier{"="}, caseExpr.GetArg(), when.GetExpr(), 0)
			}
		}
		if err == nil {
			oid, err = s.commonType(values)
		}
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
		indirection := node.GetAIndirection()
		if slices.ContainsFunc(indirection.GetIndirection(), func(item *pg_query.Node) bool { return item.GetAIndices() == nil }) {
			break
		}
		oid, err = s.typeOf(indirection.GetArg())
		if err == nil && oid != 0 && !slices.ContainsFunc(indirection.GetIndirection(), func(item *pg_query.Node) bool { return item.GetAIndices().GetIsSlice() }) {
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
	types := make([]uint32, 0, len(nodes))
	for _, node := range nodes {
		if node == nil {
			continue
		}
		typeID, err := s.typeOf(node)
		if err != nil {
			return 0, err
		}
		types = append(types, typeID)
	}
	return s.commonTypes(types)
}

func (s *expressionScope) commonTypes(types []uint32) (uint32, error) {
	result, err := s.commonTypeID(types)
	if err != nil {
		return 0, err
	}
	for _, typeID := range types {
		if err := s.coerce(typeID, result, 'i'); err != nil {
			return 0, err
		}
	}
	return result, nil
}

func (s *expressionScope) commonTypeID(types []uint32) (uint32, error) {
	var result uint32
	unresolved := false
	for _, typeID := range types {
		if typeID == 0 {
			unresolved = true
			continue
		}
		if typeID == 705 {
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
	if result == 0 && !unresolved {
		result = 25
	}
	return result, nil
}

func (s *expressionScope) functionType(call *pg_query.FuncCall) (uint32, error) {
	if result, done := s.catalog.calls[call]; done {
		return result, nil
	}
	for _, argument := range call.GetArgs() {
		if err := s.visit(argumentValue(argument)); err != nil {
			return 0, err
		}
	}
	fc := functionCall{name: names(call.GetFuncname()), argc: len(call.GetArgs()), args: call.GetArgs()}
	candidates, err := s.resolveFunctions(fc, true, call.GetFuncVariadic())
	if err != nil {
		return 0, err
	}
	if err := s.functionEffects(fc, candidates); err != nil {
		return 0, err
	}
	var result uint32
	for i, candidate := range candidates {
		returned, err := s.functionResult(candidate)
		if err != nil {
			return 0, err
		}
		if i == 0 {
			result = returned
		} else if result != returned {
			result = 0
		}
	}
	s.catalog.calls[call] = result
	return result, nil
}

func (s *expressionScope) functionResult(candidate resolvedFunction) (uint32, error) {
	f := candidate.function
	returned := f.result
	if returned == 2283 || returned == 2776 || returned == 5077 || returned == 3831 {
		if len(candidate.targets) > 0 {
			returned = candidate.targets[0]
			info, err := s.typeInfo(returned)
			if err != nil {
				return 0, err
			}
			if info.element != 0 {
				returned = info.element
			}
		}
		if len(candidate.targets) > 0 && returned == candidate.targets[0] && f.result == 2283 {
			var subtype uint32
			if err := s.walk.q.QueryRow(s.walk.ctx, `select coalesce((select rngsubtype from pg_catalog.pg_range where rngtypid OPERATOR(pg_catalog.=) $1::pg_catalog.oid),0)`, candidate.targets[0]).Scan(&subtype); err != nil {
				return 0, err
			}
			if subtype != 0 {
				returned = subtype
			}
		}
	} else if returned == 2277 || returned == 5078 {
		if len(candidate.targets) > 0 {
			info, err := s.typeInfo(candidate.targets[0])
			if err != nil {
				return 0, err
			}
			returned = info.array
		}
	}
	return returned, nil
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
	if result, visited := s.catalog.operators[node]; visited {
		return result, nil
	}
	if err := s.visit(node.GetLexpr()); err != nil {
		return 0, err
	}
	if err := s.visit(node.GetRexpr()); err != nil {
		return 0, err
	}
	if node.GetKind() == pg_query.A_Expr_Kind_AEXPR_BETWEEN || node.GetKind() == pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN ||
		node.GetKind() == pg_query.A_Expr_Kind_AEXPR_BETWEEN_SYM || node.GetKind() == pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN_SYM {
		operators := [2]string{">=", "<="}
		if node.GetKind() == pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN || node.GetKind() == pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN_SYM {
			operators = [2]string{"<", ">"}
		}
		arguments := node.GetRexpr().GetList().GetItems()
		if len(arguments) != 2 {
			return 0, s.walk.fallback(s.entry, s.bound, "unresolved BETWEEN operands")
		}
		for i, operator := range operators {
			if err := s.operatorTypes(pgx.Identifier{operator}, node.GetLexpr(), arguments[i], 0); err != nil {
				return 0, err
			}
			if node.GetKind() == pg_query.A_Expr_Kind_AEXPR_BETWEEN_SYM || node.GetKind() == pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN_SYM {
				if err := s.operatorTypes(pgx.Identifier{operator}, node.GetLexpr(), arguments[1-i], 0); err != nil {
					return 0, err
				}
			}
		}
		s.catalog.operators[node] = 16
		return 16, nil
	}
	name := names(node.GetName())
	if len(name) == 0 {
		return 0, nil
	}
	right := node.GetRexpr()
	if list := right.GetList(); list != nil && len(list.GetItems()) > 0 {
		for _, item := range list.GetItems() {
			if err := s.operatorTypes(name, node.GetLexpr(), item, 0); err != nil {
				return 0, err
			}
		}
		s.catalog.operators[node] = 16
		return 16, nil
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
	var leftType uint32
	result, err := s.resolveOperator(name, node.GetLexpr(), right, rightType, &leftType)
	if err == nil {
		if node.GetKind() == pg_query.A_Expr_Kind_AEXPR_NULLIF {
			result = leftType
		}
		s.catalog.operators[node] = result
	}
	return result, err
}

func (s *expressionScope) operatorTypes(name pgx.Identifier, left, right *pg_query.Node, rightType uint32) error {
	_, err := s.resolveOperator(name, left, right, rightType, nil)
	return err
}

type expressionOperator struct {
	id                            string
	left, right, result           uint32
	builtin                       bool
	leftCategory, rightCategory   string
	leftPreferred, rightPreferred bool
	schema                        string
}

type expressionOperatorKey struct {
	name        string
	left, right uint32
	unary       bool
}

func (s *expressionScope) modeledOperatorTargets(source uint32) ([]uint32, error) {
	if source == 0 || source == 705 || len(s.walk.casts) == 0 {
		return nil, nil
	}
	var targets []uint32
	for key, casts := range s.walk.casts {
		if key.source == source && key.context == 'i' && len(casts) != 0 {
			targets = append(targets, key.target)
		}
	}
	info, err := s.typeInfo(source)
	if err != nil {
		return nil, err
	}
	if info.base != 0 {
		baseTargets, err := s.modeledOperatorTargets(info.base)
		if err != nil {
			return nil, err
		}
		targets = append(targets, baseTargets...)
	}
	if info.element != 0 {
		elementTargets, err := s.modeledOperatorTargets(info.element)
		if err != nil {
			return nil, err
		}
		for _, target := range elementTargets {
			targetInfo, err := s.typeInfo(target)
			if err != nil {
				return nil, err
			}
			if targetInfo.array != 0 {
				targets = append(targets, targetInfo.array)
			}
		}
	}
	return targets, nil
}

func (s *expressionScope) resolveOperator(name pgx.Identifier, leftNode, rightNode *pg_query.Node, right uint32, leftResult *uint32) (uint32, error) {
	if s.walk.unresolvedOperators[name[len(name)-1]] {
		return 0, s.walk.fallback(s.entry, s.bound, "unresolved declared operator "+identifierName(name))
	}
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
		leftTargets, err := s.modeledOperatorTargets(left)
		if err != nil {
			return 0, err
		}
		rightTargets, err := s.modeledOperatorTargets(right)
		if err != nil {
			return 0, err
		}
		rows, err := s.walk.q.Query(s.walk.ctx, `select o.oprcode::pg_catalog.oid::pg_catalog.text,o.oprleft,o.oprright,o.oprresult,n.nspname OPERATOR(pg_catalog.=) 'pg_catalog',
			coalesce(l.typcategory::pg_catalog.text,''),r.typcategory::pg_catalog.text,coalesce(l.typispreferred,false),r.typispreferred,n.nspname::pg_catalog.text
			from pg_catalog.pg_operator o join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) o.oprnamespace
			left join pg_catalog.pg_type l on l.oid OPERATOR(pg_catalog.=) o.oprleft join pg_catalog.pg_type r on r.oid OPERATOR(pg_catalog.=) o.oprright
			where o.oprname OPERATOR(pg_catalog.=) $1::pg_catalog.name and (($2::pg_catalog.text is null and (pg_catalog.pg_operator_is_visible(o.oid) or ($8::pg_catalog.bool and n.nspname::pg_catalog.text OPERATOR(pg_catalog.=) any($9::pg_catalog.text[])))) or n.nspname::pg_catalog.text OPERATOR(pg_catalog.=) $2)
			and ((o.oprleft OPERATOR(pg_catalog.=) 0) OPERATOR(pg_catalog.=) $3::pg_catalog.bool) and o.oprcode OPERATOR(pg_catalog.<>) 0
			and ($4::pg_catalog.oid OPERATOR(pg_catalog.=) any(array[0,705]::pg_catalog.oid[]) or o.oprleft OPERATOR(pg_catalog.=) $4 or o.oprleft OPERATOR(pg_catalog.=) any($6::pg_catalog.oid[]) or l.typtype OPERATOR(pg_catalog.=) 'p' or exists(select from pg_catalog.pg_cast where castsource OPERATOR(pg_catalog.=) $4 and casttarget OPERATOR(pg_catalog.=) o.oprleft and castcontext OPERATOR(pg_catalog.=) 'i') or exists(select from pg_catalog.pg_type where oid OPERATOR(pg_catalog.=) $4 and typbasetype OPERATOR(pg_catalog.=) o.oprleft))
			and ($5::pg_catalog.oid OPERATOR(pg_catalog.=) any(array[0,705]::pg_catalog.oid[]) or o.oprright OPERATOR(pg_catalog.=) $5 or o.oprright OPERATOR(pg_catalog.=) any($7::pg_catalog.oid[]) or r.typtype OPERATOR(pg_catalog.=) 'p' or exists(select from pg_catalog.pg_cast where castsource OPERATOR(pg_catalog.=) $5 and casttarget OPERATOR(pg_catalog.=) o.oprright and castcontext OPERATOR(pg_catalog.=) 'i') or exists(select from pg_catalog.pg_type where oid OPERATOR(pg_catalog.=) $5 and typbasetype OPERATOR(pg_catalog.=) o.oprright))
			order by o.oid`, name[len(name)-1], schema, leftNode == nil, left, right, leftTargets, rightTargets, len(s.walk.operators) != 0, s.walk.searchPath)
		if err != nil {
			return 0, fmt.Errorf("resolve operator %s: %w", strings.Join(name, "."), err)
		}
		candidates, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (expressionOperator, error) {
			var c expressionOperator
			err := row.Scan(&c.id, &c.left, &c.right, &c.result, &c.builtin, &c.leftCategory, &c.rightCategory, &c.leftPreferred, &c.rightPreferred, &c.schema)
			return c, err
		})
		if err != nil {
			return 0, err
		}
		s.catalog.candidates[key] = candidates
	}
	candidates = slices.Clone(candidates)
	namespaces := s.walk.searchPath
	if schema != nil {
		namespaces = []string{*schema}
	}
	for _, namespace := range namespaces {
		operators := s.walk.operators[identifierName(pgx.Identifier{namespace, name[len(name)-1]})]
		for _, operator := range operators {
			candidates = slices.DeleteFunc(candidates, func(prior expressionOperator) bool {
				return prior.schema == namespace && prior.left == operator.left && prior.right == operator.right
			})
			operator.schema = namespace
			if operator.id != "" && (operator.left == 0) == (leftNode == nil) {
				candidates = append(candidates, operator)
			}
		}
	}
	if schema == nil && len(s.walk.operators) != 0 {
		visible := candidates[:0]
		for _, candidate := range candidates {
			prior := slices.IndexFunc(visible, func(other expressionOperator) bool {
				return other.left == candidate.left && other.right == candidate.right
			})
			if prior < 0 {
				visible = append(visible, candidate)
			} else if slices.Index(s.walk.searchPath, candidate.schema) < slices.Index(s.walk.searchPath, visible[prior].schema) {
				visible[prior] = candidate
			}
		}
		candidates = visible
	}
	if len(s.walk.casts) != 0 || len(s.walk.operators) != 0 {
		compatible := candidates[:0]
		for _, candidate := range candidates {
			leftOK, err := s.implicitCastable(left, candidate.left)
			if err != nil {
				return 0, err
			}
			rightOK, err := s.implicitCastable(right, candidate.right)
			if err != nil {
				return 0, err
			}
			if leftOK && rightOK {
				compatible = append(compatible, candidate)
			}
		}
		candidates = compatible
	}
	exactLeft, exactRight := left, right
	if left == 705 && right != 0 && right != 705 {
		exactLeft = right
	}
	if right == 705 && left != 0 && left != 705 {
		exactRight = left
	}
	exact := slices.IndexFunc(candidates, func(c expressionOperator) bool {
		return exactRight != 0 && exactRight != 705 && c.left == exactLeft && c.right == exactRight
	})
	if exact >= 0 {
		candidates = candidates[exact : exact+1]
	} else if (left != 0 || leftNode == nil || leftNode.GetParamRef() != nil) && (right != 0 || rightNode != nil && rightNode.GetParamRef() != nil) {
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
		if len(candidates) > 1 {
			leftInfo, err := s.typeInfo(left)
			if err != nil {
				return 0, err
			}
			rightInfo, err := s.typeInfo(right)
			if err != nil {
				return 0, err
			}
			preferredScore := func(c expressionOperator) int {
				score := 0
				if left != 0 && left != 705 && (c.left == left || c.leftPreferred && c.leftCategory == leftInfo.category) {
					score++
				}
				if right != 0 && right != 705 && (c.right == right || c.rightPreferred && c.rightCategory == rightInfo.category) {
					score++
				}
				return score
			}
			best = -1
			for _, c := range candidates {
				best = max(best, preferredScore(c))
			}
			candidates = slices.DeleteFunc(candidates, func(c expressionOperator) bool {
				return preferredScore(c) < best
			})
		}
		for _, leftSide := range []bool{true, false} {
			operand := right
			if leftSide {
				operand = left
			}
			if operand != 705 {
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
		if len(candidates) == 1 {
			if leftNode != nil && (left == 0 || left == 705) && leftNode.GetParamRef() != nil {
				s.catalog.parameters[leftNode.GetParamRef().GetNumber()] = c.left
			}
			if rightNode != nil && (right == 0 || right == 705) && rightNode.GetParamRef() != nil {
				s.catalog.parameters[rightNode.GetParamRef().GetNumber()] = c.right
			}
		}
		if left != 0 && left != 705 {
			if err := s.coerce(left, c.left, 'i'); err != nil {
				return 0, err
			}
		} else if leftNode != nil {
			if err := s.typeSupport(c.left, "typinput"); err != nil {
				return 0, err
			}
		}
		if right != 0 && right != 705 {
			if err := s.coerce(right, c.right, 'i'); err != nil {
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
	if leftResult != nil {
		for i, candidate := range candidates {
			selected := candidate.left
			if candidate.leftCategory == "P" {
				selected = left
			}
			if i == 0 {
				*leftResult = selected
			} else if *leftResult != selected {
				*leftResult = 0
			}
		}
	}
	return result, nil
}

func (s *expressionScope) implicitCastable(source, target uint32) (bool, error) {
	if s.walk.q == nil || source == 0 || source == 705 || target == 0 || source == target {
		return true, nil
	}
	key := expressionCastKey{source: source, target: target, context: 'i'}
	if compatible, ok := s.catalog.compatible[key]; ok {
		return compatible, nil
	}
	if casts, ok := s.walk.casts[key]; ok {
		compatible := len(casts) != 0
		s.catalog.compatible[key] = compatible
		return compatible, nil
	}
	sourceInfo, err := s.typeInfo(source)
	if err != nil {
		return false, err
	}
	targetInfo, err := s.typeInfo(target)
	if err != nil {
		return false, err
	}
	var direct bool
	err = s.walk.q.QueryRow(s.walk.ctx, `select exists(select from pg_catalog.pg_cast where castsource OPERATOR(pg_catalog.=) $1::pg_catalog.oid and casttarget OPERATOR(pg_catalog.=) $2::pg_catalog.oid and castcontext OPERATOR(pg_catalog.=) 'i')`, source, target).Scan(&direct)
	if err != nil {
		return false, err
	}
	if direct {
		s.catalog.compatible[key] = true
		return true, nil
	}
	if sourceInfo.element != 0 && targetInfo.element != 0 {
		compatible, err := s.implicitCastable(sourceInfo.element, targetInfo.element)
		if err == nil {
			s.catalog.compatible[key] = compatible
		}
		return compatible, err
	}
	if sourceInfo.base != 0 {
		return s.implicitCastable(sourceInfo.base, target)
	}
	if targetInfo.base != 0 {
		return s.implicitCastable(source, targetInfo.base)
	}
	if targetInfo.category == "P" {
		return true, nil
	}
	s.catalog.compatible[key] = false
	return false, nil
}

type expressionCastKey struct {
	source, target uint32
	context        byte
}

type expressionCast struct {
	id, method string
}

func (s *expressionScope) cast(source, target uint32, explicit bool) error {
	context := byte('a')
	if explicit {
		context = 'e'
	}
	return s.coerce(source, target, context)
}

func (s *expressionScope) coerce(source, target uint32, context byte) error {
	if (source == 0 || target == 0) && s.walk.unresolvedCasts {
		return s.walk.fallback(s.entry, s.bound, "unresolved declared cast type")
	}
	if target == 0 || s.walk.q == nil {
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
		if err := s.walk.q.QueryRow(s.walk.ctx, `select exists(select from pg_catalog.pg_cast c join pg_catalog.pg_proc p on p.oid OPERATOR(pg_catalog.=) c.castfunc join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) p.pronamespace
			where c.casttarget OPERATOR(pg_catalog.=) $1::pg_catalog.oid and ($2::pg_catalog.bool or c.castcontext OPERATOR(pg_catalog.=) any(array['a','i']::pg_catalog."char"[])) and n.nspname OPERATOR(pg_catalog.<>) 'pg_catalog')`, target, context == 'e').Scan(&custom); err != nil {
			return err
		}
		for key, casts := range s.walk.casts {
			if key.target == target && key.context == context && slices.ContainsFunc(casts, func(c expressionCast) bool { return c.method == "f" }) {
				custom = true
			}
		}
		if custom {
			return s.walk.fallback(s.entry, s.bound, "unresolved source type for executable cast to "+strconv.FormatUint(uint64(target), 10))
		}
		return s.domainConstraints(target)
	}
	sourceInfo, err := s.typeInfo(source)
	if err != nil {
		return err
	}
	targetInfo, err := s.typeInfo(target)
	if err != nil {
		return err
	}
	if sourceInfo.base != 0 {
		return s.coerce(sourceInfo.base, target, context)
	}
	if targetInfo.base != 0 {
		if err := s.coerce(source, targetInfo.base, context); err != nil {
			return err
		}
		return s.domainConstraints(target)
	}
	key := expressionCastKey{source: source, target: target, context: context}
	casts, cached := s.catalog.casts[key]
	if modeled, ok := s.walk.casts[key]; ok {
		casts, cached = modeled, true
	}
	if !cached {
		condition := "c.castcontext OPERATOR(pg_catalog.=) 'i'"
		if context == 'a' {
			condition = "c.castcontext OPERATOR(pg_catalog.=) any(array['a','i']::pg_catalog.\"char\"[])"
		} else if context == 'e' {
			condition = "true"
		}
		rows, err := s.walk.q.Query(s.walk.ctx, `select c.castfunc::pg_catalog.oid::pg_catalog.text,c.castmethod::pg_catalog.text from pg_catalog.pg_cast c
			where c.castsource OPERATOR(pg_catalog.=) $1::pg_catalog.oid and c.casttarget OPERATOR(pg_catalog.=) $2::pg_catalog.oid and `+condition, source, target)
		if err != nil {
			return err
		}
		casts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (expressionCast, error) {
			var c expressionCast
			err := row.Scan(&c.id, &c.method)
			return c, err
		})
		if err != nil {
			return err
		}
		s.catalog.casts[key] = casts
	}
	if len(casts) == 0 && sourceInfo.element != 0 && targetInfo.element != 0 {
		if err := s.coerce(sourceInfo.element, targetInfo.element, context); err != nil {
			return err
		}
		return s.domainConstraints(target)
	}
	for _, c := range casts {
		if c.method == "f" && !s.catalog.executed[c.id] {
			s.catalog.executed[c.id] = true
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
	rows, err := s.walk.q.Query(s.walk.ctx, `select pg_catalog.pg_get_expr(conbin,0) from pg_catalog.pg_constraint where contypid OPERATOR(pg_catalog.=) $1::pg_catalog.oid and contype OPERATOR(pg_catalog.=) 'c'`, oid)
	if err != nil {
		return err
	}
	expressions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	bindings := s.walk.expressionBindings
	s.walk.expressionBindings = maps.Clone(bindings)
	s.walk.expressionBindings["value"] = info.base
	defer func() { s.walk.expressionBindings = bindings }()
	for _, expression := range expressions {
		if err := s.walk.sqlBody("select "+expression, s.entry, s.bound, "domain constraint"); err != nil {
			return err
		}
	}
	return nil
}

func (s *expressionScope) nullDomainConstraints(oid uint32) error {
	for oid != 0 {
		info, err := s.typeInfo(oid)
		if err != nil {
			return err
		}
		if err := s.domainConstraints(oid); err != nil {
			return err
		}
		oid = info.base
	}
	return nil
}

package refstest

import (
	"fmt"
	"slices"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type GraphViewArm struct {
	Table, FromKind, Kind, ToKind string
}

func ParseGraphViewArms(t testing.TB, definition string) []GraphViewArm {
	t.Helper()
	arms, err := parseGraphViewArms(definition)
	if err != nil {
		t.Fatalf("read graph_edges arms: %v", err)
	}
	return arms
}

func parseGraphViewArms(definition string) ([]GraphViewArm, error) {
	tree, err := pgquery.Parse(definition)
	if err != nil {
		return nil, fmt.Errorf("parse the view: %w", err)
	}
	if len(tree.GetStmts()) != 1 {
		return nil, fmt.Errorf("the view has %d statements; want one SELECT", len(tree.GetStmts()))
	}
	selected := tree.GetStmts()[0].GetStmt().GetSelectStmt()
	if selected == nil {
		return nil, fmt.Errorf("the view is not a SELECT")
	}
	wrapped := false
	if from := selected.GetFromClause(); len(from) == 1 && from[0].GetRangeSubselect().GetAlias().GetAliasname() == "g" {
		selected, err = graphViewUnionSource(selected)
		if err != nil {
			return nil, err
		}
		wrapped = true
	}
	var arms []GraphViewArm
	if err := appendGraphViewArms(selected, wrapped, &arms); err != nil {
		return nil, err
	}
	return arms, nil
}

func graphViewUnionSource(selected *pg_query.SelectStmt) (*pg_query.SelectStmt, error) {
	from := selected.GetFromClause()[0].GetRangeSubselect()
	if !plainGraphViewSelect(selected, false) || from.GetLateral() || len(from.GetAlias().GetColnames()) != 0 {
		return nil, fmt.Errorf("the visibility wrapper is not a plain SELECT over g")
	}
	source := from.GetSubquery().GetSelectStmt()
	if source.GetOp() != pg_query.SetOperation_SETOP_UNION {
		return nil, fmt.Errorf("the visibility wrapper's source is not a UNION ALL")
	}
	columns := [...]string{"from_kind", "from_id", "kind", "to_kind", "to_id", "created_at", "source_seq", "dependency_kind"}
	if len(selected.GetTargetList()) != len(columns) {
		return nil, fmt.Errorf("the visibility wrapper selects %d items; want 8", len(selected.GetTargetList()))
	}
	first := source
	for first.GetLarg() != nil {
		first = first.GetLarg()
	}
	for index, node := range selected.GetTargetList() {
		target := node.GetResTarget()
		fields := target.GetVal().GetColumnRef().GetFields()
		column := columns[index]
		input := column
		if index == len(columns)-1 && len(first.GetTargetList()) == len(columns) &&
			first.GetTargetList()[index].GetResTarget().GetName() == "?column?" {
			input = "?column?"
		}
		if target == nil || len(target.GetIndirection()) != 0 ||
			target.GetName() != "" && target.GetName() != column || input != column && target.GetName() != column ||
			!graphViewColumn(fields, input, true) {
			return nil, fmt.Errorf("the visibility wrapper does not forward column %d (%s)", index+1, column)
		}
	}
	guards := selected.GetWhereClause().GetBoolExpr()
	if guards.GetBoolop() != pg_query.BoolExprType_AND_EXPR || len(guards.GetArgs()) != 4 ||
		!graphViewSourceGuard(guards.GetArgs()[0], "from") || !graphViewProjectionGuard(guards.GetArgs()[1], "from") ||
		!graphViewSourceGuard(guards.GetArgs()[2], "to") || !graphViewProjectionGuard(guards.GetArgs()[3], "to") {
		return nil, fmt.Errorf("the visibility wrapper does not hold both source and projection endpoint guards")
	}
	return source, nil
}

func graphViewSourceGuard(node *pg_query.Node, end string) bool {
	guard := node.GetBoolExpr()
	args := guard.GetArgs()
	if guard.GetBoolop() != pg_query.BoolExprType_OR_EXPR || len(args) < 2 || !graphViewAppGuard(args[0]) {
		return false
	}
	if len(args) == 3 && graphViewEveryProjectReader(args[1]) {
		args = args[1:]
	}
	source := args[1].GetCaseExpr()
	return len(args) == 2 && graphViewEndpointKind(source.GetArg(), end) && len(source.GetArgs()) != 0 &&
		source.GetDefresult().GetAConst().GetBoolval().GetBoolval()
}

func graphViewEveryProjectReader(node *pg_query.Node) bool {
	selected := node.GetSubLink().GetSubselect().GetSelectStmt()
	if node.GetSubLink().GetSubLinkType() != pg_query.SubLinkType_EXPR_SUBLINK || !plainGraphViewSelect(selected, false) ||
		len(selected.GetFromClause()) != 0 || selected.GetWhereClause() != nil || len(selected.GetTargetList()) != 1 {
		return false
	}
	call := selected.GetTargetList()[0].GetResTarget().GetVal().GetFuncCall()
	names := call.GetFuncname()
	return len(call.GetArgs()) == 0 && len(names) != 0 &&
		names[len(names)-1].GetString_().GetSval() == "dispatch_viewer_reads_every_project"
}

func graphViewProjectionGuard(node *pg_query.Node, end string) bool {
	outer := node.GetBoolExpr()
	alternatives := outer.GetArgs()
	if outer.GetBoolop() != pg_query.BoolExprType_OR_EXPR || len(alternatives) < 2 || !graphViewAppGuard(alternatives[0]) {
		return false
	}
	if len(alternatives) == 3 && end == "to" && graphViewPersonLink(alternatives[1]) {
		alternatives = alternatives[1:]
	}
	if len(alternatives) != 2 {
		return false
	}
	args := alternatives[1].GetCoalesceExpr().GetArgs()
	if len(args) != 2 || args[0].GetSubLink().GetSubLinkType() != pg_query.SubLinkType_EXPR_SUBLINK {
		return false
	}
	selected := args[0].GetSubLink().GetSubselect().GetSelectStmt()
	from := selected.GetFromClause()
	if !plainGraphViewSelect(selected, false) || len(selected.GetTargetList()) != 1 || len(from) != 1 ||
		!graphViewUnrecordedGuard(args[1]) {
		return false
	}
	match := selected.GetWhereClause().GetBoolExpr()
	if join := from[0].GetJoinExpr(); join != nil {
		return graphViewKeyedProjection(selected, join, end)
	}
	if from[0].GetRangeVar().GetRelname() != "graph_nodes" ||
		from[0].GetRangeVar().GetAlias().GetAliasname() != "endpoint" {
		return false
	}
	if match.GetBoolop() != pg_query.BoolExprType_AND_EXPR || len(match.GetArgs()) != 2 {
		return false
	}
	kind, id := match.GetArgs()[0].GetAExpr(), match.GetArgs()[1].GetAExpr()
	return graphViewEquality(kind) && graphViewEquality(id) &&
		graphViewQualifiedColumn(kind.GetLexpr(), "endpoint", "kind") && graphViewEndpointKind(kind.GetRexpr(), end) &&
		graphViewQualifiedColumn(id.GetLexpr(), "endpoint", "id") && graphViewEndpointAddress(id.GetRexpr(), end)
}

// graphViewPersonLink is whether node is store.PersonLinkSQL as PostgreSQL prints it, with the relations of
// store.PersonLinkKinds and no other.
func graphViewPersonLink(node *pg_query.Node) bool {
	link := node.GetBoolExpr()
	if link.GetBoolop() != pg_query.BoolExprType_AND_EXPR || len(link.GetArgs()) != 2 {
		return false
	}
	end, relation := link.GetArgs()[0].GetAExpr(), link.GetArgs()[1].GetAExpr()
	if !graphViewEquality(end) || !graphViewColumn(end.GetLexpr().GetColumnRef().GetFields(), "to_kind", true) ||
		!graphViewTextLiteral(end.GetRexpr(), "person") ||
		relation.GetKind() != pg_query.A_Expr_Kind_AEXPR_OP_ANY || len(relation.GetName()) != 1 ||
		relation.GetName()[0].GetString_().GetSval() != "=" ||
		!graphViewColumn(relation.GetLexpr().GetColumnRef().GetFields(), "kind", true) {
		return false
	}
	return slices.EqualFunc(relation.GetRexpr().GetAArrayExpr().GetElements(), store.PersonLinkKinds, graphViewTextLiteral)
}

func graphViewUnrecordedGuard(node *pg_query.Node) bool {
	guard := node.GetBoolExpr()
	if guard.GetBoolop() == pg_query.BoolExprType_AND_EXPR && len(guard.GetArgs()) == 2 {
		guard = guard.GetArgs()[1].GetBoolExpr()
	}
	if guard.GetBoolop() != pg_query.BoolExprType_NOT_EXPR || len(guard.GetArgs()) != 1 {
		return false
	}
	names := guard.GetArgs()[0].GetFuncCall().GetFuncname()
	return len(names) != 0 && names[len(names)-1].GetString_().GetSval() == "dispatch_viewer_graph_node_recorded"
}

func graphViewKeyedProjection(selected *pg_query.SelectStmt, join *pg_query.JoinExpr, end string) bool {
	key := join.GetLarg().GetRangeSubselect()
	relation := join.GetRarg().GetRangeVar()
	if join.GetJointype() != pg_query.JoinType_JOIN_INNER || join.GetIsNatural() ||
		len(join.GetUsingClause()) != 0 || join.GetAlias() != nil || selected.GetWhereClause() != nil ||
		key == nil || key.GetLateral() || key.GetAlias().GetAliasname() != "endpoint_key" ||
		len(key.GetAlias().GetColnames()) != 0 || relation.GetRelname() != "graph_nodes" ||
		relation.GetCatalogname() != "" || relation.GetSchemaname() != "" && relation.GetSchemaname() != "public" ||
		relation.GetAlias().GetAliasname() != "endpoint" || len(relation.GetAlias().GetColnames()) != 0 {
		return false
	}
	computed := key.GetSubquery().GetSelectStmt()
	offset := computed.GetLimitOffset().GetAConst()
	if offset.GetIval() == nil || offset.GetIval().GetIval() != 0 {
		return false
	}
	if !plainGraphViewSelectWithOffset(computed, false, true) || len(computed.GetFromClause()) != 0 ||
		computed.GetWhereClause() != nil || len(computed.GetTargetList()) != 2 {
		return false
	}
	kind, id := computed.GetTargetList()[0].GetResTarget(), computed.GetTargetList()[1].GetResTarget()
	if kind.GetName() != "kind" || id.GetName() != "id" ||
		!graphViewEndpointKind(kind.GetVal(), end) || !graphViewEndpointAddress(id.GetVal(), end) {
		return false
	}
	match := join.GetQuals().GetBoolExpr()
	if match.GetBoolop() != pg_query.BoolExprType_AND_EXPR || len(match.GetArgs()) != 2 {
		return false
	}
	for index, column := range []string{"kind", "id"} {
		equality := match.GetArgs()[index].GetAExpr()
		if !graphViewEquality(equality) || !graphViewQualifiedColumn(equality.GetLexpr(), "endpoint", column) ||
			!graphViewQualifiedColumn(equality.GetRexpr(), "endpoint_key", column) {
			return false
		}
	}
	return true
}

func graphViewEquality(expression *pg_query.A_Expr) bool {
	names := expression.GetName()
	return expression.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP &&
		len(names) == 1 && names[0].GetString_().GetSval() == "="
}

func graphViewEndpointKind(node *pg_query.Node, end string) bool {
	if graphViewColumn(node.GetColumnRef().GetFields(), end+"_kind", true) {
		return true
	}
	expression := node.GetCaseExpr()
	if !graphViewColumn(expression.GetArg().GetColumnRef().GetFields(), end+"_kind", true) ||
		len(expression.GetArgs()) != 1 || !graphViewColumn(expression.GetDefresult().GetColumnRef().GetFields(), end+"_kind", true) {
		return false
	}
	when := expression.GetArgs()[0].GetCaseWhen()
	return graphViewTextLiteral(when.GetExpr(), "lens_block") && graphViewTextLiteral(when.GetResult(), "block")
}

func graphViewTextLiteral(node *pg_query.Node, want string) bool {
	cast := node.GetTypeCast()
	return graphViewType(cast.GetTypeName(), "text") && cast.GetArg().GetAConst().GetSval() != nil &&
		cast.GetArg().GetAConst().GetSval().GetSval() == want
}

func graphViewEndpointAddress(node *pg_query.Node, end string) bool {
	return graphViewColumn(node.GetColumnRef().GetFields(), end+"_id", true) ||
		end == "from" && graphViewColumn(node.GetCaseExpr().GetArg().GetColumnRef().GetFields(), "from_kind", true)
}

func graphViewQualifiedColumn(node *pg_query.Node, alias, column string) bool {
	fields := node.GetColumnRef().GetFields()
	return len(fields) == 2 && fields[0].GetString_().GetSval() == alias && fields[1].GetString_().GetSval() == column
}

func graphViewAppGuard(node *pg_query.Node) bool {
	expression := node.GetAExpr()
	names := expression.GetName()
	cast := expression.GetRexpr().GetTypeCast()
	return expression.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP && len(names) == 1 && names[0].GetString_().GetSval() == "<>" &&
		expression.GetLexpr().GetSqlvalueFunction().GetOp() == pg_query.SQLValueFunctionOp_SVFOP_CURRENT_USER &&
		graphViewType(cast.GetTypeName(), "name") && cast.GetArg().GetAConst().GetSval() != nil &&
		cast.GetArg().GetAConst().GetSval().GetSval() == "dispatch_app"
}

func plainGraphViewSelect(selected *pg_query.SelectStmt, derived bool) bool {
	return plainGraphViewSelectWithOffset(selected, derived, false)
}

func plainGraphViewSelectWithOffset(selected *pg_query.SelectStmt, derived, offset bool) bool {
	return selected != nil && selected.GetOp() == pg_query.SetOperation_SETOP_NONE &&
		!selected.GetAll() && selected.GetLarg() == nil && selected.GetRarg() == nil &&
		(derived || len(selected.GetDistinctClause()) == 0 && len(selected.GetSortClause()) == 0) &&
		selected.GetIntoClause() == nil && len(selected.GetGroupClause()) == 0 && !selected.GetGroupDistinct() &&
		selected.GetHavingClause() == nil && len(selected.GetWindowClause()) == 0 && len(selected.GetValuesLists()) == 0 &&
		(offset || selected.GetLimitOffset() == nil) && selected.GetLimitCount() == nil &&
		(selected.GetLimitOption() == pg_query.LimitOption_LIMIT_OPTION_DEFAULT ||
			offset && selected.GetLimitOption() == pg_query.LimitOption_LIMIT_OPTION_COUNT) &&
		len(selected.GetLockingClause()) == 0 && selected.GetWithClause() == nil
}

func appendGraphViewArms(selected *pg_query.SelectStmt, wrapped bool, arms *[]GraphViewArm) error {
	if selected.GetOp() != pg_query.SetOperation_SETOP_NONE {
		if selected.GetOp() != pg_query.SetOperation_SETOP_UNION || !selected.GetAll() ||
			selected.GetLarg() == nil || selected.GetRarg() == nil {
			return fmt.Errorf("graph_edges holds a set operation other than UNION ALL")
		}
		if selected.GetIntoClause() != nil || len(selected.GetDistinctClause()) != 0 ||
			len(selected.GetGroupClause()) != 0 || selected.GetGroupDistinct() || selected.GetHavingClause() != nil ||
			len(selected.GetWindowClause()) != 0 || len(selected.GetValuesLists()) != 0 || len(selected.GetSortClause()) != 0 ||
			selected.GetLimitOffset() != nil || selected.GetLimitCount() != nil ||
			len(selected.GetLockingClause()) != 0 || selected.GetWithClause() != nil ||
			len(selected.GetTargetList()) != 0 || len(selected.GetFromClause()) != 0 || selected.GetWhereClause() != nil {
			return fmt.Errorf("graph_edges holds additional clauses on its UNION ALL")
		}
		if err := appendGraphViewArms(selected.GetLarg(), wrapped, arms); err != nil {
			return err
		}
		return appendGraphViewArms(selected.GetRarg(), wrapped, arms)
	}
	where := fmt.Sprintf("arm %d of graph_edges", len(*arms)+1)
	if !plainGraphViewSelect(selected, false) || len(selected.GetTargetList()) != 8 {
		return fmt.Errorf("%s is not a plain SELECT with the view's 8 columns", where)
	}
	for _, node := range selected.GetTargetList() {
		target := node.GetResTarget()
		if target == nil || target.GetVal() == nil || len(target.GetIndirection()) != 0 ||
			slices.ContainsFunc(target.GetVal().GetColumnRef().GetFields(), func(field *pg_query.Node) bool { return field.GetAStar() != nil }) {
			return fmt.Errorf("%s does not select one item per column", where)
		}
	}
	if len(selected.GetFromClause()) != 1 {
		return fmt.Errorf("%s has %d FROM sources; want one relation or join", where, len(selected.GetFromClause()))
	}
	table, err := graphViewRelation(selected.GetFromClause()[0], false)
	if err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	arm := GraphViewArm{Table: table}
	for _, item := range []struct {
		position int
		column   string
		value    *string
	}{{0, "from_kind", &arm.FromKind}, {2, "kind", &arm.Kind}, {3, "to_kind", &arm.ToKind}} {
		*item.value, err = graphViewArmLiteral(selected.GetTargetList()[item.position].GetResTarget(), item.column, wrapped)
		if err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
	}
	*arms = append(*arms, arm)
	return nil
}

func graphViewRelation(node *pg_query.Node, derived bool) (string, error) {
	if join := node.GetJoinExpr(); join != nil {
		return graphViewRelation(join.GetLarg(), derived)
	}
	if relation := node.GetRangeVar(); relation != nil && relation.GetRelname() != "" && relation.GetCatalogname() == "" {
		if relation.GetSchemaname() != "" {
			return relation.GetSchemaname() + "." + relation.GetRelname(), nil
		}
		return relation.GetRelname(), nil
	}
	if subquery := node.GetRangeSubselect(); subquery != nil && !derived && !subquery.GetLateral() {
		selected := subquery.GetSubquery().GetSelectStmt()
		if plainGraphViewSelect(selected, true) && len(selected.GetFromClause()) == 1 {
			return graphViewRelation(selected.GetFromClause()[0], true)
		}
	}
	return "", fmt.Errorf("the primary FROM source is not a relation or a single relation's SELECT")
}

func graphViewArmLiteral(target *pg_query.ResTarget, column string, wrapped bool) (string, error) {
	cast := target.GetVal().GetTypeCast()
	literal := graphViewType(cast.GetTypeName(), "text") && cast.GetArg().GetAConst().GetSval() != nil
	if target.GetName() != "" && target.GetName() != column && !(wrapped && literal && target.GetName() == "text") {
		return "", fmt.Errorf("select item for %s is named %s", column, target.GetName())
	}
	if graphViewColumn(target.GetVal().GetColumnRef().GetFields(), column, false) && target.GetName() == "" {
		return "", nil
	}
	if literal && (wrapped || target.GetName() == column) {
		return cast.GetArg().GetAConst().GetSval().GetSval(), nil
	}
	return "", fmt.Errorf("select item for %s is neither a text literal nor its qualified column reference", column)
}

func graphViewColumn(fields []*pg_query.Node, column string, wrapper bool) bool {
	if wrapper && len(fields) == 1 {
		return fields[0].GetString_() != nil && fields[0].GetString_().GetSval() == column
	}
	return len(fields) == 2 && fields[0].GetString_() != nil && fields[0].GetString_().GetSval() != "" &&
		(!wrapper || fields[0].GetString_().GetSval() == "g") &&
		fields[1].GetString_() != nil && fields[1].GetString_().GetSval() == column
}

func graphViewType(name *pg_query.TypeName, want string) bool {
	names := name.GetNames()
	return len(names) == 1 && names[0].GetString_().GetSval() == want && !name.GetSetof() && !name.GetPctType() &&
		len(name.GetTypmods()) == 0 && len(name.GetArrayBounds()) == 0
}

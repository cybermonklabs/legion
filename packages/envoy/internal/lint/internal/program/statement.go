package program

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/constant"
	"go/types"
	"slices"
	"strings"
	"unicode/utf8"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func (s *Sink) rowStatement(expression ast.Expr) (one bool, pin StatementPin) {
	c := s.statementOf(expression)
	if c == nil {
		return false, StatementPin{}
	}
	for _, argument := range c.Args {
		t, ok := s.info.TypeOf(argument).Underlying().(*types.Basic)
		if !ok || t.Kind() != types.String {
			continue
		}
		value := s.info.Types[argument].Value
		if value == nil || value.Kind() != constant.String {
			return false, StatementPin{}
		}
		return readStatement(constant.StringVal(value))
	}
	return false, StatementPin{}
}

// StatementPin is a statement a stop can pin: its hash (statementHash), which a same-read stop
// pins whatever the statement; OneRow, that a one-row stop can pin it too (oneRowStop); and the
// table such an INSERT inserts into, empty for a SELECT.
type StatementPin struct {
	Hash, Insert string
	OneRow       bool
}

// RowStatements is each statement of the body's QueryRows on a DatabaseReceivers type or a
// pgx.BatchResults (rowRead), and of its guarded reads (guardedStatement), that a stop can pin,
// each once, in the body's order, but its function literals': whether the body's own Scan reads the
// row or a function it hands the row to does, the stop pins the statement in the function that
// runs it.
func (s *Sink) RowStatements() []StatementPin {
	var pins []StatementPin
	ast.Inspect(s.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if !s.rowRead(x) && !s.guardedStatement(x) {
				return true
			}
			if one, pin := s.rowStatement(x); !one && pin.Hash != "" && !slices.ContainsFunc(pins, func(each StatementPin) bool { return each.Hash == pin.Hash }) {
				pins = append(pins, pin)
			}
		}
		return true
	})
	return pins
}

func readStatement(sql string) (one bool, pin StatementPin) {
	if !utf8.ValidString(sql) {
		return false, StatementPin{}
	}
	defer func() {
		if recover() != nil {
			one, pin = false, StatementPin{}
		}
	}()
	tree, err := pgquery.Parse(sql)
	if err != nil || len(tree.GetStmts()) != 1 {
		return false, StatementPin{}
	}
	statement := tree.GetStmts()[0].GetStmt()
	if oneRowStatement(statement) {
		return true, StatementPin{}
	}
	pin.OneRow, pin.Insert = oneRowStop(statement)
	pin.Hash = statementHash(tree)
	return false, pin
}

func oneRowStop(statement *pg_query.Node) (bool, string) {
	into := statement.GetInsertStmt()
	if into == nil {
		return statement.GetSelectStmt() != nil, ""
	}
	selected := into.GetSelectStmt().GetSelectStmt()
	if len(into.GetReturningList()) == 0 || into.GetOnConflictClause() != nil || selected == nil ||
		len(selected.GetValuesLists()) != 1 && !aggregateSelect(selected) {
		return false, ""
	}
	insert := into.GetRelation().GetRelname()
	if schema := into.GetRelation().GetSchemaname(); schema != "" {
		insert = schema + "." + insert
	}
	return true, insert
}

func statementHash(tree *pg_query.ParseResult) string {
	tree.Version = 0
	clearLocations(tree.ProtoReflect())
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(tree)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:8])
}

func clearLocations(message protoreflect.Message) {
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		name := string(field.Name())
		switch {
		case name == "location" || strings.HasSuffix(name, "_location") || name == "stmt_len":
			message.Clear(field)
		case field.IsList() && field.Message() != nil:
			for index := range value.List().Len() {
				clearLocations(value.List().Get(index).Message())
			}
		case !field.IsMap() && field.Message() != nil:
			clearLocations(value.Message())
		}
		return true
	})
}

func oneRowStatement(statement *pg_query.Node) bool {
	selected := statement.GetSelectStmt()
	if !plainSelect(selected) {
		return false
	}
	if len(selected.GetFromClause()) == 0 && selected.GetWhereClause() == nil &&
		!slices.ContainsFunc(selected.GetTargetList(), func(target *pg_query.Node) bool { return !scalarExpression(target.GetResTarget().GetVal(), nil) }) {
		return true
	}
	return aggregateSelect(selected)
}

func plainSelect(selected *pg_query.SelectStmt) bool {
	return selected != nil && selected.GetIntoClause() == nil && len(selected.GetLockingClause()) == 0 && selected.GetWithClause() == nil &&
		selected.GetOp() == pg_query.SetOperation_SETOP_NONE && len(selected.GetGroupClause()) == 0 && selected.GetHavingClause() == nil &&
		selected.GetLimitCount() == nil && selected.GetLimitOffset() == nil && len(selected.GetValuesLists()) == 0 && len(selected.GetTargetList()) > 0
}

func aggregateSelect(selected *pg_query.SelectStmt) bool {
	aggregates := false
	return plainSelect(selected) && len(selected.GetWindowClause()) == 0 &&
		!slices.ContainsFunc(selected.GetTargetList(), func(target *pg_query.Node) bool {
			return !scalarExpression(target.GetResTarget().GetVal(), &aggregates)
		}) &&
		aggregates
}

var scalarFunctions = []string{"clock_timestamp", "gen_random_uuid", "hashtext", "now", "pg_advisory_xact_lock", "statement_timestamp", "transaction_timestamp"}

var aggregateFunctions = []string{"array_agg", "avg", "bool_and", "bool_or", "count", "every", "json_agg", "jsonb_agg", "jsonb_object_agg", "max", "min", "string_agg", "sum"}

func sqlFunctionName(call *pg_query.FuncCall) (string, bool) {
	var names []string
	for _, each := range call.GetFuncname() {
		names = append(names, each.GetString_().GetSval())
	}
	switch len(names) {
	case 1:
		return names[0], true
	case 2:
		return names[1], names[0] == "pg_catalog"
	}
	return "", false
}

func scalarExpression(node *pg_query.Node, aggregates *bool) bool {
	if node == nil {
		return true
	}
	all := func(nodes []*pg_query.Node) bool {
		return !slices.ContainsFunc(nodes, func(each *pg_query.Node) bool { return !scalarExpression(each, aggregates) })
	}
	switch x := node.GetNode().(type) {
	case *pg_query.Node_AConst, *pg_query.Node_ParamRef, *pg_query.Node_SqlvalueFunction:
		return true
	case *pg_query.Node_TypeCast:
		return scalarExpression(x.TypeCast.GetArg(), aggregates)
	case *pg_query.Node_AExpr:
		return scalarExpression(x.AExpr.GetLexpr(), aggregates) && scalarExpression(x.AExpr.GetRexpr(), aggregates)
	case *pg_query.Node_BoolExpr:
		return all(x.BoolExpr.GetArgs())
	case *pg_query.Node_NullTest:
		return scalarExpression(x.NullTest.GetArg(), aggregates)
	case *pg_query.Node_CoalesceExpr:
		return all(x.CoalesceExpr.GetArgs())
	case *pg_query.Node_MinMaxExpr:
		return all(x.MinMaxExpr.GetArgs())
	case *pg_query.Node_CaseExpr:
		for _, when := range x.CaseExpr.GetArgs() {
			if !scalarExpression(when.GetCaseWhen().GetExpr(), aggregates) || !scalarExpression(when.GetCaseWhen().GetResult(), aggregates) {
				return false
			}
		}
		return scalarExpression(x.CaseExpr.GetArg(), aggregates) && scalarExpression(x.CaseExpr.GetDefresult(), aggregates)
	case *pg_query.Node_SubLink:
		kind := x.SubLink.GetSubLinkType()
		return aggregates == nil && (kind == pg_query.SubLinkType_EXISTS_SUBLINK || kind == pg_query.SubLinkType_EXPR_SUBLINK)
	case *pg_query.Node_FuncCall:
		if aggregates != nil && aggregateCall(node) {
			*aggregates = true
			return true
		}
		name, catalog := sqlFunctionName(x.FuncCall)
		return catalog && x.FuncCall.GetOver() == nil && slices.Contains(scalarFunctions, name) && all(x.FuncCall.GetArgs())
	}
	return false
}

func aggregateCall(node *pg_query.Node) bool {
	call := node.GetFuncCall()
	if call == nil || call.GetOver() != nil {
		return false
	}
	name, catalog := sqlFunctionName(call)
	return catalog && slices.Contains(aggregateFunctions, name)
}

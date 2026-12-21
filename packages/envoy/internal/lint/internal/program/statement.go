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

// rowStatement reads the statement of the QueryRow that answers expression, a row: its first
// string argument, where that is a constant (a followed constant) that Postgres's own parser reads
// as one statement. one reports that the statement answers exactly one row whatever the stored
// rows hold, so its Scan never answers pgx.ErrNoRows (oneRowStatement); pin is what a stop pins it
// by where it does not (StatementPin). A statement that is no constant or does not parse is
// neither.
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

// readStatement parses sql as internal/pgmigrate parses a migration, once, into oneRowStatement's
// answer and, where that is false, the statement's pin. A parse that fails, panics or reads other
// than one statement answers neither.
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

// oneRowStop reports whether a one-row stop can hold statement (capabilitycensus's
// Census.OneRow), with the table it inserts into: only a SELECT, and an INSERT ... RETURNING with
// no ON CONFLICT of one VALUES row or of a SELECT of oneRowStatement's aggregate shape
// (aggregateSelect), whose table is "<schema>.<table>" where it names a schema. An UPDATE or a
// DELETE can match no row, any other INSERT ... SELECT can select none, and ON CONFLICT can insert
// none.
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

// statementHash is what a stop pins a statement by (capabilitycensus's Census.OneRow and
// Census.SameRead): the first 16 hexadecimal digits of the SHA-256 of its parse tree in protobuf's
// deterministic encoding, with the parser's version and every location cleared. So an edit of the
// statement changes it, a constant's among them (limit 1 to limit 0), and its spacing, its
// comments and the case of its keywords do not.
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

// clearLocations clears each location of message and of the messages it holds: a field named
// location or ending in _location, and a statement's length.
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

// oneRowStatement reports whether statement is one with no INTO and no locking clause that answers
// exactly one row: a SELECT with no FROM, WHERE, GROUP BY, HAVING, LIMIT, OFFSET, set operation or
// WITH whose select list calls no function but the named scalar ones (scalarFunctions) outside a
// scalar subselect or an exists; or one of the aggregate shape (aggregateSelect).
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

// plainSelect reports whether selected is a SELECT with a select list and no INTO, locking clause,
// WITH, set operation, GROUP BY, HAVING, LIMIT, OFFSET or VALUES.
func plainSelect(selected *pg_query.SelectStmt) bool {
	return selected != nil && selected.GetIntoClause() == nil && len(selected.GetLockingClause()) == 0 && selected.GetWithClause() == nil &&
		selected.GetOp() == pg_query.SetOperation_SETOP_NONE && len(selected.GetGroupClause()) == 0 && selected.GetHavingClause() == nil &&
		selected.GetLimitCount() == nil && selected.GetLimitOffset() == nil && len(selected.GetValuesLists()) == 0 && len(selected.GetTargetList()) > 0
}

// aggregateSelect reports whether selected answers one row by its aggregates: a plain SELECT
// (plainSelect) with no window whose select list holds an aggregate (aggregateFunctions,
// unqualified or pg_catalog's) and no column reference outside one, the aggregates wrapped in no
// more than the values scalarExpression admits, whose only functions are the named scalar ones.
func aggregateSelect(selected *pg_query.SelectStmt) bool {
	aggregates := false
	return plainSelect(selected) && len(selected.GetWindowClause()) == 0 &&
		!slices.ContainsFunc(selected.GetTargetList(), func(target *pg_query.Node) bool {
			return !scalarExpression(target.GetResTarget().GetVal(), &aggregates)
		}) &&
		aggregates
}

// scalarFunctions are the functions oneRowStatement admits in a select list with no FROM: each
// answers one value for one call.
var scalarFunctions = []string{"clock_timestamp", "gen_random_uuid", "hashtext", "now", "pg_advisory_xact_lock", "statement_timestamp", "transaction_timestamp"}

// aggregateFunctions are the aggregates oneRowStatement admits as a whole select list: each answers
// one row over any rows, none at all among them, with no GROUP BY.
var aggregateFunctions = []string{"array_agg", "avg", "bool_and", "bool_or", "count", "every", "json_agg", "jsonb_agg", "jsonb_object_agg", "max", "min", "string_agg", "sum"}

// sqlFunctionName is the name of a function call of a statement, and whether its schema is none
// or pg_catalog.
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

// scalarExpression reports whether node answers one value: a constant, a parameter, a cast, an
// operator, a CASE, COALESCE, GREATEST or LEAST, a NULL test, a value function such as
// CURRENT_TIMESTAMP, or a call of a named scalar function (scalarFunctions) on such values. With
// aggregates nil, in a select list with no FROM, a scalar subselect or an exists (any statement in
// either) is one too. With aggregates given, over a FROM with no GROUP BY, a call of a named
// aggregate (aggregateCall) is one too, whatever its arguments, and marks aggregates; a subselect
// is not, since it may read the FROM's columns outside an aggregate.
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

// aggregateCall reports whether node is a call of a named aggregate (aggregateFunctions),
// unqualified or pg_catalog's, with no window.
func aggregateCall(node *pg_query.Node) bool {
	call := node.GetFuncCall()
	if call == nil || call.GetOver() != nil {
		return false
	}
	name, catalog := sqlFunctionName(call)
	return catalog && slices.Contains(aggregateFunctions, name)
}

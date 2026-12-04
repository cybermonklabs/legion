package sqltree

import (
	"encoding/json"
	"errors"
	"fmt"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// RawParseMode values from PostgreSQL's parser/parser.h, decoded as JSON numbers.
const (
	parseStatement   float64 = 0
	parseExpression  float64 = 2
	parseAssignment1 float64 = 3
	parseAssignment2 float64 = 4
	parseAssignment3 float64 = 5
)

// WalkBody reads a CREATE FUNCTION, CREATE PROCEDURE or DO body. It passes
// SQL-standard bodies to visitTree and each quoted or PL/pgSQL SQL fragment to visitSQL.
func WalkBody(stmt *pg.Node, source string, visitSQL func(string) error, visitTree func(protoreflect.Message) error) error {
	var language, quoted string
	var hasBody bool
	if fn := stmt.GetCreateFunctionStmt(); fn != nil {
		if fn.SqlBody != nil {
			return visitTree(fn.SqlBody.ProtoReflect())
		}
		language, quoted, hasBody = functionBody(fn)
	} else if block := stmt.GetDoStmt(); block != nil {
		language = "plpgsql"
		for _, option := range block.Args {
			if opt := option.GetDefElem(); opt.GetDefname() == "language" {
				language = opt.Arg.GetString_().GetSval()
			}
		}
	} else {
		return errors.New("expected a function, procedure or DO block")
	}
	switch language {
	case "sql":
		if !hasBody {
			return errors.New("expected a quoted SQL function body")
		}
		return visitSQL(quoted)
	case "plpgsql":
		return WalkPLpgSQL(source, visitSQL)
	default:
		return fmt.Errorf("cannot read language %q", language)
	}
}

func functionBody(fn *pg.CreateFunctionStmt) (language, quoted string, ok bool) {
	language = "sql"
	for _, option := range fn.Options {
		opt := option.GetDefElem()
		switch opt.GetDefname() {
		case "language":
			language = opt.Arg.GetString_().GetSval()
		case "as":
			if items := opt.Arg.GetList().GetItems(); len(items) == 1 && items[0].GetString_() != nil {
				quoted, ok = items[0].GetString_().Sval, true
			}
		}
	}
	return language, quoted, ok
}

// WalkPLpgSQL parses a PL/pgSQL function, procedure or DO block and visits its SQL.
func WalkPLpgSQL(source string, visitSQL func(string) error) error {
	encoded, err := pgquery.ParsePlPgSqlToJSON(source)
	if err != nil {
		return err
	}
	function, err := DecodePLpgSQLFunction([]byte(encoded))
	if err != nil {
		return err
	}
	return plpgSQLVisitor(visitSQL).walk(function)
}

// Every PL/pgSQL expression wraps SQL text with its parse mode. Dynamic query
// positions execute the value of the expression, rather than the expression itself.
type plpgSQLVisitor func(string) error

func (visit plpgSQLVisitor) walk(node any) error {
	switch n := node.(type) {
	case []any:
		for _, item := range n {
			if err := visit.walk(item); err != nil {
				return err
			}
		}
	case map[string]any:
		for key, value := range n {
			var err error
			switch key {
			case "PLpgSQL_expr":
				err = visit.expression(value)
			case "PLpgSQL_stmt_dynexecute", "PLpgSQL_stmt_dynfors":
				err = visit.dynamic(value, "query")
			case "PLpgSQL_stmt_return_query", "PLpgSQL_stmt_open":
				err = visit.dynamic(value, "dynquery")
			default:
				err = visit.walk(value)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (visit plpgSQLVisitor) expression(value any) error {
	expr, _ := value.(map[string]any)
	sql, ok := expr["query"].(string)
	if !ok {
		return errors.New("PLpgSQL_expr has no query")
	}
	switch mode := expr["parseMode"]; mode {
	case parseStatement:
		return visit(sql)
	case parseExpression:
		return visit("SELECT " + sql)
	case parseAssignment1, parseAssignment2, parseAssignment3:
		left, right, err := assignmentParts(sql)
		if err != nil {
			return err
		}
		return visit("SELECT " + left + ", " + right)
	default:
		return fmt.Errorf("unknown PL/pgSQL parse mode %v", mode)
	}
}

func (visit plpgSQLVisitor) dynamic(value any, field string) error {
	stmt, _ := value.(map[string]any)
	wrapped, ok := stmt[field].(map[string]any)
	if !ok {
		if field == "query" || stmt[field] != nil {
			return errors.New("dynamic PL/pgSQL statement has no query expression")
		}
		return visit.walk(stmt)
	}
	expr, _ := wrapped["PLpgSQL_expr"].(map[string]any)
	query, ok := expr["query"].(string)
	if !ok {
		return errors.New("dynamic PL/pgSQL statement has no query text")
	}
	tree, err := pgquery.Parse("SELECT (" + query + "\n)")
	if err != nil {
		return fmt.Errorf("parse EXECUTE expression: %w", err)
	}
	if len(tree.Stmts) != 1 {
		return errors.New("expected one EXECUTE expression")
	}
	targets := tree.Stmts[0].Stmt.GetSelectStmt().GetTargetList()
	if len(targets) != 1 {
		return errors.New("expected one EXECUTE expression")
	}
	sql, ok := ConstantString(targets[0].GetResTarget().GetVal())
	if !ok {
		return errors.New("EXECUTE uses a non-constant string")
	}
	if err := visit(sql); err != nil {
		return fmt.Errorf("constant EXECUTE: %w", err)
	}
	// The constant has no calls, but the USING arguments and loop body may.
	for key, child := range stmt {
		if key != field {
			if err := visit.walk(child); err != nil {
				return err
			}
		}
	}
	return nil
}

// DecodePLpgSQLFunction reads one function from PostgreSQL's PL/pgSQL JSON.
func DecodePLpgSQLFunction(encoded []byte) (map[string]any, error) {
	var tree []struct {
		Function map[string]any `json:"PLpgSQL_function"`
	}
	if err := json.Unmarshal(encoded, &tree); err != nil {
		return nil, err
	}
	if len(tree) != 1 || len(tree[0].Function) == 0 {
		return nil, errors.New("expected one PLpgSQL_function node")
	}
	return tree[0].Function, nil
}

// assignmentParts splits a PL/pgSQL assignment so both expressions can be parsed.
func assignmentParts(sql string) (left, right string, err error) {
	scan, err := pgquery.Scan(sql)
	if err != nil {
		return "", "", err
	}
	// The target may call a function in an array subscript. An equals sign inside that
	// subscript is not the assignment operator.
	depth := 0
	for _, token := range scan.Tokens {
		switch token.Token {
		case pg.Token_ASCII_40, pg.Token_ASCII_91: // ( [
			depth++
		case pg.Token_ASCII_41, pg.Token_ASCII_93: // ) ]
			depth--
		case pg.Token_COLON_EQUALS, pg.Token_ASCII_61:
			if depth == 0 {
				return sql[:token.Start], sql[token.End:], nil
			}
		}
	}
	return "", "", errors.New("PL/pgSQL assignment has no assignment operator")
}

// ConstantString reads a literal string, including concatenations and casts to text.
func ConstantString(n *pg.Node) (string, bool) {
	if s := n.GetAConst().GetSval(); s != nil {
		return s.Sval, true
	}
	if op := n.GetAExpr(); op != nil && op.Kind == pg.A_Expr_Kind_AEXPR_OP && len(op.Name) == 1 && op.Name[0].GetString_().GetSval() == "||" {
		left, leftOK := ConstantString(op.Lexpr)
		right, rightOK := ConstantString(op.Rexpr)
		if leftOK && rightOK {
			return left + right, true
		}
	}
	if cast := n.GetTypeCast(); cast != nil && len(cast.TypeName.Typmods) == 0 && len(cast.TypeName.ArrayBounds) == 0 {
		names := cast.TypeName.Names
		if len(names) == 1 && names[0].GetString_().GetSval() == "text" ||
			len(names) == 2 && names[0].GetString_().GetSval() == "pg_catalog" && names[1].GetString_().GetSval() == "text" {
			return ConstantString(cast.Arg)
		}
	}
	return "", false
}

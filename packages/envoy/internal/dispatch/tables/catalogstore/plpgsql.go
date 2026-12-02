package catalogstore

import (
	"encoding/json"
	"fmt"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
)

// RawParseMode in PostgreSQL's parser/parser.h. The exported SQL parser uses mode 0.
const (
	parseStatement   = 0
	parseExpression  = 2
	parseAssignment1 = 3
	parseAssignment2 = 4
	parseAssignment3 = 5
)

func (b body) readPLpgSQL(definition string) error {
	source, err := pgquery.ParsePlPgSqlToJSON(definition)
	if err != nil {
		return err
	}
	var tree []struct {
		Function map[string]any `json:"PLpgSQL_function"`
	}
	if err := json.Unmarshal([]byte(source), &tree); err != nil {
		return err
	}
	if len(tree) != 1 || len(tree[0].Function) == 0 {
		return fmt.Errorf("expected one PLpgSQL_function node")
	}
	return b.walkPLpgSQL(tree[0].Function)
}

// The parser wraps every SQL fragment (also conditions, defaults, cursor queries, and USING
// expressions) in a PLpgSQL_expr. Dynamic query positions additionally execute the string.
func (b body) walkPLpgSQL(node any) error {
	switch n := node.(type) {
	case []any:
		for _, item := range n {
			if err := b.walkPLpgSQL(item); err != nil {
				return err
			}
		}
	case map[string]any:
		for key, value := range n {
			var err error
			switch key {
			case "PLpgSQL_expr":
				err = b.readPLExpression(value)
			case "PLpgSQL_stmt_dynexecute", "PLpgSQL_stmt_dynfors":
				err = b.readPLDynamic(value, "query")
			case "PLpgSQL_stmt_return_query", "PLpgSQL_stmt_open":
				err = b.readPLDynamic(value, "dynquery")
			default:
				err = b.walkPLpgSQL(value)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (b body) readPLExpression(value any) error {
	expr, _ := value.(map[string]any)
	sql, ok := expr["query"].(string)
	if !ok {
		return fmt.Errorf("PLpgSQL_expr has no query")
	}
	switch expr["parseMode"] {
	case float64(parseStatement):
		return b.readSQL(sql)
	case float64(parseExpression):
		return b.readSQL("SELECT " + sql)
	case float64(parseAssignment1), float64(parseAssignment2), float64(parseAssignment3):
		return b.readPLAssignment(sql)
	default:
		return fmt.Errorf("unknown PL/pgSQL parse mode %v", expr["parseMode"])
	}
}

func (b body) readPLAssignment(sql string) error {
	scan, err := pgquery.Scan(sql)
	if err != nil {
		return err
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
				return b.readSQL("SELECT " + sql[:token.Start] + ", " + sql[token.End:])
			}
		}
	}
	return fmt.Errorf("PL/pgSQL assignment has no assignment operator")
}

func (b body) readPLDynamic(value any, field string) error {
	stmt, _ := value.(map[string]any)
	wrapped, ok := stmt[field].(map[string]any)
	if !ok {
		if field == "query" || stmt[field] != nil {
			return fmt.Errorf("dynamic PL/pgSQL statement has no query expression")
		}
		return b.walkPLpgSQL(stmt)
	}
	expr, _ := wrapped["PLpgSQL_expr"].(map[string]any)
	query, ok := expr["query"].(string)
	if !ok {
		return fmt.Errorf("dynamic PL/pgSQL statement has no query text")
	}
	tree, err := pgquery.Parse("SELECT (" + query + "\n)")
	if err != nil {
		return fmt.Errorf("parse EXECUTE expression: %w", err)
	}
	if len(tree.Stmts) != 1 {
		return fmt.Errorf("expected one EXECUTE expression")
	}
	targets := tree.Stmts[0].Stmt.GetSelectStmt().GetTargetList()
	if len(targets) != 1 {
		return fmt.Errorf("expected one EXECUTE expression")
	}
	sql, ok := constantString(targets[0].GetResTarget().GetVal())
	if !ok {
		return fmt.Errorf("EXECUTE uses a non-constant string")
	}
	if err := b.readSQL(sql); err != nil {
		return fmt.Errorf("parse constant EXECUTE: %w", err)
	}
	// The constant expression itself has no calls; its USING arguments may.
	delete(stmt, field)
	return b.walkPLpgSQL(stmt)
}

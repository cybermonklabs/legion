package catalogstore

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
)

func (b body) readPLpgSQL(definition string) error {
	function, err := sqltree.ParsePLpgSQLFunction(definition)
	if err != nil {
		return err
	}
	return b.walkPLpgSQL(function)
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
	case sqltree.ParseStatement:
		return b.readSQL(sql)
	case sqltree.ParseExpression:
		return b.readSQL("SELECT " + sql)
	case sqltree.ParseAssignment1, sqltree.ParseAssignment2, sqltree.ParseAssignment3:
		left, right, err := sqltree.AssignmentParts(sql)
		if err != nil {
			return err
		}
		return b.readSQL("SELECT " + left + ", " + right)
	default:
		return fmt.Errorf("unknown PL/pgSQL parse mode %v", expr["parseMode"])
	}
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

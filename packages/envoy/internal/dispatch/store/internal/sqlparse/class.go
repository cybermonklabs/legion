// Package sqlparse classes PostgreSQL parse trees for tests and classcorpus only.
package sqlparse

import (
	"encoding/json"
	"fmt"

	pgquery "github.com/wasilibs/go-pgquery/parser"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

// Normalize replaces SQL literals with parameters using libpg_query.
func Normalize(sql string) (string, error) {
	return pgquery.Normalize(sql)
}

// Utility reports whether any top-level statement is not a SELECT, INSERT, UPDATE, DELETE or MERGE.
func Utility(sql string) (bool, error) {
	var tree struct {
		Stmts []struct{ Stmt map[string]struct{} }
	}
	if err := parse(sql, &tree); err != nil {
		return false, err
	}
	for _, stmt := range tree.Stmts {
		for kind := range stmt.Stmt {
			switch kind {
			case "SelectStmt", "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt":
			default:
				return true, nil
			}
		}
	}
	return false, nil
}

// ClassOf reads the parse tree independently of the production lexer.
func ClassOf(sql string, function sqlclass.Function) (sqlclass.Class, error) {
	var tree struct {
		Stmts []struct{ Stmt map[string]any }
	}
	if err := parse(sql, &tree); err != nil {
		return sqlclass.Write, err
	}
	p := parsedEffects{function: function}
	for _, stmt := range tree.Stmts {
		p.statement(stmt.Stmt)
	}
	switch {
	case p.write:
		return sqlclass.Write, nil
	case p.copy:
		return sqlclass.Copy, nil
	case p.bookkeeping:
		return sqlclass.Bookkeeping, nil
	case p.lock:
		return sqlclass.Lock, nil
	default:
		return sqlclass.Read, nil
	}
}

func parse(sql string, tree any) error {
	parsed, err := pgquery.ParseToJSON(sql)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(parsed), tree); err != nil {
		return fmt.Errorf("decode parse tree: %w", err)
	}
	return nil
}

type parsedEffects struct {
	function                       sqlclass.Function
	write, copy, bookkeeping, lock bool
}

func (p *parsedEffects) statement(stmt map[string]any) {
	for kind, payload := range stmt {
		fields, _ := payload.(map[string]any)
		switch kind {
		case "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt":
			p.target(fields["relation"])
		case "TruncateStmt":
			for _, relation := range fields["relations"].([]any) {
				p.target(relation.(map[string]any)["RangeVar"])
			}
		case "CopyStmt":
			from, _ := fields["is_from"].(bool)
			p.copy = p.copy || from
			p.write = p.write || !from
		case "LockStmt":
			p.lock = true
		case "SelectStmt", "VariableShowStmt", "VariableSetStmt":
		default:
			p.write = true
		}
		p.walk(payload)
	}
}

func (p *parsedEffects) target(node any) {
	relation, _ := node.(map[string]any)
	name, _ := relation["relname"].(string)
	if sqlclass.IsBookkeepingTable(name) {
		p.bookkeeping = true
	} else {
		p.write = true
	}
}

func (p *parsedEffects) walk(node any) {
	switch n := node.(type) {
	case []any:
		for _, child := range n {
			p.walk(child)
		}
	case map[string]any:
		for kind, child := range n {
			switch kind {
			case "CommonTableExpr":
				fields, _ := child.(map[string]any)
				query, _ := fields["ctequery"].(map[string]any)
				p.statement(query)
				continue
			case "LockingClause":
				p.lock = true
			case "FuncCall":
				fields := child.(map[string]any)
				names := fields["funcname"].([]any)
				last := names[len(names)-1].(map[string]any)["String"].(map[string]any)["sval"].(string)
				switch sqlclass.Call(last, p.function) {
				case sqlclass.Write:
					p.write = true
				case sqlclass.Lock:
					p.lock = true
				}
			}
			p.walk(child)
		}
	}
}

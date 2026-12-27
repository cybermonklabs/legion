package sqltree

import (
	"encoding/json"
	"errors"
	"regexp"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
)

// FunctionBody reads the language and quoted body options of CREATE FUNCTION.
// SQL-standard BEGIN ATOMIC and RETURN bodies are already parsed in fn.SqlBody.
func FunctionBody(fn *pg.CreateFunctionStmt) (language, quoted string, ok bool) {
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

var rowType = regexp.MustCompile(`(?i)[\w$."]+%rowtype\b`)

// ParsePLpgSQLFunction parses a PL/pgSQL function, procedure or DO block.
func ParsePLpgSQLFunction(source string) (map[string]any, error) {
	encoded, err := pgquery.ParsePlPgSqlToJSON(rowType.ReplaceAllString(source, "record"))
	if err != nil {
		return nil, err
	}
	return DecodePLpgSQLFunction([]byte(encoded))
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

var unchangedRow = regexp.MustCompile(`(?i)^[\s(]*(?:new|old|null|coalesce\s*\(\s*(?:new|old)\s*,\s*(?:new|old)\s*\))[\s)]*$`)

// ChangesNewRow reports whether a PL/pgSQL trigger function makes its new row, or a field of it, the
// target of an assignment, an INTO, a loop or GET DIAGNOSTICS, or returns a row of its own.
func ChangesNewRow(function map[string]any) bool {
	row, trigger := function["new_varno"].(float64)
	if !trigger {
		return false
	}
	datums, _ := function["datums"].([]any)
	inNewRow := func(number float64) bool {
		for range datums {
			if number == row || number < 0 || int(number) >= len(datums) {
				break
			}
			datum, _ := datums[int(number)].(map[string]any)
			field, _ := datum["PLpgSQL_recfield"].(map[string]any)
			parent, held := field["recparentno"].(float64)
			if !held {
				break
			}
			number = parent
		}
		return number == row
	}
	var changes func(node any, target bool) bool
	changes = func(node any, target bool) bool {
		switch value := node.(type) {
		case []any:
			for _, item := range value {
				if changes(item, target) {
					return true
				}
			}
		case map[string]any:
			for key, item := range value {
				if number, plain := item.(float64); plain {
					if (key == "varno" || key == "target" || target && key == "dno") && inNewRow(number) {
						return true
					}
					continue
				}
				if key == "PLpgSQL_stmt_return" {
					statement, _ := item.(map[string]any)
					wrapped, _ := statement["expr"].(map[string]any)
					expression, _ := wrapped["PLpgSQL_expr"].(map[string]any)
					if query, _ := expression["query"].(string); !unchangedRow.MatchString(query) {
						return true
					}
					continue
				}
				if changes(item, target || key == "target" || key == "var") {
					return true
				}
			}
		}
		return false
	}
	return changes(function["action"], false)
}

// AssignmentParts splits a PL/pgSQL assignment so both expressions can be parsed.
func AssignmentParts(sql string) (left, right string, err error) {
	scan, err := pgquery.Scan(sql)
	if err != nil {
		return "", "", err
	}
	depth := 0
	for _, token := range scan.Tokens {
		switch token.Token {
		case pg.Token_ASCII_40, pg.Token_ASCII_91:
			depth++
		case pg.Token_ASCII_41, pg.Token_ASCII_93:
			depth--
		case pg.Token_COLON_EQUALS, pg.Token_ASCII_61:
			if depth == 0 {
				return sql[:token.Start], sql[token.End:], nil
			}
		}
	}
	return "", "", errors.New("PL/pgSQL assignment has no assignment operator")
}

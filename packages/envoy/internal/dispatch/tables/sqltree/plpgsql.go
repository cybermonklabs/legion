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

// The parser has no catalog, so it knows no field of a variable declared as a table's row type. It
// reads the fields of a record.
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

// AssignmentParts splits a PL/pgSQL assignment so both expressions can be parsed.
func AssignmentParts(sql string) (left, right string, err error) {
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

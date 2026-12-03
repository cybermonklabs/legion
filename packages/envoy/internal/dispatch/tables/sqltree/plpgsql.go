package sqltree

import (
	"encoding/json"
	"errors"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
)

// RawParseMode values from PostgreSQL's parser/parser.h, decoded as JSON numbers.
const (
	ParseStatement   float64 = 0
	ParseExpression  float64 = 2
	ParseAssignment1 float64 = 3
	ParseAssignment2 float64 = 4
	ParseAssignment3 float64 = 5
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

// ParsePLpgSQLFunction parses a PL/pgSQL CREATE FUNCTION or DO statement.
func ParsePLpgSQLFunction(source string) (map[string]any, error) {
	encoded, err := pgquery.ParsePlPgSqlToJSON(source)
	if err != nil {
		return nil, err
	}
	return DecodePLpgSQLFunction([]byte(encoded))
}

var ErrPLpgSQLFunction = errors.New("expected one PLpgSQL_function node")

// DecodePLpgSQLFunction reads one function from PostgreSQL's PL/pgSQL JSON.
func DecodePLpgSQLFunction(encoded []byte) (map[string]any, error) {
	var tree []struct {
		Function map[string]any `json:"PLpgSQL_function"`
	}
	if err := json.Unmarshal(encoded, &tree); err != nil {
		return nil, err
	}
	if len(tree) != 1 || len(tree[0].Function) == 0 {
		return nil, ErrPLpgSQLFunction
	}
	return tree[0].Function, nil
}

// AssignmentParts splits a PL/pgSQL assignment so callers can parse both expressions.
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

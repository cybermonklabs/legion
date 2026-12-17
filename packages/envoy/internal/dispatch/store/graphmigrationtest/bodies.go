package graphmigrationtest

import (
	"encoding/json"
	"regexp"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
)

// graphDefinition is a function or procedure a migration defines, at any depth: the parts of its
// name as written, its executable bodies and its CREATE FUNCTION statement.
type graphDefinition struct {
	name      []string
	bodies    []sqlStatement
	statement sqlStatement
}

// graphDefinitions collects the functions and procedures statements define, in their own text and
// in executable bodies. includeDDL leaves out an approved protocol replacement, which only that
// mode exempts.
func graphDefinitions(statements []sqlStatement, includeDDL bool) []graphDefinition {
	var definitions []graphDefinition
	var collect func([]sqlStatement)
	collect = func(statements []sqlStatement) {
		for _, s := range statements {
			if s.node != "CreateFunctionStmt" && s.node != "DoStmt" {
				continue
			}
			bodies, _ := executableBodies(s)
			if s.node == "CreateFunctionStmt" {
				function := s.tree.GetCreateFunctionStmt()
				parts := names(function.GetFuncname())
				if len(parts) == 0 || (includeDDL && protocolReplacement(function, parts[len(parts)-1])) {
					continue
				}
				definitions = append(definitions, graphDefinition{parts, bodies, s})
			}
			collect(bodies)
		}
	}
	collect(statements)
	return definitions
}

// functionLanguage is the lower-case language a CREATE FUNCTION names, "" where it names none.
func functionLanguage(f *pg_query.CreateFunctionStmt) string {
	for _, option := range f.GetOptions() {
		if e := option.GetDefElem(); e.GetDefname() == "language" {
			return strings.ToLower(e.GetArg().GetString_().GetSval())
		}
	}
	return ""
}

// plpgsqlFunction reads input, the text of one PL/pgSQL CREATE FUNCTION, with libpg_query's
// PL/pgSQL parser into its decoded JSON tree, reading a %ROWTYPE as record (plpgsqlRowType). Its
// failure says why it has none: the parser refused input, or returned JSON that does not decode.
func plpgsqlFunction(input string) (parsed any, failure string) {
	encoded, err := pgquery.ParsePlPgSqlToJSON(plpgsqlRowType.ReplaceAllString(input, "record"))
	if err != nil {
		return nil, "PL/pgSQL body does not parse"
	}
	if err := json.Unmarshal([]byte(encoded), &parsed); err != nil {
		return nil, "PL/pgSQL parser returned an unreadable body"
	}
	return parsed, ""
}

// executableBodies uses PostgreSQL's SQL and PL/pgSQL parsers. Alongside executable SQL it keeps
// the PL/pgSQL parser's exception/transaction-control node kinds for S1. Dynamic SQL is the query
// field of EXECUTE and FOR … IN EXECUTE and the dynquery field of OPEN … FOR EXECUTE and RETURN
// QUERY EXECUTE: it must be one constant string, and the statements that string parses to are
// returned. Every other expression, USING parameters and loop bodies included, is read as ordinary
// SQL. No unparsed body is silently treated as safe.
func executableBodies(s sqlStatement) ([]sqlStatement, string) {
	var options []*pg_query.Node
	if s.node == "CreateFunctionStmt" {
		options = s.tree.GetCreateFunctionStmt().GetOptions()
	} else {
		options = s.tree.GetDoStmt().GetArgs()
	}
	language, body := "", ""
	for _, option := range options {
		e := option.GetDefElem()
		switch e.GetDefname() {
		case "language":
			language = strings.ToLower(e.GetArg().GetString_().GetSval())
		case "as":
			if s.node == "DoStmt" {
				body = e.GetArg().GetString_().GetSval()
			} else {
				items := e.GetArg().GetList().GetItems()
				if len(items) != 1 {
					return nil, "function body is not one readable SQL string"
				}
				body = items[0].GetString_().GetSval()
			}
		}
	}
	if language == "" && s.node == "DoStmt" {
		language = "plpgsql"
	}
	if s.node == "CreateFunctionStmt" && (language == "" || language == "sql") && s.tree.GetCreateFunctionStmt().GetSqlBody() != nil {
		node := s.tree.GetCreateFunctionStmt().GetSqlBody()
		kind, _, ok := nodeOf(node)
		if !ok {
			return nil, "SQL-standard body is unreadable"
		}
		return []sqlStatement{{node: kind, tree: node}}, ""
	}
	switch language {
	case "sql":
		statements, ok := graphStatements(body)
		if !ok {
			return nil, "SQL function body does not parse"
		}
		return statements, ""
	case "plpgsql":
		input := s.text
		if s.node == "DoStmt" {
			input = "create function graph_reader_body() returns void language plpgsql as '" + strings.ReplaceAll(body, "'", "''") + "'"
		}
		parsed, failure := plpgsqlFunction(input)
		if failure != "" {
			return nil, failure
		}
		var statements []sqlStatement
		var visit func(any, bool)
		visit = func(value any, dynamic bool) {
			if failure != "" {
				return
			}
			switch node := value.(type) {
			case []any:
				for _, child := range node {
					visit(child, dynamic)
				}
			case map[string]any:
				if expr, ok := node["PLpgSQL_expr"].(map[string]any); ok {
					query, ok := expr["query"].(string)
					if !ok {
						failure = "PL/pgSQL expression has no readable SQL"
						return
					}
					read, ok := graphStatements(query)
					if !ok {
						read, ok = graphStatements("select " + query)
					}
					if !ok {
						if _, rhs, assigned := strings.Cut(query, ":="); assigned {
							read, ok = graphStatements("select " + rhs)
						}
					}
					if !ok {
						failure = "PL/pgSQL SQL expression does not parse"
						return
					}
					if dynamic {
						if len(read) != 1 || read[0].node != "SelectStmt" || len(read[0].tree.GetSelectStmt().GetTargetList()) != 1 {
							failure = "PL/pgSQL EXECUTE computes its SQL"
							return
						}
						literal, ok := bareString(read[0].tree.GetSelectStmt().GetTargetList()[0].GetResTarget().GetVal())
						if !ok {
							failure = "PL/pgSQL EXECUTE computes its SQL"
							return
						}
						read, ok = graphStatements(literal)
						if !ok {
							failure = "PL/pgSQL EXECUTE literal does not parse"
							return
						}
					}
					statements = append(statements, read...)
					return
				}
				for key, child := range node {
					// dynamicField is the one field of key's statement kind that holds SQL the
					// statement computes at run time; "" for every other kind.
					dynamicField := ""
					switch key {
					case "PLpgSQL_exception_block", "PLpgSQL_stmt_commit", "PLpgSQL_stmt_rollback":
						statements = append(statements, sqlStatement{node: key})
					case "PLpgSQL_stmt_dynexecute", "PLpgSQL_stmt_dynfors":
						dynamicField = "query"
					case "PLpgSQL_stmt_open", "PLpgSQL_stmt_return_query":
						dynamicField = "dynquery"
					}
					if dynamicField == "" {
						visit(child, false)
						continue
					}
					fields, ok := child.(map[string]any)
					if !ok {
						failure = "PL/pgSQL parser returned an unreadable body"
						return
					}
					for field, value := range fields {
						visit(value, field == dynamicField)
					}
				}
			}
		}
		visit(parsed, false)
		return statements, failure
	default:
		return nil, "function or procedure language is neither sql nor plpgsql"
	}
}

// plpgsqlRowType matches a %ROWTYPE type reference. libpg_query's PL/pgSQL parser has no catalog,
// so it cannot read a field of such a variable (`p.kind := …` fails with "p.kind" is not a known
// variable); a record variable parses the same statements, and a variable's type writes nothing.
var plpgsqlRowType = regexp.MustCompile(`(?i)(?:"[^"]+"|[a-z_][a-z0-9_$]*)(?:\s*\.\s*(?:"[^"]+"|[a-z_][a-z0-9_$]*))*\s*%\s*rowtype\b`)

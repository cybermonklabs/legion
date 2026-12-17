package graphmigrationtest

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The refusals of a PL/pgSQL EXECUTE whose SQL the reader cannot read as one literal: each names
// the static form that it can read.
const (
	computedExecuteRefusal   = "PL/pgSQL EXECUTE computes its SQL; write it as one static statement, or as format() with a literal template"
	formatRawRefusal         = "PL/pgSQL EXECUTE format() puts a %s argument into its SQL as raw text; use %I for a name and %L for a value"
	formatTemplateRefusal    = "PL/pgSQL EXECUTE format() template does not parse with its arguments in place"
	formatTokenRefusal       = "PL/pgSQL EXECUTE format() puts a %I or %L inside a string, a quoted identifier, a dollar quote or a comment of its template, where the quote it adds closes that text and the argument runs as SQL; put the specifier where a name or a value stands on its own"
	formatNamesObjectRefusal = "PL/pgSQL EXECUTE format() puts an argument where SQL names a relation, sequence or function; name the object in the template"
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
// PL/pgSQL parser into its decoded JSON tree, reading a %ROWTYPE as record (plpgsqlRowTypes). Its
// failure says why it has none: the parser refused input, or returned JSON that does not decode.
func plpgsqlFunction(input string) (parsed any, failure string) {
	encoded, err := pgquery.ParsePlPgSqlToJSON(plpgsqlRowTypes(input))
	if err != nil {
		return nil, "PL/pgSQL body does not parse"
	}
	if err := json.Unmarshal([]byte(encoded), &parsed); err != nil {
		return nil, "PL/pgSQL parser returned an unreadable body"
	}
	return parsed, ""
}

// plpgsqlRowTypes rewrites each %ROWTYPE type reference in the body of input, one CREATE
// FUNCTION, to record. libpg_query's PL/pgSQL parser has no catalog, so it cannot read a field of
// such a variable (`p.kind := …` fails with "p.kind" is not a known variable); a record variable
// parses the same statements, and a variable's type writes nothing. The body is read by the SQL
// scanner's tokens, so a reference is only a run of names, each a word or one quoted identifier,
// joined by dots and followed by % and the bare word rowtype: a quoted identifier or a string,
// "%rowtype" among them, is one token and never part of one. A body the scanner refuses, or with
// no reference, leaves input as it is, and the statement is deparsed only when its body changed.
func plpgsqlRowTypes(input string) string {
	tree, err := pgmigrate.ParseTree(input)
	if err != nil || len(tree.GetStmts()) != 1 {
		return input
	}
	var body *pg_query.String
	for _, option := range tree.GetStmts()[0].GetStmt().GetCreateFunctionStmt().GetOptions() {
		if e := option.GetDefElem(); e.GetDefname() == "as" {
			if items := e.GetArg().GetList().GetItems(); len(items) == 1 {
				body = items[0].GetString_()
			}
		}
	}
	if body == nil {
		return input
	}
	text := body.GetSval()
	scanned, err := pgquery.Scan(text)
	if err != nil {
		return input
	}
	tokens := scanned.GetTokens()
	name := func(token *pg_query.ScanToken) bool {
		return token.GetToken() == pg_query.Token_IDENT || token.GetKeywordKind() != pg_query.KeywordKind_NO_KEYWORD
	}
	var rewritten strings.Builder
	last := 0
	for i := 1; i+1 < len(tokens); i++ {
		word := tokens[i+1]
		if tokens[i].GetToken() != pg_query.Token_ASCII_37 || word.GetToken() != pg_query.Token_IDENT || !strings.EqualFold(text[word.GetStart():word.GetEnd()], "rowtype") || !name(tokens[i-1]) {
			continue
		}
		start := i - 1
		for start >= 2 && tokens[start-1].GetToken() == pg_query.Token_ASCII_46 && name(tokens[start-2]) {
			start -= 2
		}
		if int(tokens[start].GetStart()) < last {
			continue
		}
		rewritten.WriteString(text[last:tokens[start].GetStart()])
		rewritten.WriteString("record")
		last = int(word.GetEnd())
	}
	if last == 0 {
		return input
	}
	rewritten.WriteString(text[last:])
	body.Sval = rewritten.String()
	deparsed, err := pgquery.Deparse(tree)
	if err != nil {
		return input
	}
	return deparsed
}

// The words the reader puts in place of a format() template's arguments: formatArgument for each
// %I, and formatValue, quoted, for each %L (formatTemplate). They differ so the token scan can
// hold each to its own kind, a bare identifier and a whole string.
const (
	formatArgument = "graph_reader_format_argument"
	formatValue    = "graph_reader_format_value"
)

// formatSpecifier matches one format() specifier: an optional argument position, the - flag and a
// width, then s, I, L or %; or a lone % that begins none.
var formatSpecifier = regexp.MustCompile(`%(?:[0-9]+\$)?-?(?:[0-9]+|\*(?:[0-9]+\$)?)?[sIL%]|%`)

// formatCallFields is the fields a format() call an EXECUTE reads may set: no aggregate, window,
// filter or VARIADIC form.
var formatCallFields = &fieldList{kind: "FuncCall", fields: []string{"funcname", "args", "funcformat", "location"}}

// formatTemplate reads value, the SQL an EXECUTE runs, as format() or pg_catalog.format() of a
// literal template, and answers that template with formatArgument in place of each argument. Its
// failure is computedExecuteRefusal for any other value, formatRawRefusal for %s, which puts its
// argument in as raw SQL that may hold whole statements, and formatTemplateRefusal for any other
// specifier but %I, %L and %%. The arguments themselves are read as ordinary SQL by the caller;
// one standing where SQL names an object is refused afterwards (formatArgumentNamesObject).
func formatTemplate(value *pg_query.Node) (string, string) {
	call := value.GetFuncCall()
	parts := names(call.GetFuncname())
	if call == nil || len(call.GetArgs()) == 0 || !formatCallFields.admits(call.ProtoReflect()) ||
		!slices.Equal(parts, []string{"format"}) && !slices.Equal(parts, []string{"pg_catalog", "format"}) {
		return "", computedExecuteRefusal
	}
	template, ok := bareString(call.GetArgs()[0])
	if !ok {
		return "", computedExecuteRefusal
	}
	failure := ""
	sql := formatSpecifier.ReplaceAllStringFunc(template, func(specifier string) string {
		switch {
		case specifier == "%%":
			return "%"
		case strings.HasSuffix(specifier, "L") && len(specifier) > 1:
			return "'" + formatValue + "'"
		case strings.HasSuffix(specifier, "I") && len(specifier) > 1:
			return formatArgument
		case strings.HasSuffix(specifier, "s") && len(specifier) > 1:
			failure = formatRawRefusal
			return specifier
		}
		failure = formatTemplateRefusal
		return specifier
	})
	return sql, failure
}

// formatPlaceholdersAreWholeTokens says whether every placeholder formatTemplate put into sql is a
// token of its own: each %I a whole identifier token, and each %L a whole string token. A
// specifier inside a string constant, a quoted identifier, a dollar quote or a comment of the
// template is not: the quote %I or %L adds closes the template's own literal, so the argument's
// text runs as SQL, and a graph write in the argument would reach the database unread. It also
// answers the number of each kind the scan found, so a placeholder the scanner drops, as one in a
// comment, is refused too.
func formatPlaceholdersAreWholeTokens(sql string) (identifiers, values int, whole bool) {
	scanned, err := pgquery.Scan(sql)
	if err != nil {
		return 0, 0, false
	}
	for _, token := range scanned.GetTokens() {
		text := sql[token.GetStart():token.GetEnd()]
		switch {
		case text == formatArgument:
			if token.GetToken() != pg_query.Token_IDENT {
				return 0, 0, false
			}
			identifiers++
		case text == "'"+formatValue+"'":
			if token.GetToken() != pg_query.Token_SCONST {
				return 0, 0, false
			}
			values++
		case strings.Contains(text, formatArgument) || strings.Contains(text, formatValue):
			return 0, 0, false
		}
	}
	return identifiers, values, true
}

// formatArgumentPlaces is each place, a message and its field, where a %I argument may stand: a
// role, the database of ALTER ROLE … IN DATABASE, a column and an alias. An argument anywhere else
// may name a relation, sequence or function the reader cannot see. A %L argument is a value, so it
// stands in a literal (A_Const.sval) and nowhere else.
var (
	formatArgumentPlaces = []string{"RoleSpec.rolename", "AlterRoleSetStmt.database", "ColumnRef.fields", "ResTarget.name", "Alias.aliasname", "Alias.colnames"}
	formatValuePlaces    = []string{"A_Const.sval"}
)

// formatArgumentNamesObject says whether a placeholder stands in statements outside its own
// places, or in a literal that names a sequence or relation: an argument of nextval, setval,
// currval, pg_get_serial_sequence or a to_reg function, or a value cast to a reg type.
func formatArgumentNamesObject(statements []sqlStatement) bool {
	var visit func(m protoreflect.Message, place string, object bool) bool
	visit = func(m protoreflect.Message, place string, object bool) bool {
		kind := string(m.Descriptor().Name())
		named := false
		m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			here := place
			if kind != "Node" && kind != "List" && kind != "String" {
				here = kind + "." + string(field.Name())
			}
			inObject := object
			switch n := m.Interface().(type) {
			case *pg_query.FuncCall:
				parts := names(n.GetFuncname())
				called := ""
				if len(parts) > 0 {
					called = strings.ToLower(parts[len(parts)-1])
				}
				inObject = inObject || (field.Name() == "args" && (slices.Contains([]string{"nextval", "setval", "currval", "pg_get_serial_sequence"}, called) || strings.HasPrefix(called, "to_reg")))
			case *pg_query.TypeCast:
				parts := names(n.GetTypeName().GetNames())
				inObject = inObject || (field.Name() == "arg" && len(parts) > 0 && strings.HasPrefix(parts[len(parts)-1], "reg"))
			}
			switch {
			case field.Kind() != protoreflect.StringKind || field.IsList():
			case strings.Contains(value.String(), formatArgument):
				named = inObject || !slices.Contains(formatArgumentPlaces, here)
			case strings.Contains(value.String(), formatValue):
				named = inObject || !slices.Contains(formatValuePlaces, here)
			}
			switch {
			case field.Kind() == protoreflect.MessageKind && field.IsList():
				for i := 0; i < value.List().Len() && !named; i++ {
					named = visit(value.List().Get(i).Message(), here, inObject)
				}
			case field.Kind() == protoreflect.MessageKind && !field.IsMap():
				named = visit(value.Message(), here, inObject)
			}
			return !named
		})
		return named
	}
	return slices.ContainsFunc(statements, func(s sqlStatement) bool { return visit(s.tree.ProtoReflect(), "", false) })
}

// executableBodies uses PostgreSQL's SQL and PL/pgSQL parsers. Alongside executable SQL it keeps
// the PL/pgSQL parser's exception/transaction-control node kinds for S1. Dynamic SQL is the query
// field of EXECUTE and FOR … IN EXECUTE and the dynquery field of OPEN … FOR EXECUTE and RETURN
// QUERY EXECUTE: it must be one constant string, or format() of a constant template
// (formatTemplate) whose arguments name no relation, sequence or function
// (formatArgumentNamesObject), and the statements it parses to are returned. Every other
// expression, USING parameters and loop bodies included, is read as ordinary SQL. No unparsed body
// is silently treated as safe.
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
							failure = computedExecuteRefusal
							return
						}
						call := read
						value := call[0].tree.GetSelectStmt().GetTargetList()[0].GetResTarget().GetVal()
						literal, ok := bareString(value)
						formatted := !ok
						if formatted {
							if literal, failure = formatTemplate(value); failure != "" {
								return
							}
						}
						read, ok = graphStatements(literal)
						switch {
						case !ok && formatted:
							failure = formatTemplateRefusal
							return
						case !ok:
							failure = "PL/pgSQL EXECUTE literal does not parse"
							return
						}
						if formatted {
							// Each placeholder must be a token of its own: inside a string, a
							// quoted identifier, a dollar quote or a comment of the template, the
							// quote %I or %L adds closes it and the argument's text runs as SQL.
							if identifiers, values, whole := formatPlaceholdersAreWholeTokens(literal); !whole ||
								identifiers+values != strings.Count(literal, formatArgument)+strings.Count(literal, formatValue) {
								failure = formatTokenRefusal
								return
							}
						}
						switch {
						case formatted && formatArgumentNamesObject(read):
							failure = formatNamesObjectRefusal
							return
						case formatted:
							// The arguments are evaluated where the EXECUTE runs: read them as
							// ordinary SQL too, so a protocol call, a sequence, a setting or a
							// statistics reset among them meets the guards a static one does.
							read = append(read, call...)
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

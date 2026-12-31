package eventidtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	pganalyze "github.com/pganalyze/pg_query_go/v6"
	pgparser "github.com/wasilibs/go-pgquery/parser"
)

const referenceSessionPlaceholder = "eventidtest_session_name"

var referenceIntegerTypes = map[string]bool{"smallint": true, "integer": true, "bigint": true, "int": true}

type referenceWalker struct {
	visitor     *Visitor
	statement   string
	location    int
	plpgsqlTree json.RawMessage
	integers    map[string]bool
}

type referenceVisitorError struct{ err error }

func (e *referenceVisitorError) Error() string { return e.err.Error() }

type referenceStatement struct {
	tree json.RawMessage
	text string
	at   int
}

type referenceToken struct {
	line int
	kind pganalyze.Token
}

func referenceWalk(sql string, visitor *Visitor, parse func(string) (string, error)) error {
	tree, err := parse(sql)
	if err != nil {
		return err
	}
	return (&referenceWalker{visitor: visitor}).walkStatements(sql, tree)
}

func (w *referenceWalker) walkStatements(sql, tree string) error {
	profileDone := walkProfile.enterBase("statement decode", len(tree))
	statements, err := referenceStatements(sql, tree)
	profileDone(len(statements))
	if err != nil {
		return err
	}
	for _, statement := range statements {
		w.statement, w.location = statement.text, statement.at
		if err := w.walkSQLTree(statement.tree); err != nil {
			return err
		}
	}
	return nil
}

func referenceStatements(sql, tree string) ([]referenceStatement, error) {
	top, ok := referenceObject(json.RawMessage(tree))
	if !ok {
		return nil, fmt.Errorf("decode PostgreSQL parse tree: the tree is not an object")
	}
	stmts, present := top["stmts"]
	if !present || string(stmts) == "null" {
		return nil, nil
	}
	entries, ok := referenceArray(stmts)
	if !ok {
		return nil, fmt.Errorf("decode PostgreSQL parse tree: stmts is not a list")
	}
	statements := make([]referenceStatement, 0, len(entries))
	for _, raw := range entries {
		entry, ok := referenceObject(raw)
		if !ok {
			return nil, fmt.Errorf("decode PostgreSQL parse tree: a statement is not an object")
		}
		stmt := entry["stmt"]
		if len(stmt) == 0 {
			return nil, fmt.Errorf("PostgreSQL parse tree has an empty statement")
		}
		text, at := referenceStatementText(sql, referenceInt(entry["stmt_location"]), referenceInt(entry["stmt_len"]))
		statements = append(statements, referenceStatement{tree: stmt, text: text, at: at})
	}
	return statements, nil
}

func referenceStatementText(sql string, start, length int) (string, int) {
	if start < 0 || start >= len(sql) {
		start = 0
	}
	end := len(sql)
	if length > 0 && start+length <= len(sql) {
		end = start + length
	}
	text := sql[start:end]
	leading := len(text) - len(strings.TrimLeftFunc(text, unicode.IsSpace))
	return strings.TrimRightFunc(text[leading:], unicode.IsSpace), start + leading
}

func (w *referenceWalker) walkSQLTree(tree json.RawMessage) error {
	profileDone := walkProfile.enterBase("tree decode", len(tree))
	nodes, err := fullDecodeNodes(tree)
	profileDone(len(nodes))
	if err != nil {
		return fmt.Errorf("decode PostgreSQL parse tree: %w", err)
	}
	for _, node := range nodes {
		if visit := w.visitor.SQLNode; visit != nil {
			if err := visit(node.kind, node.body, w.statement, w.location); err != nil {
				return &referenceVisitorError{err}
			}
		}
		if visit := w.visitor.SQLNodes[node.kind]; visit != nil {
			if err := visit(node.body); err != nil {
				return &referenceVisitorError{err}
			}
		}
		switch node.kind {
		case "DoStmt":
			err = w.readRoutine(node.body, true)
		case "CreateFunctionStmt":
			err = w.readRoutine(node.body, false)
		case "FuncCall":
			err = w.readFunctionCall(node.body)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *referenceWalker) report(reason, query string, expr json.RawMessage, execute bool) error {
	if w.visitor.DynamicSQL == nil {
		return &referenceVisitorError{fmt.Errorf("unresolved %s: %s", reason, query)}
	}
	event := DynamicEvent{
		Reason: reason, Query: query, Expr: expr, Execute: execute,
		PLpgSQLTree: w.plpgsqlTree, Statement: w.statement, Location: w.location,
	}
	if err := w.visitor.DynamicSQL(event); err != nil {
		return &referenceVisitorError{err}
	}
	return nil
}

func (w *referenceWalker) readNested(sql string) error {
	walk := func() error {
		profileDone := walkProfile.enterBase("parse sql", len(sql))
		tree, err := parseSQLJSON(sql)
		profileDone(len(tree))
		if err != nil {
			walkProfile.enterBase("parse sql failed", len(sql))(0)
			return err
		}
		return (&referenceWalker{visitor: w.visitor}).walkStatements(sql, tree)
	}
	if w.visitor.NestedSQL != nil {
		return w.visitor.NestedSQL(sql, walk)
	}
	return walk()
}

func (w *referenceWalker) readNestedOrReport(sql, reason string) error {
	err := w.readNested(sql)
	if err == nil || referenceTerminal(err) {
		return err
	}
	return w.report(reason, sql, nil, false)
}

func referenceFatal(err error) bool {
	var panicked *parserPanicError
	return errors.As(err, &panicked)
}

func referenceTerminal(err error) bool {
	var visitor *referenceVisitorError
	return referenceFatal(err) || errors.As(err, &visitor)
}

func (w *referenceWalker) readFunctionCall(body json.RawMessage) error {
	call, _ := referenceObject(body)
	name := referenceFunctionName(call["funcname"])
	switch name {
	case "ts_stat":
		return w.readTextArgument(call, 0, name)
	case "ts_rewrite":
		if args, _ := referenceArray(call["args"]); len(args) == 3 {
			return nil
		}
		return w.readTextArgument(call, 1, name)
	case "dblink", "dblink_exec", "dblink_open", "dblink_send_query",
		"query_to_xml", "query_to_xml_and_xmlschema", "query_to_xmlschema":
		return w.report(name, "", nil, false)
	}
	return nil
}

func (w *referenceWalker) readTextArgument(call map[string]json.RawMessage, index int, name string) error {
	args, _ := referenceArray(call["args"])
	if index >= len(args) {
		return w.report(name, "", nil, false)
	}
	query, ok := referenceStringConstant(args[index])
	if !ok {
		return w.report(name, "", args[index], false)
	}
	return w.readNestedOrReport(query, "unreadable "+name)
}

func (w *referenceWalker) readRoutine(body json.RawMessage, isDo bool) error {
	routine, ok := referenceObject(body)
	if !ok {
		return nil
	}
	options := routine["options"]
	if isDo {
		options = routine["args"]
	}
	language, sources, asAt, ok := referenceRoutineOptions(options)
	if sqlBody, present := routine["sql_body"]; !isDo && present && len(sqlBody) > 0 && string(sqlBody) != "null" {
		if language == "" || strings.EqualFold(language, "sql") {
			return nil
		}
		return w.report("unreadable "+language+" routine", "", nil, false)
	}
	if !ok {
		return w.report("unreadable routine", "", nil, false)
	}
	if isDo && language == "" {
		language = "plpgsql"
	}
	for _, source := range sources {
		var err error
		switch strings.ToLower(language) {
		case "plpgsql":
			if isDo {
				err = w.readDoBody(source)
			} else {
				err = w.readFunctionBody(source, asAt)
			}
		case "sql":
			err = w.readNestedOrReport(source, "unreadable SQL routine")
		default:
			err = w.report("unreadable "+language+" routine", source, nil, false)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func referenceRoutineOptions(raw json.RawMessage) (language string, sources []string, asAt int, ok bool) {
	options, ok := referenceArray(raw)
	if !ok {
		return "", nil, -1, false
	}
	asAt = -1
	for _, option := range options {
		element, present := referenceMember(option, "DefElem")
		if !present {
			continue
		}
		definition, ok := referenceObject(element)
		if !ok {
			return "", nil, -1, false
		}
		switch strings.ToLower(referenceString(definition["defname"])) {
		case "language":
			language = referenceName(definition["arg"])
		case "as":
			sources = append(sources, referenceStrings(definition["arg"])...)
			if location, present := definition["location"]; present {
				asAt = referenceInt(location)
			}
		}
	}
	return language, sources, asAt, len(sources) > 0
}

func referenceStrings(raw json.RawMessage) []string {
	if value := referenceName(raw); value != "" {
		return []string{value}
	}
	list, ok := referenceNode(raw, "List")
	if !ok {
		return nil
	}
	items, ok := referenceArray(list["items"])
	if !ok {
		return nil
	}
	var values []string
	for _, item := range items {
		if value := referenceName(item); value != "" {
			values = append(values, value)
		}
	}
	return values
}

func (w *referenceWalker) readDoBody(source string) error {
	rewritten, err := referenceRowtypesAsRecord(source)
	if err != nil {
		return err
	}
	tag := "$walked_body$"
	for strings.Contains(rewritten+tag[:len(tag)-1], tag) {
		tag = tag[:len(tag)-1] + "_$"
	}
	return w.readPLpgSQL("create function walked_body() returns trigger language plpgsql as "+tag+rewritten+tag, source)
}

func (w *referenceWalker) readFunctionBody(source string, asAt int) error {
	rewritten, err := referenceRowtypesAsRecord(source)
	if err != nil {
		return err
	}
	at, found, err := referenceDollarQuotedSource(w.statement, source, asAt-w.location)
	if err != nil {
		return err
	}
	text := w.statement
	if found {
		text = w.statement[:at] + rewritten + w.statement[at+len(source):]
	}
	return w.readPLpgSQL(text, source)
}

func referenceDollarQuotedSource(statement, source string, from int) (int, bool, error) {
	if from < 0 || from > len(statement) {
		return 0, false, nil
	}
	scan, err := scanWithRecovery(statement)
	if err != nil {
		if referenceFatal(err) {
			return 0, false, err
		}
		return 0, false, nil
	}
	for _, token := range scan.GetTokens() {
		start, end := int(token.GetStart()), int(token.GetEnd())
		if token.GetToken() != pganalyze.Token_SCONST || start < from {
			continue
		}
		if start > end || end > len(statement) {
			return 0, false, nil
		}
		quoted := statement[start:end]
		if !strings.HasPrefix(quoted, "$") {
			return 0, false, nil
		}
		second := strings.IndexByte(quoted[1:], '$')
		if second < 0 {
			return 0, false, nil
		}
		tag := quoted[:second+2]
		if inner, found := strings.CutSuffix(quoted[len(tag):], tag); found && len(quoted) >= 2*len(tag) && inner == source {
			return start + len(tag), true, nil
		}
		return 0, false, nil
	}
	return 0, false, nil
}

func referenceRowtypesAsRecord(source string) (string, error) {
	scan, err := scanWithRecovery(source)
	if err != nil {
		if referenceFatal(err) {
			return "", err
		}
		return source, nil
	}
	var tokens []*pganalyze.ScanToken
	for _, token := range scan.GetTokens() {
		if kind := token.GetToken(); kind != pganalyze.Token_C_COMMENT && kind != pganalyze.Token_SQL_COMMENT {
			tokens = append(tokens, token)
		}
	}
	name := func(token *pganalyze.ScanToken) bool {
		kind := token.GetToken()
		return kind == pganalyze.Token_IDENT || kind == pganalyze.Token_UIDENT ||
			token.GetKeywordKind() != pganalyze.KeywordKind_NO_KEYWORD
	}
	spelling := func(token *pganalyze.ScanToken) string {
		start, end := int(token.GetStart()), int(token.GetEnd())
		if start < 0 || start > end || end > len(source) {
			return ""
		}
		return source[start:end]
	}
	var out strings.Builder
	copied := 0
	for at := 1; at+2 < len(tokens); at++ {
		percent, word, semicolon := tokens[at], tokens[at+1], tokens[at+2]
		if percent.GetToken() != pganalyze.Token_ASCII_37 || word.GetToken() != pganalyze.Token_IDENT ||
			!strings.EqualFold(spelling(word), "rowtype") || semicolon.GetToken() != pganalyze.Token_ASCII_59 ||
			!name(tokens[at-1]) {
			continue
		}
		first := at - 1
		for first >= 2 && tokens[first-1].GetToken() == pganalyze.Token_ASCII_46 && name(tokens[first-2]) {
			first -= 2
		}
		start, end := int(tokens[first].GetStart()), int(word.GetEnd())
		if start < copied || end > len(source) {
			continue
		}
		out.WriteString(source[copied:start])
		out.WriteString("record")
		out.WriteString(strings.Repeat("\n", strings.Count(source[start:end], "\n")))
		copied = end
	}
	out.WriteString(source[copied:])
	return out.String(), nil
}

func (w *referenceWalker) readPLpgSQL(source, body string) error {
	profileDone := walkProfile.enterBase("parse plpgsql", len(source))
	tree, err := parsePLpgSQLJSON(source)
	profileDone(len(tree))
	if err != nil {
		if referenceFatal(err) {
			return err
		}
		return w.report("unreadable PL/pgSQL routine", body, nil, false)
	}
	functions, ok := referenceArray(json.RawMessage(tree))
	if !ok {
		return fmt.Errorf("decode PL/pgSQL parse tree: the tree is not a list")
	}
	var lines []int
	integers := map[string]bool{}
	for _, raw := range functions {
		function, _ := referenceNode(raw, "PLpgSQL_function")
		loops, err := referenceCursorLoopRecords(function["action"])
		if err != nil {
			return fmt.Errorf("decode PL/pgSQL parse tree: %w", err)
		}
		datums, _ := referenceArray(function["datums"])
		for _, datum := range datums {
			kinds, _ := referenceObject(datum)
			for kind, value := range kinds {
				fields, _ := referenceObject(value)
				if line := referenceInt(fields["lineno"]); kind == "PLpgSQL_rec" && line > 0 && !loops[referenceInt(fields["dno"])] {
					lines = append(lines, line)
				}
				name := referenceString(fields["refname"])
				if name == "" {
					continue
				}
				integer := kind == "PLpgSQL_var" && referenceIntegerType(fields["datatype"])
				if previous, seen := integers[name]; seen {
					integer = integer && previous
				}
				integers[name] = integer
			}
		}
	}
	if err := w.readRecordDefaults(lines, body); err != nil {
		return err
	}
	if referenceHoldsWord(strings.ToLower(body), "alias") {
		integers = nil
	}
	outerTree, outerIntegers := w.plpgsqlTree, w.integers
	w.plpgsqlTree, w.integers = json.RawMessage(tree), integers
	defer func() { w.plpgsqlTree, w.integers = outerTree, outerIntegers }()
	decodeDone := walkProfile.enterBase("plpgsql tree decode", len(tree))
	fields, err := decodeJSONFields(json.RawMessage(tree))
	decodeDone(fullFieldCount(fields))
	if err != nil {
		return fmt.Errorf("decode PL/pgSQL parse tree: %w", err)
	}
	return w.readPLFields(fields)
}

func referenceIntegerType(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	datatype, _ := referenceNode(raw, "PLpgSQL_type")
	spelling := strings.Trim(referenceString(datatype["typname"]), " \t\n\r\f\v")
	return referenceIntegerTypes[referenceASCIILower(spelling)]
}

func referenceASCIILower(text string) string {
	lowered := []byte(text)
	for index, b := range lowered {
		if 'A' <= b && b <= 'Z' {
			lowered[index] = b + 'a' - 'A'
		}
	}
	return string(lowered)
}

func referenceHoldsWord(text, word string) bool {
	identifier := func(b byte) bool {
		return b == '_' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
	}
	for at := 0; at+len(word) <= len(text); at++ {
		if text[at:at+len(word)] != word {
			continue
		}
		if (at == 0 || !identifier(text[at-1])) && (at+len(word) == len(text) || !identifier(text[at+len(word)])) {
			return true
		}
	}
	return false
}

func referenceCursorLoopRecords(action json.RawMessage) (map[int]bool, error) {
	loops := map[int]bool{}
	if len(action) == 0 {
		return loops, nil
	}
	profileDone := walkProfile.enterBase("cursor loop decode", len(action))
	nodes, err := fullDecodeNodes(action)
	profileDone(len(nodes))
	if err != nil {
		return nil, err
	}
	for _, node := range nodes {
		if node.kind != "PLpgSQL_stmt_forc" {
			continue
		}
		var loop struct {
			Var struct {
				Record *struct {
					Dno int `json:"dno"`
				} `json:"PLpgSQL_rec"`
			} `json:"var"`
		}
		if err := json.Unmarshal(node.body, &loop); err != nil {
			return nil, err
		}
		if loop.Var.Record != nil {
			loops[loop.Var.Record.Dno] = true
		}
	}
	return loops, nil
}

func (w *referenceWalker) readRecordDefaults(lines []int, body string) error {
	if len(lines) == 0 {
		return nil
	}
	scan, err := scanWithRecovery(body)
	if err != nil {
		if referenceFatal(err) {
			return err
		}
		return w.report("unreadable PL/pgSQL routine", body, nil, false)
	}
	var tokens []referenceToken
	line, at := 1, 0
	for _, token := range scan.GetTokens() {
		start := int(token.GetStart())
		if start < at || start > len(body) {
			return w.report("unreadable PL/pgSQL routine", body, nil, false)
		}
		line += strings.Count(body[at:start], "\n")
		at = start
		if kind := token.GetToken(); kind != pganalyze.Token_C_COMMENT && kind != pganalyze.Token_SQL_COMMENT {
			tokens = append(tokens, referenceToken{line: line, kind: kind})
		}
	}
	for _, recordLine := range lines {
		if referenceDeclaresDefault(tokens, recordLine) {
			return w.report("a PL/pgSQL record variable's default", body, nil, false)
		}
	}
	return nil
}

func referenceDeclaresDefault(tokens []referenceToken, line int) bool {
	var declaration []pganalyze.Token
	for index, token := range tokens {
		if token.line < line {
			continue
		}
		if token.line == line {
			declaration = append(declaration, token.kind)
			continue
		}
		if len(declaration) > 0 && declaration[len(declaration)-1] != pganalyze.Token_ASCII_59 {
			for _, next := range tokens[index:] {
				declaration = append(declaration, next.kind)
				if next.kind == pganalyze.Token_ASCII_59 {
					break
				}
			}
		}
		break
	}
	if len(declaration) == 0 {
		return true
	}
	for _, kind := range declaration {
		switch kind {
		case pganalyze.Token_COLON_EQUALS, pganalyze.Token_ASCII_61, pganalyze.Token_DEFAULT:
			return true
		}
	}
	return false
}

func (w *referenceWalker) readPLFields(fields []fullJSONField) error {
	for _, field := range fields {
		var err error
		switch field.kind {
		case "PLpgSQL_stmt_dynexecute":
			err = w.readDynamicStatement(field, "query", true)
		case "PLpgSQL_stmt_dynfors":
			err = w.readDynamicStatement(field, "query", false)
		case "PLpgSQL_stmt_open", "PLpgSQL_stmt_return_query":
			err = w.readDynamicStatement(field, "dynquery", false)
		case "PLpgSQL_expr":
			err = w.readExpression(field.body)
		default:
			err = w.readPLFields(field.fields)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *referenceWalker) readDynamicStatement(statement fullJSONField, name string, execute bool) error {
	if body := bytes.TrimSpace(statement.body); len(body) == 0 || body[0] != '{' {
		return w.report("unreadable execute", "", nil, execute)
	}
	var query json.RawMessage
	present := false
	for _, member := range statement.fields {
		if member.kind == name {
			query, present = member.body, true
		}
	}
	if execute || (present && string(query) != "null") {
		if err := w.readDynamicQuery(query, execute); err != nil {
			return err
		}
	}
	for _, member := range statement.fields {
		if member.kind == name {
			continue
		}
		if err := w.readPLFields(member.fields); err != nil {
			return err
		}
	}
	return nil
}

func (w *referenceWalker) readDynamicQuery(raw json.RawMessage, execute bool) error {
	expression, ok := referenceNode(raw, "PLpgSQL_expr")
	if !ok {
		return w.report("unreadable execute", "", nil, execute)
	}
	text := referenceString(expression["query"])
	value, selected, err := referenceSelectedValue(text)
	if err != nil {
		return err
	}
	statement, readable := referenceStringConstant(value)
	if selected && !readable && execute {
		if statement, readable = w.formatOfIntegers(value); !readable {
			if statement, readable, err = referenceFormatOfSessionNames(value); err != nil {
				return err
			}
		}
	}
	if !selected || !readable {
		return w.report("execute", text, value, execute)
	}
	return w.readNestedOrReport(statement, "unreadable execute")
}

func referenceSelectedValue(expression string) (json.RawMessage, bool, error) {
	source := "select " + expression
	profileDone := walkProfile.enterBase("parse selected value", len(source))
	tree, err := parseSQLJSON(source)
	profileDone(len(tree))
	if err != nil {
		if referenceFatal(err) {
			return nil, false, err
		}
		return nil, false, nil
	}
	statements, err := referenceStatements(source, tree)
	if err != nil || len(statements) != 1 {
		return nil, false, nil
	}
	selection, ok := referenceNode(statements[0].tree, "SelectStmt")
	if !ok {
		return nil, false, nil
	}
	for key, value := range selection {
		switch key {
		case "targetList":
		case "limitOption":
			if referenceString(value) != "LIMIT_OPTION_DEFAULT" {
				return nil, false, nil
			}
		case "op":
			if referenceString(value) != "SETOP_NONE" {
				return nil, false, nil
			}
		default:
			return nil, false, nil
		}
	}
	targets, ok := referenceArray(selection["targetList"])
	if !ok || len(targets) != 1 {
		return nil, false, nil
	}
	target, ok := referenceNode(targets[0], "ResTarget")
	if !ok {
		return nil, false, nil
	}
	return target["val"], true, nil
}

func referenceFormatCall(value json.RawMessage) (string, []json.RawMessage, bool) {
	call, ok := referenceNode(value, "FuncCall")
	if !ok || !(referenceNameIs(call["funcname"], "format") || referenceNameIs(call["funcname"], "pg_catalog", "format")) {
		return "", nil, false
	}
	for key := range call {
		if key != "funcname" && key != "args" && key != "funcformat" && key != "location" {
			return "", nil, false
		}
	}
	args, ok := referenceArray(call["args"])
	if !ok || len(args) < 2 {
		return "", nil, false
	}
	template, ok := referenceStringConstant(args[0])
	if !ok {
		return "", nil, false
	}
	return template, args[1:], true
}

func (w *referenceWalker) formatOfIntegers(value json.RawMessage) (string, bool) {
	template, args, ok := referenceFormatCall(value)
	if !ok {
		return "", false
	}
	for _, arg := range args {
		if !w.integerArgument(arg) {
			return "", false
		}
	}
	statement, count, ok := referenceFormat(template, func(_ int, specifier byte) (string, bool) {
		switch specifier {
		case 's':
			return "0", true
		case 'L':
			return "'0'", true
		}
		return "", false
	})
	if !ok || count != len(args) {
		return "", false
	}
	return statement, true
}

func (w *referenceWalker) integerArgument(raw json.RawMessage) bool {
	if constant, ok := referenceNode(raw, "A_Const"); ok {
		_, integer := constant["ival"]
		return integer
	}
	column, ok := referenceNode(raw, "ColumnRef")
	if !ok {
		return false
	}
	names, ok := referenceArray(column["fields"])
	if !ok || len(names) != 1 {
		return false
	}
	return w.integers[referenceName(names[0])]
}

func referenceFormatOfSessionNames(value json.RawMessage) (string, bool, error) {
	template, args, ok := referenceFormatCall(value)
	if !ok {
		return "", false, nil
	}
	statement, count, ok := referenceFormat(template, func(index int, specifier byte) (string, bool) {
		if index >= len(args) {
			return "", false
		}
		if literal, isLiteral := referenceStringConstant(args[index]); isLiteral {
			if specifier != 'L' || strings.Contains(literal, `\`) {
				return "", false
			}
			return "'" + strings.ReplaceAll(literal, "'", "''") + "'", true
		}
		if specifier != 'I' || !referenceSessionName(args[index]) {
			return "", false
		}
		return `"` + referenceSessionPlaceholder + `"`, true
	})
	if !ok || count != len(args) {
		return "", false, nil
	}
	profileDone := walkProfile.enterBase("parse session statement", len(statement))
	tree, err := parseSQLJSON(statement)
	profileDone(len(tree))
	if err != nil {
		if referenceFatal(err) {
			return "", false, err
		}
		return "", false, nil
	}
	nodes, err := fullDecodeNodes(json.RawMessage(tree))
	if err != nil {
		return "", false, nil
	}
	owners := 0
	for _, node := range nodes {
		setting, _ := referenceObject(node.body)
		switch node.kind {
		case "AlterRoleSetStmt":
			role, _ := referenceObject(setting["role"])
			if referenceString(role["rolename"]) == referenceSessionPlaceholder {
				owners++
			}
			if referenceString(setting["database"]) == referenceSessionPlaceholder {
				owners++
			}
		case "AlterDatabaseSetStmt":
			if referenceString(setting["dbname"]) == referenceSessionPlaceholder {
				owners++
			}
		}
	}
	if owners != strings.Count(tree, referenceSessionPlaceholder) {
		return "", false, nil
	}
	return statement, true, nil
}

func referenceSessionName(raw json.RawMessage) bool {
	if function, ok := referenceNode(raw, "SQLValueFunction"); ok {
		for key := range function {
			if key != "op" && key != "type" && key != "typmod" && key != "location" {
				return false
			}
		}
		switch referenceString(function["op"]) {
		case "SVFOP_CURRENT_USER", "SVFOP_SESSION_USER", "SVFOP_CURRENT_ROLE", "SVFOP_CURRENT_CATALOG":
			return true
		}
		return false
	}
	call, ok := referenceNode(raw, "FuncCall")
	if !ok {
		return false
	}
	for key := range call {
		if key != "funcname" && key != "funcformat" && key != "location" {
			return false
		}
	}
	return referenceNameIs(call["funcname"], "current_database") || referenceNameIs(call["funcname"], "pg_catalog", "current_database")
}

func referenceFormat(template string, write func(index int, specifier byte) (string, bool)) (string, int, bool) {
	for _, refused := range []string{"$", `\`, "--", "/*"} {
		if strings.Contains(template, refused) {
			return "", 0, false
		}
	}
	var out strings.Builder
	count := 0
	var quote byte
	for at := 0; at < len(template); at++ {
		c := template[at]
		if quote != 0 {
			if c == '%' {
				return "", 0, false
			}
			if c == quote {
				quote = 0
			}
			out.WriteByte(c)
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			out.WriteByte(c)
		case '%':
			if at+1 >= len(template) || !referenceSpecifierAlone(template, at) {
				return "", 0, false
			}
			text, ok := write(count, template[at+1])
			if !ok {
				return "", 0, false
			}
			out.WriteString(text)
			count++
			at++
		default:
			out.WriteByte(c)
		}
	}
	if quote != 0 {
		return "", 0, false
	}
	return out.String(), count, true
}

func referenceSpecifierAlone(template string, at int) bool {
	separator := func(b byte, also string) bool {
		return strings.IndexByte(" \t\n\r\f\v"+also, b) >= 0
	}
	before := at == 0 || separator(template[at-1], "(,")
	after := at+2 >= len(template) || separator(template[at+2], "),")
	return before && after
}

func (w *referenceWalker) readExpression(raw json.RawMessage) error {
	expression, ok := referenceObject(raw)
	if !ok {
		return nil
	}
	text := referenceString(expression["query"])
	if referenceInt(expression["parseMode"]) >= 3 {
		target, value, found, err := referenceSplitAssignment(text)
		if err != nil {
			if referenceFatal(err) {
				return err
			}
			return w.report("unreadable PL/pgSQL expression", text, nil, false)
		}
		if found {
			if err := w.readExpressionText(target); err != nil {
				return err
			}
			text = value
		}
	}
	return w.readExpressionText(text)
}

func referenceSplitAssignment(text string) (target, value string, found bool, err error) {
	scan, err := scanWithRecovery(text)
	if err != nil {
		return "", "", false, err
	}
	for _, token := range scan.GetTokens() {
		if token.GetToken() != pganalyze.Token_COLON_EQUALS {
			continue
		}
		start, end := int(token.GetStart()), int(token.GetEnd())
		if start < 0 || start > end || end > len(text) {
			return "", "", false, fmt.Errorf("assignment operator outside the text: %d to %d of %d bytes", start, end, len(text))
		}
		return text[:start], text[end:], true, nil
	}
	return "", "", false, nil
}

func (w *referenceWalker) readExpressionText(text string) error {
	err := w.readNested(text)
	if _, syntax := err.(*pgparser.Error); syntax {
		return w.readNestedOrReport("select "+text, "unreadable PL/pgSQL expression")
	}
	if err != nil && !referenceTerminal(err) {
		return w.report("unreadable PL/pgSQL expression", text, nil, false)
	}
	return err
}

func referenceObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.Token(); err != nil {
		return nil, false
	}
	members := map[string]json.RawMessage{}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, false
		}
		name, ok := key.(string)
		if !ok {
			return nil, false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, false
		}
		members[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, false
	}
	return members, true
}

func referenceMember(raw json.RawMessage, key string) (json.RawMessage, bool) {
	members, ok := referenceObject(raw)
	if !ok {
		return nil, false
	}
	value, present := members[key]
	return value, present
}

func referenceNode(raw json.RawMessage, kind string) (map[string]json.RawMessage, bool) {
	body, present := referenceMember(raw, kind)
	if !present {
		return nil, false
	}
	return referenceObject(body)
}

func referenceArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(raw, &elements); err != nil {
		return nil, false
	}
	return elements, true
}

func referenceString(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return text
}

func referenceInt(raw json.RawMessage) int {
	var number int
	if json.Unmarshal(raw, &number) != nil {
		return 0
	}
	return number
}

func referenceName(raw json.RawMessage) string {
	text, _ := referenceNode(raw, "String")
	return referenceString(text["sval"])
}

func referenceNameIs(raw json.RawMessage, want ...string) bool {
	parts, ok := referenceArray(raw)
	if !ok || len(parts) != len(want) {
		return false
	}
	for index, part := range parts {
		if referenceName(part) != want[index] {
			return false
		}
	}
	return true
}

func referenceFunctionName(raw json.RawMessage) string {
	parts, _ := referenceArray(raw)
	last := ""
	for _, part := range parts {
		if last = referenceName(part); last == "" {
			return ""
		}
	}
	return strings.ToLower(last)
}

func referenceStringConstant(raw json.RawMessage) (string, bool) {
	constant, ok := referenceNode(raw, "A_Const")
	if !ok {
		return "", false
	}
	value, ok := referenceObject(constant["sval"])
	if !ok {
		return "", false
	}
	return referenceString(value["sval"]), true
}

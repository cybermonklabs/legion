package eventidtest

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	pganalyze "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	pgparser "github.com/wasilibs/go-pgquery/parser"
)

type parsedStatement struct {
	stmt     json.RawMessage
	location int
	length   int
}

func walkSQL(sql string, visitor *Visitor) error {
	statements, err := parseStatements(sql)
	if err != nil {
		return err
	}
	walker := sqlWalker{visitor: visitor}
	for _, statement := range statements {
		walker.statement, walker.location = statementText(sql, statement)
		if err := walker.walkSQLValue(statement.stmt); err != nil {
			return err
		}
	}
	return nil
}

// parserPanicError is fatal even in nested SQL: retrying or reporting an unreadable construct
// would hide the parser failure. value retains the original panic, not just its printed text.
type parserPanicError struct {
	value any
}

func (e *parserPanicError) Error() string {
	return fmt.Sprintf("PostgreSQL parser panicked: %v", e.value)
}

func isFatalParserError(err error) bool {
	_, fatal := err.(*parserPanicError)
	return fatal
}

func parseSQLJSON(sql string) (string, error) {
	return timedStep("parse_sql", true, func() (string, error) { return parseWithRecovery(pgparser.ParseToJSON, sql) })
}

func parsePLpgSQLJSON(source string) (string, error) {
	return timedStep("parse_plpgsql", true, func() (string, error) { return parseWithRecovery(pgparser.ParsePlPgSqlToJSON, source) })
}

func parseWithRecovery(parse func(string) (string, error), input string) (tree string, err error) {
	defer func() {
		if value := recover(); value != nil {
			err = &parserPanicError{value: value}
		}
	}()
	return parse(input)
}

func parseStatements(sql string) ([]parsedStatement, error) {
	tree, err := parseSQLJSON(sql)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Stmts []struct {
			Stmt     json.RawMessage `json:"stmt"`
			Location int             `json:"stmt_location"`
			Length   int             `json:"stmt_len"`
		} `json:"stmts"`
	}
	if _, err := timedStep("json_decode", false, func() (struct{}, error) { return struct{}{}, json.Unmarshal([]byte(tree), &parsed) }); err != nil {
		return nil, fmt.Errorf("decode PostgreSQL parse tree: %w", err)
	}
	statements := make([]parsedStatement, len(parsed.Stmts))
	for index, statement := range parsed.Stmts {
		if len(statement.Stmt) == 0 {
			return nil, fmt.Errorf("PostgreSQL parse tree has an empty statement")
		}
		statements[index] = parsedStatement{stmt: statement.Stmt, location: statement.Location, length: statement.Length}
	}
	return statements, nil
}

// statementText is a parsed statement's text, trimmed, and the byte offset in sql where that
// trimmed text starts.
func statementText(sql string, statement parsedStatement) (string, int) {
	start := statement.location
	if start < 0 || start >= len(sql) {
		start = 0
	}
	end := len(sql)
	if statement.length > 0 && start+statement.length <= len(sql) {
		end = start + statement.length
	}
	text := sql[start:end]
	trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
	return strings.TrimSpace(trimmed), start + len(text) - len(trimmed)
}

type sqlWalker struct {
	statement string
	location  int
	// integerVars is each variable name of the PL/pgSQL routine being walked whose every
	// declaration there is of an integer type (formatOfIntegers).
	integerVars map[string]bool
	visitor     *Visitor
	plpgsqlTree json.RawMessage
}

// readNestedSQL walks the nested text sql. An ordinary error leaves the caller free to choose its
// fallback; a parserPanicError must be returned without retrying or reporting unreadable SQL.
func (w *sqlWalker) readNestedSQL(sql string) error {
	walk := func() error { return walkSQL(sql, w.visitor) }
	if w.visitor.NestedSQL == nil {
		return walk()
	}
	return w.visitor.NestedSQL(sql, walk)
}

func (w *sqlWalker) readNestedSQLOrFlag(sql, unreadable string) error {
	if err := w.readNestedSQL(sql); err != nil {
		if terminalWalkError(err) {
			return err
		}
		return w.unreadable(unreadable, sql, nil, false)
	}
	return nil
}

// walkSQLValue hands each node of a parse tree to visitNode, a parent before what it holds.
func (w *sqlWalker) walkSQLValue(tree json.RawMessage) error {
	nodes, err := timedStep("tree_nodes", false, func() ([]treeNode, error) { return treeNodes(tree) })
	if err != nil {
		return fmt.Errorf("decode PostgreSQL parse tree: %w", err)
	}
	for _, node := range nodes {
		if err := w.visitNode(node.kind, node.body); err != nil {
			return err
		}
	}
	return nil
}

type treeNode struct {
	kind string
	body json.RawMessage
}

func treeNodes(tree json.RawMessage) ([]treeNode, error) {
	decoder := jsontext.NewDecoder(bytes.NewBuffer(tree),
		jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var nodes []treeNode
	var read func() error
	read = func() error {
		kind := decoder.PeekKind()
		if kind != '{' && kind != '[' {
			return decoder.SkipValue()
		}
		if _, err := decoder.ReadToken(); err != nil {
			return err
		}
		for next := decoder.PeekKind(); next != '}' && next != ']'; next = decoder.PeekKind() {
			if kind == '[' {
				if err := read(); err != nil {
					return err
				}
				continue
			}
			name, err := decoder.ReadToken()
			if err != nil {
				return err
			}
			at := len(nodes)
			nodes = append(nodes, treeNode{kind: name.String()})
			start := decoder.InputOffset()
			if err := read(); err != nil {
				return err
			}
			nodes[at].body = bytes.TrimLeft(tree[start:decoder.InputOffset()], ": \t\r\n")
		}
		_, err := decoder.ReadToken()
		return err
	}
	err := read()
	return nodes, err
}

// holdsWholeName reports whether text holds name with no ASCII letter, digit or underscore on
// either side. A $ or a non-ASCII letter beside it is taken to end the identifier, though
// PostgreSQL reads either as part of one, so the test finds more names, never fewer.
func holdsWholeName(text, name string) bool {
	identifier := func(at int) bool {
		if at < 0 || at >= len(text) {
			return false
		}
		b := text[at]
		return b == '_' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
	}
	for from := 0; from < len(text); {
		at := strings.Index(text[from:], name)
		if at < 0 {
			return false
		}
		at += from
		if !identifier(at-1) && !identifier(at+len(name)) {
			return true
		}
		from = at + 1
	}
	return false
}

// readQueryArgument reads the argument at index of a function that runs it as SQL text, as a
// constant EXECUTE is read: a string constant is parsed and walked, and anything else is SQL the
// walker cannot read.
func (w *sqlWalker) readQueryArgument(fields map[string]json.RawMessage, index int, name string) error {
	args, _ := rawList(fields["args"])
	if index >= len(args) {
		return w.unreadable(name, "", nil, false)
	}
	query, ok := plainStringConstant(args[index])
	if !ok {
		return w.unreadable(name, "", args[index], false)
	}
	return w.readNestedSQLOrFlag(query, "unreadable "+name)
}

func (w *sqlWalker) readRoutine(raw json.RawMessage, isDo bool) error {
	fields, ok := objectFields(raw)
	if !ok {
		return nil
	}
	options := fields["options"]
	if isDo {
		options = fields["args"]
	}
	language, bodies, asLocation, ok := routineParts(options)
	if body, present := fields["sql_body"]; !isDo && present && len(body) > 0 && string(body) != "null" {
		// SQL-standard BEGIN ATOMIC and RETURN bodies are already parsed trees, not AS
		// strings. walkSQLValue visits their nodes after this method returns, including every
		// nested call or statement. Only SQL (the implicit language too) admits this body.
		if language != "" && !strings.EqualFold(language, "sql") {
			return w.unreadable("unreadable "+language+" routine", "", nil, false)
		}
		return nil
	}
	if !ok {
		return w.unreadable("unreadable routine", "", nil, false)
	}
	if isDo && language == "" {
		language = "plpgsql"
	}
	for _, body := range bodies {
		switch strings.ToLower(language) {
		case "plpgsql":
			if isDo {
				if err := w.readPLpgSQLBody(body); err != nil {
					return err
				}
				continue
			}
			rewritten, err := rowtypeDeclarationsAsRecord(body)
			if err != nil {
				return err
			}
			at, found, err := dollarQuotedBody(w.statement, body, asLocation-w.location)
			if err != nil {
				return err
			}
			if found {
				err = w.readPLpgSQL(w.statement[:at]+rewritten+w.statement[at+len(body):], body)
			} else {
				err = w.readPLpgSQL(w.statement, body)
			}
			if err != nil {
				return err
			}
		case "sql":
			if err := w.readNestedSQLOrFlag(body, "unreadable SQL routine"); err != nil {
				return err
			}
		default:
			if err := w.unreadable("unreadable "+language+" routine", body, nil, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *sqlWalker) readPLpgSQLBody(body string) error {
	rewritten, err := rowtypeDeclarationsAsRecord(body)
	if err != nil {
		return err
	}
	// A dollar-quoted string ends at the first copy of its tag, so the tag is one the text it
	// quotes, the closing tag's own dollar sign included, holds nowhere but at its end.
	tag := "$walked_body$"
	for strings.Index(rewritten+tag, tag) != len(rewritten) {
		tag = tag[:len(tag)-1] + "_$"
	}
	return w.readPLpgSQL("create function walked_body() returns trigger language plpgsql as "+tag+rewritten+tag, body)
}

// dollarQuotedBody answers where body stands in statement as the content of the routine's AS
// string: the first string token libpg_query's scanner reads at or after from, the AS option's own
// offset in statement, where that string is dollar-quoted and holds exactly body. So the rewritten
// body replaces the routine's own body and nothing else, such as a parameter default holding the
// same text. Any other case is not found, and the routine is parsed as written.
func dollarQuotedBody(statement, body string, from int) (int, bool, error) {
	if from < 0 || from > len(statement) {
		return 0, false, nil
	}
	scan, err := scanWithRecovery(statement)
	if err != nil {
		if isFatalParserError(err) {
			return 0, false, err
		}
		return 0, false, nil
	}
	for _, token := range scan.GetTokens() {
		start, end := int(token.GetStart()), int(token.GetEnd())
		if start < from || token.GetToken() != pganalyze.Token_SCONST {
			continue
		}
		if start > end || end > len(statement) {
			return 0, false, nil
		}
		text := statement[start:end]
		if !strings.HasPrefix(text, "$") {
			return 0, false, nil
		}
		second := strings.IndexByte(text[1:], '$')
		if second < 0 {
			return 0, false, nil
		}
		tag := text[:second+2]
		if len(text) >= 2*len(tag) && strings.HasSuffix(text, tag) && text[len(tag):len(text)-len(tag)] == body {
			return start + len(tag), true, nil
		}
		return 0, false, nil
	}
	return 0, false, nil
}

// rowtypeDeclarationsAsRecord rewrites each `<name>[.<name>] % rowtype ;` that libpg_query's
// scanner reads outside strings and comments to `record;`, in a declaration or anywhere else in
// the body, before libpg_query parses the routine. libpg_query reads a routine with no catalog, so
// it takes a relation's row type for a scalar and refuses the whole routine at an assignment to one
// of its fields, as in the real migration 20261212052520_meaning_vectors.up.sql; a record's fields
// resolve when the routine runs. The replaced text holds only names, dots, `%`, `rowtype` and the
// comments between them, never a call or a string, so the rewrite takes away nothing the walk must
// visit, in a declaration or in a statement such as `x := y % rowtype;`. Each line break of the
// replaced text is kept, so the parsed routine's lines are the lines readRecordDefaults scans. A
// declaration with a default is not rewritten and stays a scalar, whose default the walk reads. A
// body the scanner cannot read is left as it is, for the parse and readRecordDefaults to report;
// a scanner panic is returned.
func rowtypeDeclarationsAsRecord(body string) (string, error) {
	scan, err := scanWithRecovery(body)
	if err != nil {
		if isFatalParserError(err) {
			return "", err
		}
		return body, nil
	}
	var tokens []*pganalyze.ScanToken
	for _, token := range scan.GetTokens() {
		switch token.GetToken() {
		case pganalyze.Token_C_COMMENT, pganalyze.Token_SQL_COMMENT:
		default:
			tokens = append(tokens, token)
		}
	}
	text := func(token *pganalyze.ScanToken) string {
		start, end := int(token.GetStart()), int(token.GetEnd())
		if start < 0 || end > len(body) || start > end {
			return ""
		}
		return body[start:end]
	}
	isName := func(token *pganalyze.ScanToken) bool {
		switch token.GetToken() {
		case pganalyze.Token_IDENT, pganalyze.Token_UIDENT:
			return true
		}
		return token.GetKeywordKind() != pganalyze.KeywordKind_NO_KEYWORD
	}
	var rewritten strings.Builder
	written := 0
	for index := 1; index+2 < len(tokens); index++ {
		percent, rowtype, semicolon := tokens[index], tokens[index+1], tokens[index+2]
		if percent.GetToken() != pganalyze.Token_ASCII_37 || rowtype.GetToken() != pganalyze.Token_IDENT ||
			!strings.EqualFold(text(rowtype), "rowtype") || semicolon.GetToken() != pganalyze.Token_ASCII_59 ||
			!isName(tokens[index-1]) {
			continue
		}
		first := index - 1
		for first >= 2 && tokens[first-1].GetToken() == pganalyze.Token_ASCII_46 && isName(tokens[first-2]) {
			first -= 2
		}
		start, end := int(tokens[first].GetStart()), int(rowtype.GetEnd())
		if start < written || end > len(body) {
			continue
		}
		rewritten.WriteString(body[written:start])
		rewritten.WriteString("record")
		rewritten.WriteString(strings.Repeat("\n", strings.Count(body[start:end], "\n")))
		written = end
	}
	rewritten.WriteString(body[written:])
	return rewritten.String(), nil
}

// readPLpgSQL parses source, a CREATE FUNCTION of one PL/pgSQL routine whose body is body, then
// reports a record default the tree leaves out and walks the rest of the tree.
func (w *sqlWalker) readPLpgSQL(source, body string) error {
	tree, err := parsePLpgSQLJSON(source)
	if err != nil {
		if isFatalParserError(err) {
			return err
		}
		return w.unreadable("unreadable PL/pgSQL routine", body, nil, false)
	}
	var functions []struct {
		Function plpgsqlFunction `json:"PLpgSQL_function"`
	}
	if _, err := timedStep("json_decode", false, func() (struct{}, error) { return struct{}{}, json.Unmarshal([]byte(tree), &functions) }); err != nil {
		return fmt.Errorf("decode PL/pgSQL parse tree: %w", err)
	}
	var lines []int
	vars := map[string]bool{}
	for _, function := range functions {
		lines = append(lines, function.Function.recordLines()...)
		function.Function.integerVariables(vars)
	}
	if err := w.readRecordDefaults(lines, body); err != nil {
		return err
	}
	// An ALIAS FOR binds a name to another datum and adds none, so the routine's names cannot be
	// read from its datums: a routine whose body holds the word alias anywhere, comments and
	// strings included, gets no integer variables.
	if holdsWholeName(strings.ToLower(body), "alias") {
		vars = nil
	}
	outer, outerTree := w.integerVars, w.plpgsqlTree
	w.integerVars, w.plpgsqlTree = vars, json.RawMessage(tree)
	defer func() { w.integerVars, w.plpgsqlTree = outer, outerTree }()
	_, err = timedStep("walk_pl", false, func() (struct{}, error) { return struct{}{}, w.walkPLValue(json.RawMessage(tree)) })
	return err
}

// plpgsqlFunction is what the walker reads of one routine of a parsed PL/pgSQL tree: its datums,
// each under its node name (PLpgSQL_var, PLpgSQL_rec, PLpgSQL_row and the others), and its action.
type plpgsqlFunction struct {
	Datums []map[string]plpgsqlDatum `json:"datums"`
	Action json.RawMessage           `json:"action"`
}

// plpgsqlDatum is the part of a datum the walker reads: its name, a record's line and number, and a
// variable's type as written.
type plpgsqlDatum struct {
	Refname  string `json:"refname"`
	Lineno   int    `json:"lineno"`
	Dno      int    `json:"dno"`
	Datatype *struct {
		Type struct {
			Typname string `json:"typname"`
		} `json:"PLpgSQL_type"`
	} `json:"datatype"`
}

// integerVariables records in vars each name a datum of the routine holds, true where every datum
// of that name, in any of its blocks and in any routine already recorded, is a variable of an
// integer type (integerTypes), false where one is of another type, a record or a row, or a
// variable PL/pgSQL declared itself, whose type the tree writes with its schema.
func (f plpgsqlFunction) integerVariables(vars map[string]bool) {
	for _, datum := range f.Datums {
		for kind, fields := range datum {
			if fields.Refname == "" {
				continue
			}
			integer := kind == "PLpgSQL_var" && fields.Datatype != nil &&
				integerTypes[keywordSpelling(fields.Datatype.Type.Typname)]
			if previous, declared := vars[fields.Refname]; declared {
				integer = integer && previous
			}
			vars[fields.Refname] = integer
		}
	}
}

// whiteSpace is PostgreSQL's white space, the six bytes its scanner_isspace skips: space, tab,
// newline, carriage return, form feed and vertical tab.
const whiteSpace = " \t\n\r\f\v"

// keywordSpelling is typname, a declared type as the tree writes it (its source text up to the
// next token), read as the grammar reads a keyword: whiteSpace trimmed and ASCII letters lowered
// (asciiLower). PostgreSQL folds nothing else in an unquoted name, so any other character, a
// double quote included, stays and the name matches no keyword.
func keywordSpelling(typname string) string {
	return asciiLower(strings.Trim(typname, whiteSpace))
}

// readRecordDefaults reports a routine that gives one of its record variables, on lines (the
// routine's recordLines), a default. libpg_query's JSON writes a scalar variable's default
// (default_val) but not a record's, so the walk of the tree never reads that expression.
// libpg_query takes for a record every variable whose type text it reads as RECORD, any prefix of
// the word among them (a domain named rec), so the records come from the tree's own PLpgSQL_rec
// entries, whatever their type's spelling. Their declarations are read with libpg_query's scanner,
// which reads comments, quoted names and strings as PostgreSQL does. A record's lineno is the line
// of its name, counted from the body's first line, as the scanner's offsets are; NEW and OLD,
// which no DECLARE section holds, have none. A declaration ends at the first ';' token after its
// name, so it lies within the tokens of that line and, where the line does not end with ';', the
// tokens up to the next ';'. A ':=', '=' or DEFAULT among them reports the routine, even one that
// belongs to another declaration on the same line, since the walker reports what it cannot show to
// be no default.
func (w *sqlWalker) readRecordDefaults(lines []int, body string) error {
	if len(lines) == 0 {
		return nil
	}
	scan, err := scanWithRecovery(body)
	if err != nil {
		if isFatalParserError(err) {
			return err
		}
		return w.unreadable("unreadable PL/pgSQL routine", body, nil, false)
	}
	var tokens []lineToken
	line, at := 1, 0
	for _, token := range scan.GetTokens() {
		start := int(token.GetStart())
		if start < at || start > len(body) {
			return w.unreadable("unreadable PL/pgSQL routine", body, nil, false)
		}
		line += strings.Count(body[at:start], "\n")
		at = start
		switch token.GetToken() {
		case pganalyze.Token_C_COMMENT, pganalyze.Token_SQL_COMMENT:
		default:
			tokens = append(tokens, lineToken{line: line, token: token.GetToken()})
		}
	}
	for _, recordLine := range lines {
		if declaresDefault(tokens, recordLine) {
			return w.unreadable("a PL/pgSQL record variable's default", body, nil, false)
		}
	}
	return nil
}

// lineToken is one token the scanner read, other than a comment, and the line it starts on.
type lineToken struct {
	line  int
	token pganalyze.Token
}

// declaresDefault reports whether the tokens of a declaration whose name is on line, as
// readRecordDefaults reads them, hold a ':=', '=' or DEFAULT. A line with no token is one the
// walker cannot read, so it answers true.
func declaresDefault(tokens []lineToken, line int) bool {
	first := 0
	for first < len(tokens) && tokens[first].line < line {
		first++
	}
	if first == len(tokens) || tokens[first].line != line {
		return true
	}
	end := first
	for end < len(tokens) && tokens[end].line == line {
		end++
	}
	if tokens[end-1].token != pganalyze.Token_ASCII_59 {
		for end < len(tokens) {
			end++
			if tokens[end-1].token == pganalyze.Token_ASCII_59 {
				break
			}
		}
	}
	for _, token := range tokens[first:end] {
		switch token.token {
		case pganalyze.Token_COLON_EQUALS, pganalyze.Token_ASCII_61, pganalyze.Token_DEFAULT:
			return true
		}
	}
	return false
}

// recordLines answers the line of each record variable a DECLARE section of the routine can hold:
// every PLpgSQL_rec with a line, but a cursor FOR loop's variable, which PL/pgSQL declares itself,
// inside the loop and with no default.
func (f plpgsqlFunction) recordLines() []int {
	loops := map[int]bool{}
	cursorLoopRecords(f.Action, loops)
	var lines []int
	for _, datum := range f.Datums {
		if record, ok := datum["PLpgSQL_rec"]; ok && record.Lineno > 0 && !loops[record.Dno] {
			lines = append(lines, record.Lineno)
		}
	}
	return lines
}

// cursorLoopRecords adds to records the dno of the variable of each cursor FOR loop under raw.
func cursorLoopRecords(raw json.RawMessage, records map[int]bool) {
	if fields, ok := objectFields(raw); ok {
		for kind, body := range fields {
			if kind == "PLpgSQL_stmt_forc" {
				loop, _ := objectFields(body)
				if record, ok := namedNode(loop["var"], "PLpgSQL_rec"); ok {
					recordFields, _ := objectFields(record)
					records[rawInt(recordFields["dno"])] = true
				}
			}
			cursorLoopRecords(body, records)
		}
		return
	}
	if list, ok := rawList(raw); ok {
		for _, value := range list {
			cursorLoopRecords(value, records)
		}
	}
}

func scanWithRecovery(input string) (result *pganalyze.ScanResult, err error) {
	return timedStep("scan", true, func() (*pganalyze.ScanResult, error) { return scanWithRecoveryUntimed(input) })
}

func scanWithRecoveryUntimed(input string) (result *pganalyze.ScanResult, err error) {
	defer func() {
		if value := recover(); value != nil {
			err = &parserPanicError{value: value}
		}
	}()
	return pgquery.Scan(input)
}

func (w *sqlWalker) walkPLValue(raw json.RawMessage) error {
	if object, ok := objectFields(raw); ok {
		for kind, body := range object {
			var err error
			switch kind {
			case "PLpgSQL_stmt_dynexecute":
				err = w.readDynamicField(body, "query", true)
			case "PLpgSQL_stmt_dynfors":
				err = w.readDynamicField(body, "query", false)
			case "PLpgSQL_stmt_open", "PLpgSQL_stmt_return_query":
				err = w.readDynamicField(body, "dynquery", false)
			case "PLpgSQL_expr":
				err = w.readPLExpression(body)
			default:
				err = w.walkPLValue(body)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	if list, ok := rawList(raw); ok {
		for _, value := range list {
			if err := w.walkPLValue(value); err != nil {
				return err
			}
		}
	}
	return nil
}

// readDynamicField reads the field named name of a PL/pgSQL statement as the SQL text it runs;
// execute marks a plain EXECUTE, which requires its query field and is the one statement whose
// query the walker also reads as a format() call (formatOfIntegers, formatOfSessionNames). A RETURN
// QUERY or an OPEN of a static query carries no dynquery: its query is an ordinary expression, which
// the walk of the statement's other fields reads, so an optional field that is absent is no dynamic
// SQL.
func (w *sqlWalker) readDynamicField(raw json.RawMessage, name string, execute bool) error {
	fields, ok := objectFields(raw)
	if !ok {
		return w.unreadable("unreadable execute", "", nil, execute)
	}
	value, present := fields[name]
	if execute || (present && string(value) != "null") {
		if err := w.readDynamicExpression(value, execute); err != nil {
			return err
		}
	}
	for field, value := range fields {
		if field != name {
			if err := w.walkPLValue(value); err != nil {
				return err
			}
		}
	}
	return nil
}

// readDynamicExpression reads the expression a dynamic statement runs as SQL text: the statement a
// string constant holds, or, for a plain EXECUTE (execute), the one a format() call of integers
// (formatOfIntegers) or of string literals and the session's names (formatOfSessionNames) runs.
// PostgreSQL evaluates the expression as a whole SELECT, so each is read only where that SELECT
// holds nothing but its one target (selectedValue); anything else is SQL the walker cannot read.
func (w *sqlWalker) readDynamicExpression(raw json.RawMessage, execute bool) error {
	body, ok := namedNode(raw, "PLpgSQL_expr")
	if !ok {
		return w.unreadable("unreadable execute", "", nil, execute)
	}
	fields, ok := objectFields(body)
	if !ok {
		return w.unreadable("unreadable execute", "", nil, execute)
	}
	value, ok, err := selectedValue(rawString(fields["query"]))
	if err != nil {
		return err
	}
	statement, readable := plainStringConstant(value)
	if ok && !readable && execute {
		statement, readable = w.formatOfIntegers(value)
		if !readable {
			statement, readable, err = formatOfSessionNames(value)
			if err != nil {
				return err
			}
		}
	}
	if !ok || !readable {
		return w.unreadable("execute", rawString(fields["query"]), value, execute)
	}
	return w.readNestedSQLOrFlag(statement, "unreadable execute")
}

// readPLExpression reads a PL/pgSQL expression. An assignment's text (parseMode 3 to 5, PostgreSQL's
// RAW_PARSE_PLPGSQL_ASSIGN1 to 3) holds its target, the operator and the value. The operator is the
// first COLON_EQUALS token libpg_query's scanner reads, never a ':=' in a comment or a string, and
// the target is read as well as the value, since a subscript of the target runs too. An assignment
// written with '=' holds no COLON_EQUALS token, and its whole text reads as one expression that
// holds both sides.
func (w *sqlWalker) readPLExpression(raw json.RawMessage) error {
	fields, ok := objectFields(raw)
	if !ok {
		return nil
	}
	query := rawString(fields["query"])
	if rawInt(fields["parseMode"]) >= 3 {
		target, value, found, err := splitAssignment(query)
		if err != nil {
			if isFatalParserError(err) {
				return err
			}
			return w.unreadable("unreadable PL/pgSQL expression", query, nil, false)
		}
		if found {
			if err := w.readExpressionText(target); err != nil {
				return err
			}
			query = value
		}
	}
	return w.readExpressionText(query)
}

// splitAssignment answers the text before and after the first COLON_EQUALS token of an
// assignment, and whether it holds one.
func splitAssignment(query string) (target, value string, found bool, err error) {
	scan, err := scanWithRecovery(query)
	if err != nil {
		return "", "", false, err
	}
	for _, token := range scan.GetTokens() {
		if token.GetToken() != pganalyze.Token_COLON_EQUALS {
			continue
		}
		start, end := int(token.GetStart()), int(token.GetEnd())
		if start < 0 || start > end || end > len(query) {
			return "", "", false, fmt.Errorf("the scanner placed ':=' at %d-%d in a text of %d bytes", start, end, len(query))
		}
		return query[:start], query[end:], true, nil
	}
	return "", "", false, nil
}

// readExpressionText reads the text of one PL/pgSQL expression, or of an assignment's target, as
// SQL, and as the select list PL/pgSQL makes of it where it is no statement of its own.
func (w *sqlWalker) readExpressionText(query string) error {
	err := w.readNestedSQL(query)
	if _, syntaxError := err.(*pgparser.Error); syntaxError {
		return w.readNestedSQLOrFlag("select "+query, "unreadable PL/pgSQL expression")
	}
	if err != nil && !terminalWalkError(err) {
		return w.unreadable("unreadable PL/pgSQL expression", query, nil, false)
	}
	return err
}

// routineParts answers a routine's language, its AS strings, and where its AS option starts in
// the analysed text, or -1.
func routineParts(raw json.RawMessage) (language string, bodies []string, asLocation int, ok bool) {
	options, ok := rawList(raw)
	if !ok {
		return "", nil, -1, false
	}
	asLocation = -1
	for _, option := range options {
		body, ok := namedNode(option, "DefElem")
		if !ok {
			continue
		}
		fields, ok := objectFields(body)
		if !ok {
			return "", nil, -1, false
		}
		switch strings.ToLower(rawString(fields["defname"])) {
		case "language":
			language = rawStringValue(fields["arg"])
		case "as":
			bodies = append(bodies, stringValues(fields["arg"])...)
			if location, present := fields["location"]; present {
				asLocation = rawInt(location)
			}
		}
	}
	return language, bodies, asLocation, len(bodies) > 0
}

// selectedValue is the parse tree of expression as the one target of a SELECT that holds nothing
// else, false where it is not: another target, or any FROM, WHERE, GROUP BY, HAVING, WINDOW, ORDER
// BY, LIMIT, OFFSET, DISTINCT, locking clause or set operation, each of which PostgreSQL runs with
// the expression and none of which the walker reads.
func selectedValue(expression string) (json.RawMessage, bool, error) {
	statements, err := parseStatements("select " + expression)
	if isFatalParserError(err) {
		return nil, false, err
	}
	if err != nil || len(statements) != 1 {
		return nil, false, nil
	}
	selectBody, ok := namedNode(statements[0].stmt, "SelectStmt")
	if !ok {
		return nil, false, nil
	}
	selectFields, ok := objectFields(selectBody)
	if !ok {
		return nil, false, nil
	}
	for field, value := range selectFields {
		switch {
		case field == "targetList":
		case field == "limitOption" && rawString(value) == "LIMIT_OPTION_DEFAULT":
		case field == "op" && rawString(value) == "SETOP_NONE":
		default:
			return nil, false, nil
		}
	}
	targets, ok := rawList(selectFields["targetList"])
	if !ok || len(targets) != 1 {
		return nil, false, nil
	}
	target, ok := namedNode(targets[0], "ResTarget")
	if !ok {
		return nil, false, nil
	}
	targetFields, ok := objectFields(target)
	if !ok {
		return nil, false, nil
	}
	return targetFields["val"], true, nil
}

// integerTypes are the keyword spellings of PostgreSQL's integer types a PL/pgSQL declaration can
// write, as libpg_query's tree keeps them: as written, since it reads no catalog. The grammar maps
// each keyword to pg_catalog's type on any search path; int2, int4 and int8 are ordinary names a
// migration's domain can take, so they are not read as integers.
var integerTypes = map[string]bool{"smallint": true, "integer": true, "bigint": true, "int": true}

// formatOfIntegers reads value, the expression an EXECUTE runs (selectedValue), as format() of a
// constant template whose every other argument is an integer literal or a variable the routine
// declares with an integer type (integerVars), and answers the statement it runs for zeros
// (formatWithZeros). Any other expression, template or argument answers false: a call with
// VARIADIC or an aggregate or window clause, another specifier (%I, %%, a position or a width), a
// specifier the statement could read otherwise for another value, no specifier, a count of
// specifiers that is not the count of arguments, or a variable any declaration of which is not an
// integer.
func (w *sqlWalker) formatOfIntegers(value json.RawMessage) (string, bool) {
	template, args, ok := formatCall(value)
	if !ok {
		return "", false
	}
	for _, arg := range args {
		if !w.integerArgument(arg) {
			return "", false
		}
	}
	statement, specifiers, ok := formatWithZeros(template)
	if !ok || specifiers != len(args) {
		return "", false
	}
	return statement, true
}

func formatCall(value json.RawMessage) (string, []json.RawMessage, bool) {
	call, ok := namedNode(value, "FuncCall")
	if !ok {
		return "", nil, false
	}
	fields, ok := objectFields(call)
	if !ok || !(functionIs(fields["funcname"], "format") || functionIs(fields["funcname"], "pg_catalog", "format")) {
		return "", nil, false
	}
	for field := range fields {
		switch field {
		case "funcname", "args", "funcformat", "location":
		default:
			return "", nil, false
		}
	}
	args, ok := rawList(fields["args"])
	if !ok || len(args) < 2 {
		return "", nil, false
	}
	template, ok := plainStringConstant(args[0])
	if !ok {
		return "", nil, false
	}
	return template, args[1:], true
}

const sessionNamePlaceholder = "eventidtest_session_name"

func formatOfSessionNames(value json.RawMessage) (string, bool, error) {
	template, args, ok := formatCall(value)
	if !ok {
		return "", false, nil
	}
	statement, specifiers, ok := formatTemplate(template, func(index int, specifier byte) (string, bool) {
		if index >= len(args) {
			return "", false
		}
		if literal, isLiteral := plainStringConstant(args[index]); isLiteral {
			if specifier != 'L' || strings.Contains(literal, `\`) {
				return "", false
			}
			return "'" + strings.ReplaceAll(literal, "'", "''") + "'", true
		}
		if specifier != 'I' || !sessionName(args[index]) {
			return "", false
		}
		return `"` + sessionNamePlaceholder + `"`, true
	})
	if !ok || specifiers != len(args) {
		return "", false, nil
	}
	owners, err := sessionNamesOnlyOwnSettings(statement)
	if err != nil || !owners {
		return "", false, err
	}
	return statement, true, nil
}

func sessionNamesOnlyOwnSettings(statement string) (bool, error) {
	tree, err := parseSQLJSON(statement)
	if err != nil {
		if isFatalParserError(err) {
			return false, err
		}
		return false, nil
	}
	owners := 0
	var walk func(raw json.RawMessage)
	walk = func(raw json.RawMessage) {
		if list, ok := rawList(raw); ok {
			for _, value := range list {
				walk(value)
			}
			return
		}
		fields, ok := objectFields(raw)
		if !ok {
			return
		}
		for kind, body := range fields {
			node, _ := objectFields(body)
			switch kind {
			case "AlterRoleSetStmt":
				role, _ := objectFields(node["role"])
				if rawString(role["rolename"]) == sessionNamePlaceholder {
					owners++
				}
				if rawString(node["database"]) == sessionNamePlaceholder {
					owners++
				}
			case "AlterDatabaseSetStmt":
				if rawString(node["dbname"]) == sessionNamePlaceholder {
					owners++
				}
			}
			walk(body)
		}
	}
	walk(json.RawMessage(tree))
	return owners == strings.Count(tree, sessionNamePlaceholder), nil
}

var sessionNameValues = map[string]bool{
	"SVFOP_CURRENT_USER":    true,
	"SVFOP_SESSION_USER":    true,
	"SVFOP_CURRENT_ROLE":    true,
	"SVFOP_CURRENT_CATALOG": true,
}

func sessionName(raw json.RawMessage) bool {
	if value, ok := namedNode(raw, "SQLValueFunction"); ok {
		fields, ok := objectFields(value)
		if !ok {
			return false
		}
		for field := range fields {
			switch field {
			case "op", "type", "typmod", "location":
			default:
				return false
			}
		}
		return sessionNameValues[rawString(fields["op"])]
	}
	call, ok := namedNode(raw, "FuncCall")
	if !ok {
		return false
	}
	fields, ok := objectFields(call)
	if !ok {
		return false
	}
	for field := range fields {
		switch field {
		case "funcname", "funcformat", "location":
		default:
			return false
		}
	}
	return functionIs(fields["funcname"], "current_database") || functionIs(fields["funcname"], "pg_catalog", "current_database")
}

// integerArgument reports an integer literal, or a bare name of a variable every declaration of
// which is an integer (integerVars).
func (w *sqlWalker) integerArgument(raw json.RawMessage) bool {
	if body, ok := namedNode(raw, "A_Const"); ok {
		fields, ok := objectFields(body)
		if !ok {
			return false
		}
		_, integer := fields["ival"]
		return integer
	}
	body, ok := namedNode(raw, "ColumnRef")
	if !ok {
		return false
	}
	fields, ok := objectFields(body)
	if !ok {
		return false
	}
	names, ok := rawList(fields["fields"])
	if !ok || len(names) != 1 {
		return false
	}
	return w.integerVars[rawStringValue(names[0])]
}

// formatWithZeros is template with 0 in place of each %s and '0' in place of each %L, as format()
// writes a zero, and how many it replaced. Another integer differs from zero by its digits and a
// sign, and a NULL one, which %s writes as nothing and %L as NULL, by a missing token or that word.
// Where each specifier stands alone (formatSpecifierStandsAlone) outside every quoted string and
// identifier, none of those joins another token, opens a comment or ends a quote, so the statement
// names no function and no string the zeros' statement does not. A template with a specifier
// anywhere else, any other '%', a '$', a backslash or a comment answers false.
func formatWithZeros(template string) (string, int, bool) {
	return formatTemplate(template, func(_ int, specifier byte) (string, bool) {
		switch specifier {
		case 's':
			return "0", true
		case 'L':
			return "'0'", true
		}
		return "", false
	})
}

func formatTemplate(template string, write func(index int, specifier byte) (string, bool)) (string, int, bool) {
	if strings.ContainsAny(template, `$\`) || strings.Contains(template, "--") || strings.Contains(template, "/*") {
		return "", 0, false
	}
	var statement strings.Builder
	specifiers := 0
	var quote byte
	for index := 0; index < len(template); index++ {
		character := template[index]
		switch {
		case quote != 0 && character == '%':
			return "", 0, false
		case quote != 0:
			if character == quote {
				quote = 0
			}
		case character == '\'' || character == '"':
			quote = character
		case character == '%':
			if index+1 == len(template) || !formatSpecifierStandsAlone(template, index) {
				return "", 0, false
			}
			text, ok := write(specifiers, template[index+1])
			if !ok {
				return "", 0, false
			}
			statement.WriteString(text)
			specifiers++
			index++
			continue
		}
		statement.WriteByte(character)
	}
	if quote != 0 {
		return "", 0, false
	}
	return statement.String(), specifiers, true
}

// formatSpecifierStandsAlone reports whether the two-character specifier at index of template
// has, on each side, the template's edge, whiteSpace, a parenthesis or a comma.
func formatSpecifierStandsAlone(template string, index int) bool {
	before := index == 0 || strings.IndexByte(whiteSpace+"(,", template[index-1]) >= 0
	after := index+2 >= len(template) || strings.IndexByte(whiteSpace+"),", template[index+2]) >= 0
	return before && after
}

func functionName(raw json.RawMessage) string {
	parts, _ := rawList(raw)
	name := ""
	for _, part := range parts {
		if name = rawStringValue(part); name == "" {
			return ""
		}
	}
	return strings.ToLower(name)
}

// functionIs reports whether a function name's parts are exactly want. The parser has already
// folded each unquoted part to lower case, so a quoted part in another case ("PG_CATALOG") names
// another schema and is not matched.
func functionIs(raw json.RawMessage, want ...string) bool {
	parts, ok := rawList(raw)
	if !ok || len(parts) != len(want) {
		return false
	}
	for index, part := range parts {
		if rawStringValue(part) != want[index] {
			return false
		}
	}
	return true
}

// asciiLower folds A to Z alone, as Postgres folds an unquoted identifier in a multibyte encoding.
func asciiLower(identifier string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, identifier)
}

// plainStringConstant is a string constant with no cast around it.
func plainStringConstant(raw json.RawMessage) (string, bool) {
	body, ok := namedNode(raw, "A_Const")
	if !ok {
		return "", false
	}
	fields, ok := objectFields(body)
	if !ok {
		return "", false
	}
	value, ok := objectFields(fields["sval"])
	if !ok {
		return "", false
	}
	return rawString(value["sval"]), true
}

func relationFields(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if body, ok := namedNode(raw, "RangeVar"); ok {
		raw = body
	}
	return objectFields(raw)
}

func objectFields(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	var fields map[string]json.RawMessage
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &fields) != nil {
		return nil, false
	}
	return fields, true
}

func namedNode(raw json.RawMessage, name string) (json.RawMessage, bool) {
	fields, ok := objectFields(raw)
	if !ok {
		return nil, false
	}
	body, ok := fields[name]
	return body, ok
}

func rawList(raw json.RawMessage) ([]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	var list []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &list) != nil {
		return nil, false
	}
	return list, true
}

func rawString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func rawInt(raw json.RawMessage) int {
	var value int
	_ = json.Unmarshal(raw, &value)
	return value
}

func rawStringValue(raw json.RawMessage) string {
	body, ok := namedNode(raw, "String")
	if !ok {
		return ""
	}
	fields, ok := objectFields(body)
	if !ok {
		return ""
	}
	return rawString(fields["sval"])
}

func stringValues(raw json.RawMessage) []string {
	if value := rawStringValue(raw); value != "" {
		return []string{value}
	}
	body, ok := namedNode(raw, "List")
	if !ok {
		return nil
	}
	fields, ok := objectFields(body)
	if !ok {
		return nil
	}
	items, ok := rawList(fields["items"])
	if !ok {
		return nil
	}
	values := make([]string, 0, len(items))
	for _, item := range items {
		if value := rawStringValue(item); value != "" {
			values = append(values, value)
		}
	}
	return values
}

// Profile (a PROFILE commit, INFRA-9347; not for merge) sums the wall time of the calls a Walk
// makes, on the goroutine that runs it, when its Visitor names the Profile: each parse of SQL
// (parse_sql) and of PL/pgSQL (parse_plpgsql), each scan (scan), each decode of a parse tree's
// JSON into its statements or functions (json_decode), each split of a statement's tree into its
// nodes (tree_nodes), each walk of a PL/pgSQL tree (walk_pl), and each Walk as a whole (walk). A
// step's Total holds the steps it holds (a nested parse in walk_pl); its Self does not. Ctx
// carries the pprof labels of the caller's phase: each step runs under them with the label step
// added, and the goroutine is left with Ctx's labels, so a Walk's goroutine must carry them already.
type Profile struct {
	Ctx   context.Context
	mu    sync.Mutex
	steps map[string]*ProfileStep
}

// ProfileStep is what a Profile summed of one step.
type ProfileStep struct {
	Count                       int64
	Total, Self, Max, First     time.Duration
	Over10ms, Over100ms, Over1s int64
}

func (p *Profile) add(step string, total, self time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.steps == nil {
		p.steps = map[string]*ProfileStep{}
	}
	s := p.steps[step]
	if s == nil {
		s = &ProfileStep{First: total}
		p.steps[step] = s
	}
	s.Count++
	s.Total += total
	s.Self += self
	s.Max = max(s.Max, total)
	if total >= 10*time.Millisecond {
		s.Over10ms++
	}
	if total >= 100*time.Millisecond {
		s.Over100ms++
	}
	if total >= time.Second {
		s.Over1s++
	}
}

// Steps answers a copy of what p summed, by step.
func (p *Profile) Steps() map[string]ProfileStep {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]ProfileStep, len(p.steps))
	for name, s := range p.steps {
		out[name] = *s
	}
	return out
}

type profileFrame struct {
	ctx   context.Context
	child time.Duration
}

type profileBinding struct {
	profile *Profile
	frames  []profileFrame
}

var (
	boundProfiles sync.Map // goroutine id -> *profileBinding
	profilesBound atomic.Int64
)

func goroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	field := bytes.TrimPrefix(buf[:n], []byte("goroutine "))
	if end := bytes.IndexByte(field, ' '); end >= 0 {
		field = field[:end]
	}
	id, _ := strconv.ParseUint(string(field), 10, 64)
	return id
}

func bind(profile *Profile) (id uint64, binding *profileBinding) {
	ctx := profile.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	id, binding = goroutineID(), &profileBinding{profile: profile, frames: []profileFrame{{ctx: ctx}}}
	boundProfiles.Store(id, binding)
	profilesBound.Add(1)
	return id, binding
}

func unbind(id uint64, binding *profileBinding, spent time.Duration) {
	binding.profile.add("walk", spent, spent-binding.frames[0].child)
	boundProfiles.Delete(id)
	profilesBound.Add(-1)
}

func boundBinding() *profileBinding {
	if profilesBound.Load() == 0 {
		return nil
	}
	binding, _ := boundProfiles.Load(goroutineID())
	b, _ := binding.(*profileBinding)
	return b
}

// FirstParserCall is the first parser call this process started (parse_sql, parse_plpgsql or
// scan): go-pgquery compiles and instantiates libpg_query's WebAssembly module inside it (its
// initWASM, under a sync.Once), so its time holds that work.
type FirstParserCall struct {
	Step     string
	Started  time.Time
	Spent    time.Duration
	Profiled bool
	Done     bool
}

var firstParserCall struct {
	started atomic.Bool
	mu      sync.Mutex
	call    FirstParserCall
}

// ProcessFirstParserCall answers the first parser call of this process, Done false while it runs
// or where none started.
func ProcessFirstParserCall() FirstParserCall {
	firstParserCall.mu.Lock()
	defer firstParserCall.mu.Unlock()
	return firstParserCall.call
}

func timedStep[T any](step string, parser bool, call func() (T, error)) (T, error) {
	first := parser && !firstParserCall.started.Load() && firstParserCall.started.CompareAndSwap(false, true)
	binding := boundBinding()
	if binding == nil && !first {
		return call()
	}
	began := time.Now()
	if first {
		defer func() {
			firstParserCall.mu.Lock()
			firstParserCall.call = FirstParserCall{Step: step, Started: began, Spent: time.Since(began), Profiled: binding != nil, Done: true}
			firstParserCall.mu.Unlock()
		}()
	}
	if binding == nil {
		return call()
	}
	top := len(binding.frames) - 1
	ctx := pprof.WithLabels(binding.frames[top].ctx, pprof.Labels("step", step))
	binding.frames = append(binding.frames, profileFrame{ctx: ctx})
	pprof.SetGoroutineLabels(ctx)
	defer func() {
		spent := time.Since(began)
		frame := binding.frames[top+1]
		binding.frames = binding.frames[:top+1]
		binding.frames[top].child += spent
		pprof.SetGoroutineLabels(binding.frames[top].ctx)
		binding.profile.add(step, spent, spent-frame.child)
	}()
	return call()
}

package eventidtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	pganalyze "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	pgparser "github.com/wasilibs/go-pgquery/parser"
)

// FindingKind is a condition the event-id guards must account for in a parsed SQL tree.
type FindingKind string

const (
	SequenceCall             FindingKind = "sequence call"
	SequenceFunctionNamed    FindingKind = "sequence function named"
	TextReadingSetting       FindingKind = "setting that changes how SQL text reads"
	SequenceAlter            FindingKind = "sequence alter"
	DynamicSQL               FindingKind = "dynamic SQL"
	EventWriteWithoutColumns FindingKind = "event write without columns"
	EventWriteExplicitID     FindingKind = "event write explicit id"
	DerivedEventTable        FindingKind = "derived event table"
)

// Finding is one unsafe SQL construct. Name identifies a called function where there is one, and
// otherwise says what was found, as a phrase that reads on its own; it is empty for an
// EventWriteWithoutColumns, EventWriteExplicitID or DerivedEventTable finding, whose Kind says
// what was found. Statement is the top-level statement of the analysed text that contains it,
// with Location its byte offset in that text: a sequence function's own call where the call is in
// that statement's text, else the statement's start, so a finding inside a routine body, an
// EXECUTE it reads or a ts_stat query names the statement that holds it. Safe is a sequence call
// that draws no event id: the one pg_catalog.currval read of the latest event id
// (store.LatestEventID), or a nextval or setval of one plain string literal naming another
// sequence. A SequenceFunctionNamed finding is nextval or setval named other than as the function
// a call calls, where no call shows which sequence it draws from. A TextReadingSetting finding is
// SQL that sets, or may set, one of TextReadingSettings, by its name or by a change whose setting
// no literal names.
type Finding struct {
	Kind      FindingKind
	Name      string
	Safe      bool
	Statement string
	Location  int
}

// Analysis is the parser's account of SQL relevant to the event-id guards.
type Analysis struct {
	Findings []Finding
}

type parsedStatement struct {
	stmt     json.RawMessage
	location int
	length   int
}

// Analyze parses sql with PostgreSQL's parser and walks each statement's tree, with the routine
// bodies, DO blocks, constant EXECUTE strings, EXECUTE statements of format() over integers
// (formatOfIntegers) or over string literals and the session's own names (formatOfSessionNames)
// and constant ts_stat and ts_rewrite queries it holds. Findings with Safe set draw no event id;
// every other finding is an offence for its caller to report.
func Analyze(sql string) (Analysis, error) {
	return analyzeSQL(sql, nil)
}

func analyzeSQL(sql string, visitor *Visitor) (Analysis, error) {
	statements, err := parseStatements(sql)
	if err != nil {
		return Analysis{}, err
	}
	walker := sqlWalker{seen: map[Finding]bool{}, visitor: visitor}
	for _, statement := range statements {
		walker.statement, walker.location = statementText(sql, statement)
		walker.statementKind = nodeKind(statement.stmt)
		if err := walker.walkSQLValue(statement.stmt); err != nil {
			return Analysis{}, err
		}
	}
	return Analysis{Findings: walker.findings}, nil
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
	return parseWithRecovery(pgparser.ParseToJSON, sql)
}

func parsePLpgSQLJSON(source string) (string, error) {
	return parseWithRecovery(pgparser.ParsePlPgSqlToJSON, source)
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
	if err := json.Unmarshal([]byte(tree), &parsed); err != nil {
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
	statement     string
	statementKind string
	location      int
	findings      []Finding
	seen          map[Finding]bool
	// integerVars is each variable name of the PL/pgSQL routine being walked whose every
	// declaration there is of an integer type (formatOfIntegers).
	integerVars map[string]bool
	visitor     *Visitor
	plpgsqlTree json.RawMessage
}

func (w *sqlWalker) add(kind FindingKind, name string) {
	w.addFinding(Finding{Kind: kind, Name: name, Statement: w.statement, Location: w.location})
}

func (w *sqlWalker) addFinding(finding Finding) {
	if !w.seen[finding] {
		w.seen[finding] = true
		w.findings = append(w.findings, finding)
	}
}

// readNestedSQL adds findings only after a successful parse, attributing them to the statement
// that holds the nested text. An ordinary error leaves the caller free to choose its fallback;
// a parserPanicError must be returned without retrying or adding an unreadable finding.
func (w *sqlWalker) readNestedSQL(sql string) error {
	analysis, err := analyzeSQL(sql, w.visitor)
	if err != nil {
		return err
	}
	for index := range analysis.Findings {
		finding := &analysis.Findings[index]
		finding.Statement, finding.Location = w.statement, w.location
		w.addFinding(*finding)
	}
	return nil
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

// walkSQLValue walks each node of a parse tree and hands the node kinds it knows to their readers.
// A call's name is read by readFunction alone, since the call shows which sequence it draws from;
// readName reads each other String node of the tree and readStringConstant each string constant,
// whichever statement of the tree holds them.
func (w *sqlWalker) walkSQLValue(raw json.RawMessage) error {
	return w.walkSQLNode(readJSONTree(raw))
}

func (w *sqlWalker) walkSQLNode(node *jsonNode) error {
	if node.object {
		for _, member := range node.members {
			kind, body := member.name, member.value.raw
			if w.visitor != nil {
				if err := w.visitNode(kind, body); err != nil {
					return err
				}
				if err := w.walkSQLNode(member.value); err != nil {
					return err
				}
				continue
			}
			var err error
			switch kind {
			case "FuncCall":
				if err := w.readFunction(body); err != nil {
					return err
				}
				if err := w.walkCallArguments(body); err != nil {
					return err
				}
				continue
			case "String":
				w.readName(body)
			case "A_Const":
				w.readStringConstant(body)
			case "VariableSetStmt":
				w.readSetting(body)
			case "AlterDatabaseSetStmt", "AlterRoleSetStmt", "AlterSystemStmt":
				// libpg_query writes their setstmt's fields without the VariableSetStmt node name.
				fields, _ := objectFields(body)
				w.readSetting(fields["setstmt"])
			case "InsertStmt":
				w.readSystemWrite(body)
				w.readInsert(body)
			case "MergeStmt":
				w.readSystemWrite(body)
				w.readMerge(body)
			case "UpdateStmt":
				w.readSystemWrite(body)
				w.readUpdate(body)
			case "DeleteStmt":
				w.readSystemWrite(body)
			case "ViewStmt":
				w.readViewQuery(body)
			case "CreateTableAsStmt":
				if fields, _ := objectFields(body); rawString(fields["objtype"]) == "OBJECT_MATVIEW" {
					w.readViewQuery(body)
				}
			case "RuleStmt":
				w.readRuleActions(body)
			case "CopyStmt":
				w.readCopyTarget(body)
				w.readCopy(body)
			case "DiscardStmt":
				if fields, _ := objectFields(body); rawString(fields["target"]) == "DISCARD_ALL" {
					w.add(TextReadingSetting, "DISCARD ALL, which resets every setting, in a "+w.statementKind)
				}
			case "CreateExtensionStmt":
				w.readExtension(body)
			case "CreateStmt":
				w.readCreateTable(body)
			case "CreateForeignTableStmt":
				w.readForeignTable(body)
			case "AlterTableStmt":
				w.readAlterTable(body)
			case "AlterSeqStmt":
				w.readAlterSequence(body, "sequence")
			case "TruncateStmt":
				w.readTruncate(body)
			case "RenameStmt", "AlterObjectSchemaStmt":
				w.readAlterSequence(body, "relation")
				w.readFormatRoutine(renamedRoutine(body))
			case "DefineStmt":
				w.readFormatRoutine(definedAggregate(body))
			case "DoStmt":
				err = w.readRoutine(body, true)
			case "CreateFunctionStmt":
				fields, _ := objectFields(body)
				name, _ := functionName(fields["funcname"])
				w.readFormatRoutine(name)
				err = w.readRoutine(body, false)
			}
			if err != nil {
				return err
			}
			if err := w.walkSQLNode(member.value); err != nil {
				return err
			}
		}
		return nil
	}
	for _, item := range node.items {
		if err := w.walkSQLNode(item); err != nil {
			return err
		}
	}
	return nil
}

// walkCallArguments walks every field of a call but its name, where readFunction has read that name.
func (w *sqlWalker) walkCallArguments(raw json.RawMessage) error {
	fields, _ := objectFields(raw)
	_, named := functionName(fields["funcname"])
	for field, value := range fields {
		if field == "funcname" && named {
			continue
		}
		if err := w.walkSQLValue(value); err != nil {
			return err
		}
	}
	return nil
}

// sequenceFunctions are the functions that draw from a sequence or move it, so that an event id
// can be handed out outside the insert's default.
var sequenceFunctions = []string{"nextval", "setval"}

// TextReadingSettings are the settings under which PostgreSQL's scanner reads the same bytes of
// SQL text differently, where libpg_query reads every text under one fixed value of each:
// standard_conforming_strings off makes a backslash escape the quote after it, so a literal runs
// on and text libpg_query reads as a string or an alias runs as statements; backslash_quote
// decides whether a \' in a literal is taken. client_encoding converts only text that arrives from
// the client, not a body already stored in the server's encoding, but under backslash_quote's
// default, safe_encoding, the scanner refuses a \' whenever client_encoding is one that is not
// safe for it (SJIS, BIG5, GBK, UHC, GB18030), so it too decides how a literal reads. PL/pgSQL
// reads a routine's body when it runs, under the session's values or the routine's own SET clause,
// so a value set anywhere can reach a body read later. The scanner takes no other setting:
// escape_string_warning only warns. The catalog guard reads the same list.
var TextReadingSettings = []string{"standard_conforming_strings", "backslash_quote", "client_encoding"}

// settingFunctions set a setting by a name or a text the guard does not read: set_config, whose
// call readFunction reads, named anywhere else; pg_reload_conf; and the functions that write a
// server file, such as postgresql.auto.conf, for a reload to read.
var settingFunctions = []string{"set_config", "pg_reload_conf", "lo_export", "pg_file_write", "pg_file_rename",
	"pg_file_unlink", "pg_file_sync"}

// sqlTextFunctions run SQL text they are given: dblink's in a session of their own, the others as
// a query. Each is refused wherever it is named, a direct call included, but ts_stat and
// ts_rewrite, whose direct call readFunction reads. cursor_to_xml and cursor_to_xmlschema read a
// cursor already open and run no text, so they are not listed.
var sqlTextFunctions = []string{"dblink", "dblink_exec", "dblink_send_query", "dblink_open", "ts_stat", "ts_rewrite",
	"query_to_xml", "query_to_xmlschema", "query_to_xml_and_xmlschema"}

// settingAndSQLTextNames are the names readSettingAndSQLTextNames refuses, each row's names as its
// kind of finding, with its suffix after the name. A row marked whole counts a name inside a string
// only where it stands as a whole identifier: the SQL-text functions' names are short, and an
// ordinary word holds one ('events_status' holds ts_stat). The settings' and setting functions'
// names count anywhere in a string.
var settingAndSQLTextNames = []struct {
	names  []string
	kind   FindingKind
	suffix string
	whole  bool
}{
	{TextReadingSettings, TextReadingSetting, "", false},
	{settingFunctions, TextReadingSetting, "", false},
	{sqlTextFunctions, DynamicSQL, ", which runs SQL text,", true},
}

// readName refuses a String node of the tree, an identifier or a name given as a string, that is
// nextval or setval: a name list's last part, an operator's or aggregate's function, a cast's,
// trigger's or handler's; or that is a name readSettingAndSQLTextNames refuses. Case is ignored,
// so a quoted name in other case is refused too.
func (w *sqlWalker) readName(raw json.RawMessage) {
	fields, _ := objectFields(raw)
	name := rawString(fields["sval"])
	for _, function := range sequenceFunctions {
		if strings.EqualFold(name, function) {
			w.add(SequenceFunctionNamed, function+" in a "+w.statementKind)
		}
	}
	w.readSettingAndSQLTextNames(name, false, "a "+w.statementKind)
}

// formatRoutine is the name readFormatRoutine refuses a migration's routine: formatCall reads a bare
// format() call as pg_catalog's, and PostgreSQL runs in its place a routine of that name whose
// arguments match better, such as a format(text, integer) for an integer argument or a
// format(text, name) for a session name, on any search path.
const formatRoutine = "format"

// readFormatRoutine refuses name, case ignored, as the name of a routine a statement creates or
// renames, in any schema: a CREATE FUNCTION or CREATE PROCEDURE, OR REPLACE included, a CREATE
// AGGREGATE (definedAggregate), and an ALTER FUNCTION, PROCEDURE, ROUTINE or AGGREGATE ... RENAME
// TO (renamedRoutine).
func (w *sqlWalker) readFormatRoutine(name string) {
	if strings.EqualFold(name, formatRoutine) {
		w.add(DynamicSQL, "format as the name of a routine, which a bare format() call can run, in a "+w.statementKind)
	}
}

// renamedRoutine is the new name a RenameStmt gives a function, procedure, routine or aggregate,
// "" for any other rename and for an AlterObjectSchemaStmt, which renames nothing.
func renamedRoutine(body json.RawMessage) string {
	fields, _ := objectFields(body)
	switch rawString(fields["renameType"]) {
	case "OBJECT_FUNCTION", "OBJECT_PROCEDURE", "OBJECT_ROUTINE", "OBJECT_AGGREGATE":
		return rawString(fields["newname"])
	}
	return ""
}

// definedAggregate is the name a DefineStmt gives an aggregate, "" for any other object it defines.
func definedAggregate(body json.RawMessage) string {
	fields, _ := objectFields(body)
	if rawString(fields["kind"]) != "OBJECT_AGGREGATE" {
		return ""
	}
	name, _ := functionName(fields["defnames"])
	return name
}

// readStringConstant refuses a string constant that holds the name nextval or setval anywhere in
// it, or a name readSettingAndSQLTextNames refuses, such as a regproc literal or set_config's first
// argument: the guard does not read what a string is for, so it refuses one that holds such a name
// whatever its use.
func (w *sqlWalker) readStringConstant(raw json.RawMessage) {
	fields, _ := objectFields(raw)
	value, _ := objectFields(fields["sval"])
	text := strings.ToLower(rawString(value["sval"]))
	for _, function := range sequenceFunctions {
		if strings.Contains(text, function) {
			w.add(SequenceFunctionNamed, function+" in a string constant of a "+w.statementKind)
		}
	}
	w.readSettingAndSQLTextNames(text, true, "a string constant of a "+w.statementKind)
}

// readSettingAndSQLTextNames refuses each name of settingAndSQLTextNames that text is, or holds
// when within is set, case ignored; where says in what it stands.
func (w *sqlWalker) readSettingAndSQLTextNames(text string, within bool, where string) {
	lower := strings.ToLower(text)
	for _, row := range settingAndSQLTextNames {
		for _, name := range row.names {
			var named bool
			switch {
			case !within:
				named = strings.EqualFold(text, name)
			case row.whole:
				named = holdsWholeName(lower, name)
			default:
				named = strings.Contains(lower, name)
			}
			if named {
				w.add(row.kind, name+row.suffix+" in "+where)
			}
		}
	}
}

// holdsWholeName reports whether text holds name with no ASCII letter, digit or underscore on
// either side. A $ or a non-ASCII letter beside it is taken to end the identifier, though
// PostgreSQL reads either as part of one, so the test refuses more strings, never fewer.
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

// readSetting refuses a SET, SET LOCAL, RESET or SET ... FROM CURRENT of a name
// readSettingAndSQLTextNames refuses, wherever it stands: a statement of its own, a routine's SET
// clause, ALTER FUNCTION, ALTER DATABASE, ALTER ROLE or ALTER SYSTEM. It refuses RESET ALL too,
// which puts every setting back to the database's or role's value, not the value the runner reads
// migrations under.
func (w *sqlWalker) readSetting(raw json.RawMessage) {
	fields, _ := objectFields(raw)
	if rawString(fields["kind"]) == "VAR_RESET_ALL" {
		w.add(TextReadingSetting, "RESET ALL, which resets every setting, in a "+w.statementKind)
		return
	}
	w.readSettingAndSQLTextNames(rawString(fields["name"]), false, "a "+w.statementKind)
}

func (w *sqlWalker) readFunction(raw json.RawMessage) error {
	fields, ok := objectFields(raw)
	if !ok {
		return nil
	}
	name, ok := functionName(fields["funcname"])
	if !ok {
		return nil
	}
	location := w.location
	if at := rawInt(fields["location"]); at > location {
		location = at
	}
	switch name {
	case "nextval", "setval":
		w.addFinding(Finding{Kind: SequenceCall, Name: name, Safe: otherSequenceLiteral(fields, name), Statement: w.statement, Location: location})
	case "set_config":
		// A literal name is read by readStringConstant as the walk goes on; any other name is one
		// the migration computes, which the guard cannot read.
		if args, _ := rawList(fields["args"]); len(args) == 0 {
			w.add(TextReadingSetting, "set_config with no setting name, in a "+w.statementKind)
		} else if _, literal := plainStringConstant(args[0]); !literal {
			w.add(TextReadingSetting, "set_config of a setting name it computes, in a "+w.statementKind)
		}
	case "currval":
		w.addFinding(Finding{Kind: SequenceCall, Name: name, Safe: safeLatestEventID(fields), Statement: w.statement, Location: location})
	case "ts_stat":
		// ts_stat(sqlquery text [, weights text]) runs its first argument.
		return w.readQueryArgument(fields, 0, name)
	case "ts_rewrite":
		// ts_rewrite(query, select) runs its second argument; ts_rewrite(query, target,
		// substitute) takes three tsqueries and runs nothing.
		if args, _ := rawList(fields["args"]); len(args) != 3 {
			return w.readQueryArgument(fields, 1, name)
		}
	default:
		w.readSettingAndSQLTextNames(name, false, "a "+w.statementKind)
	}
	return nil
}

// readQueryArgument reads the argument at index of a function that runs it as SQL text, as a
// constant EXECUTE is read: a string constant is parsed and walked, and anything else is SQL the
// guard cannot read.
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

// readAlterSequence reports an ALTER SEQUENCE, a rename or a move to another schema of
// events_id_seq, whose relation is the field named field: a restart or a negative increment hands
// out ids at or below a proven horizon, as a setval would, and a renamed or moved sequence is one
// the guards no longer read by name.
func (w *sqlWalker) readAlterSequence(raw json.RawMessage, field string) {
	fields, ok := objectFields(raw)
	if ok && eventIDSequenceRelation(fields[field]) {
		w.add(SequenceAlter, "an ALTER, rename or move of events_id_seq")
	}
}

// readTruncate refuses every TRUNCATE ... RESTART IDENTITY, since restarting events_id_seq moves
// the id the next insert draws as a setval would, and the text cannot show which tables the
// statement reaches: a CASCADE follows foreign keys, a parent reaches the tables that inherit it,
// a partitioned table reaches its partitions, and a renamed events keeps its sequence. A TRUNCATE
// without RESTART IDENTITY draws no id and moves no sequence.
func (w *sqlWalker) readTruncate(raw json.RawMessage) {
	fields, _ := objectFields(raw)
	if string(fields["restart_seqs"]) == "true" {
		w.add(SequenceAlter, "TRUNCATE ... RESTART IDENTITY, which can restart events_id_seq whatever table it names")
	}
}

func (w *sqlWalker) readInsert(raw json.RawMessage) {
	fields, ok := objectFields(raw)
	if !ok || !eventRelation(fields["relation"]) {
		return
	}
	w.readInsertTargets(fields["cols"])
	if conflict, ok := objectFields(fields["onConflictClause"]); ok && rawString(conflict["action"]) == "ONCONFLICT_UPDATE" {
		w.readUpdateTargets(conflict["targetList"])
	}
}

func (w *sqlWalker) readMerge(raw json.RawMessage) {
	fields, ok := objectFields(raw)
	if !ok || !eventRelation(fields["relation"]) {
		return
	}
	clauses, _ := rawList(fields["mergeWhenClauses"])
	for _, clause := range clauses {
		body, ok := namedNode(clause, "MergeWhenClause")
		if !ok {
			continue
		}
		action, ok := objectFields(body)
		if !ok {
			continue
		}
		switch rawString(action["commandType"]) {
		case "CMD_INSERT":
			w.readInsertTargets(action["targetList"])
		case "CMD_UPDATE":
			w.readUpdateTargets(action["targetList"])
		}
	}
}

func (w *sqlWalker) readUpdate(raw json.RawMessage) {
	fields, ok := objectFields(raw)
	if ok && eventRelation(fields["relation"]) {
		w.readUpdateTargets(fields["targetList"])
	}
}

// readSystemWrite refuses an INSERT, UPDATE, DELETE, MERGE or COPY FROM of a relation
// readSystemRelation refuses.
func (w *sqlWalker) readSystemWrite(raw json.RawMessage) {
	fields, _ := objectFields(raw)
	w.readSystemRelation(fields["relation"], "a write of")
}

// readSystemRelation refuses a relation of PostgreSQL's own (schema pg_catalog, or a name
// starting pg_, in any schema and case) that how reaches: pg_settings or pg_db_role_setting, which
// set a setting by the rows written to them, as a setting change no literal names; and any other,
// such as pg_proc's proconfig or pg_operator's oprcode, as SQL it cannot read: no real migration
// writes one, and the guard reads none of the routines or settings such a write changes.
func (w *sqlWalker) readSystemRelation(raw json.RawMessage, how string) {
	relation, ok := relationFields(raw)
	if !ok {
		return
	}
	name := strings.ToLower(rawString(relation["relname"]))
	switch {
	case name == "pg_settings" || name == "pg_db_role_setting":
		w.add(TextReadingSetting, how+" "+name+" in a "+w.statementKind)
	case strings.EqualFold(rawString(relation["schemaname"]), "pg_catalog") || strings.HasPrefix(name, "pg_"):
		w.add(DynamicSQL, how+" "+name+", a catalog of PostgreSQL's own")
	}
}

// readViewQuery refuses a view or a materialized view whose query reads, at any depth, a relation
// readSystemRelation refuses. PostgreSQL rewrites a write to a simple view onto the relation
// under it, so an UPDATE of a view over pg_settings runs pg_settings' update rule, which calls
// set_config, and one of a view over pg_proc writes pg_proc, though neither write names the
// catalog. The query is refused for what it reads, whether or not PostgreSQL can write through the
// view, so a view over such a view is refused at the inner one.
func (w *sqlWalker) readViewQuery(raw json.RawMessage) {
	fields, _ := objectFields(raw)
	w.readSystemRelations(fields["query"], "a view reading")
}

// readRuleActions refuses a rule whose actions name, at any depth, a relation readSystemRelation
// refuses, as readViewQuery refuses a view's query: an action runs in place of, or beside, a write
// to the rule's table, which does not name what the action reaches. An action that writes such a
// relation is refused here and by readSystemWrite both.
func (w *sqlWalker) readRuleActions(raw json.RawMessage) {
	fields, _ := objectFields(raw)
	w.readSystemRelations(fields["actions"], "a rule's action naming")
}

// readSystemRelations refuses, as how, each relation under raw, at any depth (a subquery's, a
// CTE's or a join's included), that readSystemRelation refuses. A relation is read by its shape, a
// node with a relname, since libpg_query writes one without its RangeVar node name where the
// field can hold nothing else.
func (w *sqlWalker) readSystemRelations(raw json.RawMessage, how string) {
	if fields, ok := objectFields(raw); ok {
		if _, relation := fields["relname"]; relation {
			w.readSystemRelation(raw, how)
		}
		for _, value := range fields {
			w.readSystemRelations(value, how)
		}
		return
	}
	if list, ok := rawList(raw); ok {
		for _, value := range list {
			w.readSystemRelations(value, how)
		}
	}
}

// readCopyTarget refuses a COPY with PROGRAM, in either direction, which runs a shell command the
// guard cannot read; a COPY TO a server file, which can write the server's configuration (as
// postgresql.auto.conf) for a reload to read; and a COPY FROM into a relation readSystemWrite
// refuses.
func (w *sqlWalker) readCopyTarget(raw json.RawMessage) {
	fields, _ := objectFields(raw)
	switch {
	case string(fields["is_program"]) == "true":
		w.add(DynamicSQL, "COPY with PROGRAM, a shell command")
	case string(fields["is_from"]) == "true":
		w.readSystemWrite(raw)
	case rawString(fields["filename"]) != "":
		w.add(TextReadingSetting, "COPY TO a server file, in a "+w.statementKind)
	}
}

// readableExtensions are the extensions the migrations create, each pinned in this repository's
// PostgreSQL image, whose scripts define no function that runs SQL text. Any other extension is
// refused, since its script is SQL the guard does not read and its functions can run SQL a
// migration computes (dblink, postgres_fdw): a new one waits until it is named here and a review
// shows it runs no computed SQL.
var readableExtensions = []string{"btree_gin", "pg_textsearch", "vector"}

func (w *sqlWalker) readExtension(raw json.RawMessage) {
	fields, _ := objectFields(raw)
	name := rawString(fields["extname"])
	for _, readable := range readableExtensions {
		if name == readable {
			return
		}
	}
	w.add(DynamicSQL, "extension "+name+", whose script the guard does not read")
}

func (w *sqlWalker) readCopy(raw json.RawMessage) {
	fields, ok := objectFields(raw)
	if !ok || !eventRelation(fields["relation"]) || string(fields["is_from"]) != "true" {
		return
	}
	columns, _ := rawList(fields["attlist"])
	if len(columns) == 0 {
		w.add(EventWriteWithoutColumns, "")
		return
	}
	for _, column := range columns {
		if strings.EqualFold(rawStringValue(column), "id") {
			w.add(EventWriteExplicitID, "")
			return
		}
	}
}

func (w *sqlWalker) readInsertTargets(raw json.RawMessage) {
	targets, _ := rawList(raw)
	if len(targets) == 0 {
		w.add(EventWriteWithoutColumns, "")
	} else if targetsIncludeID(targets) {
		w.add(EventWriteExplicitID, "")
	}
}

func (w *sqlWalker) readUpdateTargets(raw json.RawMessage) {
	targets, _ := rawList(raw)
	if targetsIncludeID(targets) {
		w.add(EventWriteExplicitID, "")
	}
}

// Row assignments carry one ResTarget per assigned column, just like single-column assignments.
// Only these target names matter: an id read in a value expression is not an assignment to id.
func targetsIncludeID(targets []json.RawMessage) bool {
	for _, target := range targets {
		body, ok := namedNode(target, "ResTarget")
		if !ok {
			continue
		}
		fields, ok := objectFields(body)
		if ok && strings.EqualFold(rawString(fields["name"]), "id") {
			return true
		}
	}
	return false
}

func (w *sqlWalker) readCreateTable(raw json.RawMessage) {
	fields, ok := objectFields(raw)
	if !ok {
		return
	}
	if relationsContainEvent(fields["inhRelations"]) || tableLikeUsesEvent(fields["tableElts"]) {
		w.add(DerivedEventTable, "")
	}
}

func (w *sqlWalker) readForeignTable(raw json.RawMessage) {
	fields, ok := objectFields(raw)
	if ok {
		w.readCreateTable(fields["base"])
	}
}

func (w *sqlWalker) readAlterTable(raw json.RawMessage) {
	fields, ok := objectFields(raw)
	if !ok {
		return
	}
	// ALTER SEQUENCE ... OWNER TO, and ALTER TABLE run on a sequence, parse as an ALTER TABLE.
	if eventIDSequenceRelation(fields["relation"]) {
		w.add(SequenceAlter, "an ALTER, rename or move of events_id_seq")
	}
	commands, ok := rawList(fields["cmds"])
	if !ok {
		return
	}
	for _, command := range commands {
		body, ok := namedNode(command, "AlterTableCmd")
		if !ok {
			continue
		}
		commandFields, ok := objectFields(body)
		if !ok {
			continue
		}
		switch rawString(commandFields["subtype"]) {
		case "AT_AddInherit":
			if eventRelation(commandFields["def"]) {
				w.add(DerivedEventTable, "")
			}
		case "AT_AttachPartition":
			if eventRelation(fields["relation"]) {
				w.add(DerivedEventTable, "")
			}
		case "AT_ColumnDefault", "AT_AddIdentity", "AT_SetIdentity", "AT_DropIdentity":
			// A new default or identity for events.id draws its ids from something other
			// than events_id_seq's one counter.
			if eventRelation(fields["relation"]) && strings.EqualFold(rawString(commandFields["name"]), "id") {
				w.add(SequenceAlter, "a new default or identity of events.id")
			}
		}
	}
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
	tag := "$event_id_guard$"
	for strings.Index(rewritten+tag, tag) != len(rewritten) {
		tag = tag[:len(tag)-1] + "_$"
	}
	return w.readPLpgSQL("create function event_id_guard() returns trigger language plpgsql as "+tag+rewritten+tag, body)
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
// refuse, in a declaration or in a statement such as `x := y % rowtype;`. Each line break of the
// replaced text is kept, so the parsed routine's lines are the lines readRecordDefaults scans. A
// declaration with a default is not rewritten and stays a scalar, whose default the walk reads. A
// body the scanner cannot read is left as it is, for the parse and readRecordDefaults to refuse;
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
// refuses a record default the tree leaves out and walks the rest of the tree.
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
	if err := json.Unmarshal([]byte(tree), &functions); err != nil {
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
	return w.walkPLValue(json.RawMessage(tree))
}

// plpgsqlFunction is what the guard reads of one routine of a parsed PL/pgSQL tree: its datums,
// each under its node name (PLpgSQL_var, PLpgSQL_rec, PLpgSQL_row and the others), and its action.
type plpgsqlFunction struct {
	Datums []map[string]plpgsqlDatum `json:"datums"`
	Action json.RawMessage           `json:"action"`
}

// plpgsqlDatum is the part of a datum the guard reads: its name, a record's line and number, and a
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

// readRecordDefaults refuses a routine that gives one of its record variables, on lines (the
// routine's recordLines), a default. libpg_query's JSON writes a scalar variable's default
// (default_val) but not a record's, so the walk of the tree never reads that expression.
// libpg_query takes for a record every variable whose type text it reads as RECORD, any prefix of
// the word among them (a domain named rec), so the records come from the tree's own PLpgSQL_rec
// entries, whatever their type's spelling. Their declarations are read with libpg_query's scanner,
// which reads comments, quoted names and strings as PostgreSQL does. A record's lineno is the line
// of its name, counted from the body's first line, as the scanner's offsets are; NEW and OLD,
// which no DECLARE section holds, have none. A declaration ends at the first ';' token after its
// name, so it lies within the tokens of that line and, where the line does not end with ';', the
// tokens up to the next ';'. A ':=', '=' or DEFAULT among them refuses the routine, even one that
// belongs to another declaration on the same line, since the guard refuses what it cannot show to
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
// guard cannot read, so it answers true.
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
	defer func() {
		if value := recover(); value != nil {
			err = &parserPanicError{value: value}
		}
	}()
	return pgquery.Scan(input)
}

func (w *sqlWalker) walkPLValue(raw json.RawMessage) error {
	return w.walkPLNode(readJSONTree(raw))
}

func (w *sqlWalker) walkPLNode(node *jsonNode) error {
	for _, member := range node.members {
		var err error
		switch body := member.value.raw; member.name {
		case "PLpgSQL_stmt_dynexecute":
			err = w.readDynamicField(body, "query", true)
		case "PLpgSQL_stmt_dynfors":
			err = w.readDynamicField(body, "query", false)
		case "PLpgSQL_stmt_open", "PLpgSQL_stmt_return_query":
			err = w.readDynamicField(body, "dynquery", false)
		case "PLpgSQL_expr":
			err = w.readPLExpression(body)
		default:
			err = w.walkPLNode(member.value)
		}
		if err != nil {
			return err
		}
	}
	for _, item := range node.items {
		if err := w.walkPLNode(item); err != nil {
			return err
		}
	}
	return nil
}

// readDynamicField reads the field named name of a PL/pgSQL statement as the SQL text it runs;
// execute marks a plain EXECUTE, which requires its query field and is the one statement whose
// query the guard also reads as a format() call (formatOfIntegers, formatOfSessionNames). A RETURN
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
// holds nothing but its one target (selectedValue); anything else is SQL the guard cannot read.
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
		return w.readNestedSQLOrFlag("/* event-id guard */ select "+query, "unreadable PL/pgSQL expression")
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
// the expression and none of which the guard reads.
func selectedValue(expression string) (json.RawMessage, bool, error) {
	statements, err := parseStatements("/* event-id guard */ select " + expression)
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

func functionName(raw json.RawMessage) (string, bool) {
	parts, ok := rawList(raw)
	if !ok || len(parts) == 0 {
		return "", false
	}
	name := ""
	for _, part := range parts {
		if name = rawStringValue(part); name == "" {
			return "", false
		}
	}
	return strings.ToLower(name), true
}

func safeLatestEventID(fields map[string]json.RawMessage) bool {
	if !functionIs(fields["funcname"], "pg_catalog", "currval") {
		return false
	}
	args, ok := rawList(fields["args"])
	if !ok || len(args) != 1 {
		return false
	}
	call, ok := namedNode(args[0], "FuncCall")
	if !ok {
		return false
	}
	inner, ok := objectFields(call)
	if !ok || !functionIs(inner["funcname"], "pg_catalog", "pg_get_serial_sequence") {
		return false
	}
	args, ok = rawList(inner["args"])
	return ok && len(args) == 2 && stringConstant(args[0]) == "events" && stringConstant(args[1]) == "id"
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

// sequenceNameLiteral is a regclass literal naming one relation: an optional schema and a name,
// each a plain or a double-quoted identifier, holding nothing a sequence's name does not need. A
// literal of digits alone is an OID, and a backslash, a quote or any other character can spell
// events_id_seq under standard_conforming_strings off or name it some other way, so none of them
// is matched.
var sequenceNameLiteral = func() *regexp.Regexp {
	space := "[" + whiteSpace + "]*"
	identifier := `("[\w.$` + whiteSpace + `\x{80}-\x{10FFFF}]*"|[a-zA-Z_\x{80}-\x{10FFFF}][\w$\x{80}-\x{10FFFF}]*)`
	return regexp.MustCompile(`^` + space + `(?:` + identifier + space + `\.` + space + `)?` + identifier + space + `$`)
}()

// otherSequenceLiteral reports a call of Postgres's own nextval or setval, bare or as
// pg_catalog's, whose sequence is one plain string literal naming a sequence other than
// events_id_seq: such a call draws no event id. A sequence named any other way (a cast, an
// expression, a parameter, an OID) is not one the guard can read, and a function of that name in
// another schema can draw in its body, so neither is safe.
func otherSequenceLiteral(fields map[string]json.RawMessage, name string) bool {
	if !functionIs(fields["funcname"], name) && !functionIs(fields["funcname"], "pg_catalog", name) {
		return false
	}
	args, ok := rawList(fields["args"])
	if !ok || len(args) == 0 {
		return false
	}
	literal, ok := plainStringConstant(args[0])
	if !ok {
		return false
	}
	parts := sequenceNameLiteral.FindStringSubmatch(literal)
	if parts == nil {
		return false
	}
	sequence := parts[2]
	if strings.HasPrefix(sequence, `"`) {
		sequence = strings.Trim(sequence, `"`)
	} else {
		sequence = asciiLower(sequence)
	}
	return sequence != "events_id_seq"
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

func stringConstant(raw json.RawMessage) string {
	value, _ := plainStringConstant(raw)
	return value
}

// eventIDSequenceRelation reports a relation named events_id_seq, in any schema and either case.
func eventIDSequenceRelation(raw json.RawMessage) bool {
	fields, ok := relationFields(raw)
	return ok && strings.EqualFold(rawString(fields["relname"]), "events_id_seq")
}

func eventRelation(raw json.RawMessage) bool {
	fields, ok := relationFields(raw)
	if !ok || !strings.EqualFold(rawString(fields["relname"]), "events") {
		return false
	}
	schema := rawString(fields["schemaname"])
	return schema == "" || strings.EqualFold(schema, "public")
}

func relationFields(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if body, ok := namedNode(raw, "RangeVar"); ok {
		raw = body
	}
	return objectFields(raw)
}

func relationsContainEvent(raw json.RawMessage) bool {
	relations, ok := rawList(raw)
	if !ok {
		return false
	}
	for _, relation := range relations {
		if eventRelation(relation) {
			return true
		}
	}
	return false
}

func tableLikeUsesEvent(raw json.RawMessage) bool {
	elements, ok := rawList(raw)
	if !ok {
		return false
	}
	for _, element := range elements {
		body, ok := namedNode(element, "TableLikeClause")
		if !ok {
			continue
		}
		fields, ok := objectFields(body)
		if ok && eventRelation(fields["relation"]) {
			return true
		}
	}
	return false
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

// nodeKind answers the node name of a statement's tree, such as DefineStmt.
func nodeKind(raw json.RawMessage) string {
	fields, _ := objectFields(raw)
	for kind := range fields {
		return kind
	}
	return "statement"
}

func rawList(raw json.RawMessage) ([]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	var list []json.RawMessage
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &list) != nil {
		return nil, false
	}
	return list, true
}

// jsonNode is a JSON value read once. raw is the value's own text, a slice of the text read; an
// object holds its members, the last of each name as objectFields keeps it, and an array its items.
// A walk that takes each node's members from the tree reads the text once, where objectFields at
// each node of a walk reads the node's whole text again, once for each node above it.
type jsonNode struct {
	raw     json.RawMessage
	object  bool
	members []jsonMember
	items   []*jsonNode
}

type jsonMember struct {
	name  string
	value *jsonNode
}

// readJSONTree reads raw as objectFields and rawList read it: a text that is no JSON object or
// array is a node with no members and no items.
func readJSONTree(raw json.RawMessage) *jsonNode {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || (raw[0] != '{' && raw[0] != '[') || !json.Valid(raw) {
		return &jsonNode{raw: raw}
	}
	reader := jsonTreeReader{text: raw}
	return reader.value()
}

// jsonTreeReader reads text that json.Valid accepts.
type jsonTreeReader struct {
	text []byte
	at   int
}

func (r *jsonTreeReader) value() *jsonNode {
	r.space()
	start, node := r.at, &jsonNode{}
	switch r.text[r.at] {
	case '{':
		node.object = true
		for r.at++; r.space() != '}'; r.comma() {
			name := r.at
			r.skipString()
			key := memberName(r.text[name:r.at])
			r.space()
			r.at++
			node.members = append(node.members, jsonMember{key, r.value()})
		}
		r.at++
		node.members = lastOfEachName(node.members)
	case '[':
		for r.at++; r.space() != ']'; r.comma() {
			node.items = append(node.items, r.value())
		}
		r.at++
	case '"':
		r.skipString()
	default:
		for r.at < len(r.text) && !bytes.ContainsAny(r.text[r.at:r.at+1], " \t\r\n,]}") {
			r.at++
		}
	}
	node.raw = r.text[start:r.at]
	return node
}

// space skips JSON whitespace and answers the byte after it.
func (r *jsonTreeReader) space() byte {
	for ; r.at < len(r.text); r.at++ {
		switch r.text[r.at] {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return r.text[r.at]
	}
	return 0
}

func (r *jsonTreeReader) comma() {
	if r.space() == ',' {
		r.at++
	}
}

// skipString moves past the string that starts at r.at: past the first quote that an even run of
// backslashes, or none, precedes.
func (r *jsonTreeReader) skipString() {
	r.at++
	for {
		r.at += bytes.IndexByte(r.text[r.at:], '"')
		escapes := 0
		for r.text[r.at-1-escapes] == '\\' {
			escapes++
		}
		r.at++
		if escapes%2 == 0 {
			return
		}
	}
}

// memberName decodes a member's quoted name as json.Unmarshal does.
func memberName(quoted []byte) string {
	if bytes.IndexByte(quoted, '\\') < 0 && utf8.Valid(quoted) {
		return string(quoted[1 : len(quoted)-1])
	}
	var name string
	_ = json.Unmarshal(quoted, &name)
	return name
}

func lastOfEachName(members []jsonMember) []jsonMember {
	kept := members[:0]
	for index, member := range members {
		if !slices.ContainsFunc(members[index+1:], func(later jsonMember) bool { return later.name == member.name }) {
			kept = append(kept, member)
		}
	}
	return kept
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

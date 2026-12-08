package pgmigrate

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// errNotUTF8 is the error guarded answers for a text that is not valid UTF-8, wherever the bad
// byte is, a comment included: PostgreSQL refuses such a text, and the census refuses it too.
var errNotUTF8 = errors.New("the text is not valid UTF-8")

// errParserPanicked is the error guarded answers where a call of go-pgquery panics on a text.
var errParserPanicked = errors.New("the parser panicked")

// errUnreadTree is the error parseMigration answers where the parser gives a statement the census
// cannot read (statementsOf).
var errUnreadTree = errors.New("the parser gives a statement the census cannot read")

// trappedLine is the firstLine of the first text on which a call of go-pgquery panicked in this
// process, nil until one has. go-pgquery turns a wasm trap into a panic and puts the trapped
// instance back into its pool, where later parses on it answer wrong or trap again; so the census
// refuses every later text as a text that does not parse, which tableSizeExemption's doc comment
// states for a failure of the parser.
var trappedLine atomic.Pointer[string]

// parserTrappedError is the error guarded answers for every text once a call of go-pgquery has
// panicked in this process (trappedLine): first is the firstLine of the text that trapped.
type parserTrappedError struct{ first string }

func (e parserTrappedError) Error() string {
	return fmt.Sprintf("the parser trapped earlier in this process, on a text whose first line of SQL is %q", e.first)
}

// parseTree reads sql with Postgres's own parser into its typed parse tree, through go-pgquery's
// Parse under the rule guarded states.
func parseTree(sql string) (*pg_query.ParseResult, error) {
	return guarded(sql, pgquery.Parse)
}

// parsePlpgsql reads body, a DO block's body, with PL/pgSQL's own parser into the JSON tree
// ParsePlPgSqlToJSON gives of the function `create function pg_temp.census_do() returns void
// language plpgsql as '<body>'`, each quote of body doubled, under the rule guarded states, and
// decodes it with encoding/json. The tree's line numbers (lineno) count from the body's first
// line.
func parsePlpgsql(body string) (any, error) {
	text, err := guarded(body, func(body string) (string, error) {
		return pgquery.ParsePlPgSqlToJSON("create function pg_temp.census_do() returns void language plpgsql as '" + strings.ReplaceAll(body, "'", "''") + "'")
	})
	if err != nil {
		return nil, err
	}
	var tree any
	if err := json.Unmarshal([]byte(text), &tree); err != nil {
		return nil, err
	}
	return tree, nil
}

// keywordKind is the keyword category of ident, a word of SQL, by Postgres's own scanner
// (go-pgquery's Scan) under the rule guarded states: NO_KEYWORD where ident is no keyword, and an
// error where it does not scan as one token.
func keywordKind(ident string) (pg_query.KeywordKind, error) {
	scan, err := guarded(ident, pgquery.Scan)
	if err != nil {
		return 0, err
	}
	if tokens := scan.GetTokens(); len(tokens) == 1 && int(tokens[0].GetEnd()) == len(ident) {
		return tokens[0].GetKeywordKind(), nil
	}
	return 0, fmt.Errorf("%q does not scan as one token", ident)
}

// guarded calls a go-pgquery parser or deparser on text. Every package call outside the tests,
// including the code reader's function-body parser and deparser, goes through it. Once a call
// has panicked in this process, it answers every text a parserTrappedError, naming the firstLine
// of the text that trapped, and calls go-pgquery no more (trappedLine). Otherwise it first checks
// the whole text with utf8.ValidString and answers errNotUTF8 for a text that is not valid UTF-8,
// wherever the bad byte is, a comment included: without the check, Parse refuses a bad byte in a
// literal, a quoted name or a dollar-quoted body and reads one in a comment. It then calls parse
// and turns a panic into errParserPanicked. The first panic in the process keeps the text's
// firstLine, which the check has made valid UTF-8.
func guarded[T any](text string, parse func(string) (T, error)) (result T, err error) {
	var none T
	if first := trappedLine.Load(); first != nil {
		return none, parserTrappedError{first: *first}
	}
	if !utf8.ValidString(text) {
		return none, errNotUTF8
	}
	defer func() {
		if recover() != nil {
			line := firstLine(text)
			trappedLine.CompareAndSwap(nil, &line)
			result, err = none, errParserPanicked
		}
	}()
	return parse(text)
}

// firstLine is the first line of sql that is neither blank nor, once its leading white space is
// removed, a `--` comment, so that it names no marker line of a marked migration; or the first line
// of sql where every line is blank or a comment. It is cut to at most 80 bytes on a rune boundary.
func firstLine(sql string) string {
	chosen, _, _ := strings.Cut(sql, "\n")
	for rest := sql; ; {
		line, after, hasNL := strings.Cut(rest, "\n")
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			chosen = line
			break
		}
		if !hasNL {
			break
		}
		rest = after
	}
	if len(chosen) <= 80 {
		return chosen
	}
	end := 80
	for end > 0 && !utf8.RuneStart(chosen[end]) {
		end--
	}
	return chosen[:end]
}

// statement is one statement of a migration: the type of its parse node, the node's typed parse
// tree, and the statement's own text, where the parser places it in the migration. node is the
// name of the member's message descriptor, which is libpg_query's JSON key ("InsertStmt"), so a
// refusal that prints a node name prints libpg_query's name for it. names and namesOK are
// treeNamesOf's answer for tree, which parseMigration reads once, for Census's read-ahead and for
// takesLaterExemptions.
type statement struct {
	node    string
	tree    *pg_query.Node
	text    string
	names   treeNames
	namesOK bool
}

// statementsOf reads the statements of a parsed tree, ok false where it gives a tree the census
// cannot read. A statement's text is the bytes the parser gives it: from StmtLocation for StmtLen
// bytes, where StmtLen 0 means to the end of the text; the comments and the space before the
// statement are among them, and its semicolon is not. ok is false for a top-level node that nodeOf
// does not read, and for a location below 0, above its end, or an end above len(sql). A text that
// holds no statement answers a non-nil slice of length 0 and true, so census.go tells it from a
// text that does not parse.
func statementsOf(sql string, tree *pg_query.ParseResult) ([]statement, bool) {
	statements := make([]statement, len(tree.GetStmts()))
	for i, s := range tree.GetStmts() {
		node, _, ok := nodeOf(s.GetStmt())
		location := int(s.GetStmtLocation())
		end := len(sql)
		if s.GetStmtLen() > 0 {
			end = location + int(s.GetStmtLen())
		}
		if !ok || location < 0 || location > end || end > len(sql) {
			return nil, false
		}
		statements[i] = statement{node: node, tree: s.GetStmt(), text: sql[location:end]}
	}
	return statements, true
}

// statementsOfText reads sql with Postgres's own parser into its statements, with no treeNames:
// the error is parseTree's, or errUnreadTree where statementsOf refuses the tree.
func statementsOfText(sql string) ([]statement, error) {
	tree, err := parseTree(sql)
	if err != nil {
		return nil, err
	}
	statements, ok := statementsOf(sql, tree)
	if !ok {
		return nil, errUnreadTree
	}
	return statements, nil
}

// oneStatement is the parse node of the one statement sql holds: statementsOfText's error, or
// errUnreadTree where sql holds another number of statements.
func oneStatement(sql string) (*pg_query.Node, error) {
	statements, err := statementsOfText(sql)
	if err == nil && len(statements) != 1 {
		err = errUnreadTree
	}
	if err != nil {
		return nil, err
	}
	return statements[0].tree, nil
}

// parseMigration reads sql, a migration's text, with Postgres's own parser into its statements, or
// the error that says why it cannot: the parser refuses the text or fails itself (parseTree's
// error), or it gives a tree the census cannot read (errUnreadTree). It reads each statement's
// treeNames here, once, for the census; concurrentIndex reads no name, so it calls statementsOf
// and walks no tree.
func parseMigration(sql string) ([]statement, error) {
	statements, err := statementsOfText(sql)
	if err != nil {
		return nil, err
	}
	for i := range statements {
		statements[i].names, statements[i].namesOK = treeNamesOf(statements[i].tree)
	}
	return statements, nil
}

// parsed is what a parser answered for one text.
type parsed[T any] struct {
	result T
	err    error
}

// reparsed is what parsing a text again answers, given p, what parsing it answered before:
// the same, as the parsers answer one text alike, but once a call of go-pgquery has panicked in
// this process, guarded's parserTrappedError (trappedLine), as for every text.
func reparsed[T any](p parsed[T]) (T, error) {
	if first := trappedLine.Load(); first != nil {
		var none T
		return none, parserTrappedError{first: *first}
	}
	return p.result, p.err
}

// parseMemo holds, for one census (codeReader.memo), what the parsers answered for each DO
// block's body (bodies) and for each SQL text of a DO block's body or of the SQL an EXECUTE runs
// that the reader parsed (statements), by text, so the reader and the code follower parse each
// once. Neither changes a tree it reads, but the follower marks the literals of a tree it walks
// (codeFollower.typed): it takes the reader's statements of a text once (take), so it never walks
// one tree nested inside itself. A nil parseMemo, a reader's with no code reader, parses each
// text it is given.
type parseMemo struct {
	bodies     map[string]parsed[any]
	statements map[string]parsed[[]statement]
	generated  map[string]parsed[*pg_query.ParseResult]
}

func newParseMemo() *parseMemo {
	return &parseMemo{bodies: map[string]parsed[any]{}, statements: map[string]parsed[[]statement]{}, generated: map[string]parsed[*pg_query.ParseResult]{}}
}

// plpgsql is parsePlpgsql(body), parsed once.
func (m *parseMemo) plpgsql(body string) (any, error) {
	if m == nil {
		return parsePlpgsql(body)
	}
	if p, ok := m.bodies[body]; ok {
		return reparsed(p)
	}
	tree, err := parsePlpgsql(body)
	m.bodies[body] = parsed[any]{tree, err}
	return tree, err
}

// read is statementsOfText(sql) for the reader, parsed once and kept for the follower (take).
func (m *parseMemo) read(sql string) ([]statement, error) {
	if m == nil {
		return statementsOfText(sql)
	}
	if p, ok := m.statements[sql]; ok {
		return reparsed(p)
	}
	statements, err := statementsOfText(sql)
	m.statements[sql] = parsed[[]statement]{statements, err}
	return statements, err
}

// take is statementsOfText(sql) for the follower: the statements the reader parsed, which no
// later take answers, or else the follower's own parse, which the memo does not keep.
func (m *parseMemo) take(sql string) ([]statement, error) {
	if p, ok := m.statements[sql]; ok {
		delete(m.statements, sql)
		return reparsed(p)
	}
	return statementsOfText(sql)
}

// generatedTree is parseTree(sql) for generatedSQL's constant-expression reader. It only reads
// this tree, never passing it to the follower, so every use can share it.
func (m *parseMemo) generatedTree(sql string) (*pg_query.ParseResult, error) {
	if m == nil {
		return parseTree(sql)
	}
	if p, ok := m.generated[sql]; ok {
		return reparsed(p)
	}
	tree, err := parseTree(sql)
	m.generated[sql] = parsed[*pg_query.ParseResult]{tree, err}
	return tree, err
}

// nodeOf reads a node of the parse tree: the member's message descriptor name, which libpg_query's
// JSON writes as the one key of an object ("A_Const"), and the member's message. ok is false for a
// nil node and for a Node with no member: a NULL list element, or a member that these generated
// types do not declare, which lands in the Node's unknown bytes. A Node with no member is a node
// that cannot be read.
func nodeOf(n *pg_query.Node) (kind string, m protoreflect.Message, ok bool) {
	if n == nil {
		return "", nil, false
	}
	rm := n.ProtoReflect()
	fd := rm.WhichOneof(rm.Descriptor().Oneofs().ByName("node"))
	if fd == nil {
		return "", nil, false
	}
	inner := rm.Get(fd).Message()
	return string(inner.Descriptor().Name()), inner, true
}

// fieldList is one allow-list, for one use: the node kind it reads, by its message descriptor
// name, and the fields it admits, by FieldDescriptor.JSONName(). It reads a node's fields, admits
// false where the node is of another kind or sets a field outside the list, so that a field a
// later libpg_query adds to the grammar is refused until someone reads it.
type fieldList struct {
	use    string
	kind   string
	fields []string
}

// admits says whether m, a parse node, sets only fields of the list. It is false for a nil or
// invalid message, for a message whose descriptor name is not the list's kind, for a message that
// sets a field whose JSONName() is not in the list, and for a message that carries unknown bytes:
// a field a later libpg_query writes that these generated types do not declare lands there, and
// ProtoReflect().Has, which reads only the fields the descriptor declares, never sees it.
func (l *fieldList) admits(m protoreflect.Message) bool {
	if m == nil || !m.IsValid() {
		return false
	}
	if string(m.Descriptor().Name()) != l.kind {
		return false
	}
	if len(m.GetUnknown()) > 0 {
		return false
	}
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		if fd := fields.Get(i); m.Has(fd) && !slices.Contains(l.fields, fd.JSONName()) {
			return false
		}
	}
	return true
}

// The census's field allow-lists: one for each use, their words named by
// FieldDescriptor.JSONName(), libpg_query's JSON keys. A node a caller passes its own list, so a
// field is refused on one use and admitted on another.
var (
	addedColumnFields     = &fieldList{use: "added column", kind: "ColumnDef", fields: []string{"colname", "typeName", "is_local", "location", "constraints", "collClause", "compression", "storage_name"}}
	defaultCallFields     = &fieldList{use: "default call", kind: "FuncCall", fields: []string{"funcname", "funcformat", "location"}}
	constantFields        = &fieldList{use: "constant", kind: "A_Const", fields: []string{"ival", "fval", "sval", "bsval", "boolval", "isnull", "location"}}
	typeNameFields        = &fieldList{use: "type name", kind: "TypeName", fields: []string{"names", "typemod", "typmods", "arrayBounds", "location"}}
	writtenTableFields    = &fieldList{use: "written table", kind: "RangeVar", fields: []string{"catalogname", "schemaname", "relname", "inh", "relpersistence", "alias", "location"}}
	tableAliasFields      = &fieldList{use: "table alias", kind: "Alias", fields: []string{"aliasname"}}
	insertFields          = &fieldList{use: "insert", kind: "InsertStmt", fields: []string{"relation", "cols", "selectStmt", "onConflictClause", "override", "returningList", "withClause"}}
	insertColumnFields    = &fieldList{use: "insert column", kind: "ResTarget", fields: []string{"name", "location"}}
	onConflictFields      = &fieldList{use: "on conflict", kind: "OnConflictClause", fields: []string{"action", "infer", "location"}}
	conflictTargetFields  = &fieldList{use: "conflict target", kind: "InferClause", fields: []string{"indexElems", "whereClause", "conname", "location"}}
	valuesQueryFields     = &fieldList{use: "VALUES query", kind: "SelectStmt", fields: []string{"valuesLists", "limitOption", "op"}}
	listItemsFields       = &fieldList{use: "list items", kind: "List", fields: []string{"items"}}
	updateFields          = &fieldList{use: "update", kind: "UpdateStmt", fields: []string{"relation", "targetList", "whereClause", "fromClause", "returningList", "withClause"}}
	setColumnFields       = &fieldList{use: "set column", kind: "ResTarget", fields: []string{"name", "val", "location"}}
	keyConjunctionFields  = &fieldList{use: "key conjunction", kind: "BoolExpr", fields: []string{"boolop", "args", "location"}}
	keyComparisonFields   = &fieldList{use: "key comparison", kind: "A_Expr", fields: []string{"kind", "name", "lexpr", "rexpr", "location"}}
	keyRowFields          = &fieldList{use: "key row", kind: "RowExpr", fields: []string{"args", "row_format", "location"}}
	columnReferenceFields = &fieldList{use: "column reference", kind: "ColumnRef", fields: []string{"fields", "location"}}
	keyCastFields         = &fieldList{use: "key cast", kind: "TypeCast", fields: []string{"arg", "typeName", "location"}}
)

// fieldLists holds each allow-list once, in the table's order, so a test can hold the reader's
// registry to exactly these lists by their use.
var fieldLists = []*fieldList{
	addedColumnFields, defaultCallFields, constantFields, typeNameFields, writtenTableFields,
	tableAliasFields, insertFields, insertColumnFields, onConflictFields, conflictTargetFields,
	valuesQueryFields, listItemsFields, updateFields, setColumnFields, keyConjunctionFields,
	keyComparisonFields, keyRowFields, columnReferenceFields, keyCastFields,
}

// names is a qualified name in the parse tree, as a list of String parts gives it: each part's
// sval, folded or unquoted as the parser reads it, and "" for a part that is not a String (an
// A_Star in a ColumnRef), so a name keeps its length. Its Sanitize quotes each part.
func names(parts []*pg_query.Node) pgx.Identifier {
	out := make(pgx.Identifier, len(parts))
	for i, part := range parts {
		out[i] = part.GetString_().GetSval()
	}
	return out
}

// rangeVar is the name a RangeVar node gives a relation, each part as the parser gives it, folded
// or unquoted.
type rangeVar struct {
	Catalogname string
	Schemaname  string
	Relname     string
}

// sanitized is the name with every part quoted, as Catalog read 4 takes it and as the words of
// takesLaterExemptions give it.
func (r rangeVar) sanitized() string {
	var name pgx.Identifier
	for _, part := range [...]string{r.Catalogname, r.Schemaname, r.Relname} {
		if part != "" {
			name = append(name, part)
		}
	}
	return name.Sanitize()
}

// rangeVarOf reads a RangeVar node's three name parts, the zero rangeVar for nil. Equality stays
// the equality of the three strings (catalogOnlyIndex's slices.Contains), never of the messages,
// which also hold a location.
func rangeVarOf(r *pg_query.RangeVar) rangeVar {
	return rangeVar{Catalogname: r.GetCatalogname(), Schemaname: r.GetSchemaname(), Relname: r.GetRelname()}
}

// walk visits m, and then each message under it: each set field of message kind, each element of a
// list of messages, and so the member of each Node, which pg_query writes as a Node whose one set
// oneof arm holds the member's message. A Node with no member has nothing under it, and its
// siblings are still walked.
func walk(m protoreflect.Message, visit func(protoreflect.Message)) {
	if m == nil || !m.IsValid() {
		return
	}
	visit(m)
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.Kind() != protoreflect.MessageKind:
		case fd.IsList():
			list := v.List()
			for i := range list.Len() {
				walk(list.Get(i).Message(), visit)
			}
		default:
			walk(v.Message(), visit)
		}
		return true
	})
}

// treeNames are what takesLaterExemptions reads of a statement's whole parse tree, for itself
// and for keepsReadsOn: each relation name it gives, once, and whether it calls set_config.
type treeNames struct {
	relations []rangeVar
	setConfig bool
}

// treeNamesOf reads the treeNames of a statement's parse node, ok false where the node cannot be
// read. ok is also false where n itself or any message walk meets carries unknown bytes, as the
// allow-list refuses such a node (fieldList.admits): a relation or a function name in a field these
// generated types do not declare lands in unknown bytes, which walk cannot range over. walk meets
// the fields of a node in an order the reflection does not fix, so treeNamesOf sorts the relation
// names: the refusal then names the same relation of a statement on every census
// (takesLaterExemptions). Each RangeVar met by walk is a relation, added once by its three strings.
// The last part of the Funcname of each FuncCall, CreateFunctionStmt, CreateTrigStmt or
// CreateEventTrigStmt met at any depth, folded with strings.ToLower, sets setConfig where it is
// set_config: a FuncCall holds a call wherever it stands, and a CREATE FUNCTION, a CREATE TRIGGER
// or a CREATE EVENT TRIGGER holds one for the function it names, which only refuses more.
func treeNamesOf(n *pg_query.Node) (treeNames, bool) {
	_, m, ok := nodeOf(n)
	if !ok || len(n.ProtoReflect().GetUnknown()) > 0 {
		return treeNames{}, false
	}
	var found treeNames
	unknown := false
	walk(m, func(msg protoreflect.Message) {
		if len(msg.GetUnknown()) > 0 {
			unknown = true
		}
		switch node := msg.Interface().(type) {
		case *pg_query.RangeVar:
			relation := rangeVarOf(node)
			if !slices.Contains(found.relations, relation) {
				found.relations = append(found.relations, relation)
			}
		case *pg_query.FuncCall:
			found.setConfig = found.setConfig || callsSetConfig(node.GetFuncname())
		case *pg_query.CreateFunctionStmt:
			found.setConfig = found.setConfig || callsSetConfig(node.GetFuncname())
		case *pg_query.CreateTrigStmt:
			found.setConfig = found.setConfig || callsSetConfig(node.GetFuncname())
		case *pg_query.CreateEventTrigStmt:
			found.setConfig = found.setConfig || callsSetConfig(node.GetFuncname())
		}
	})
	if unknown {
		return treeNames{}, false
	}
	slices.SortFunc(found.relations, func(a, b rangeVar) int {
		return cmp.Or(strings.Compare(a.Catalogname, b.Catalogname), strings.Compare(a.Schemaname, b.Schemaname), strings.Compare(a.Relname, b.Relname))
	})
	return found, true
}

// callsSetConfig says whether the last part of a function name, folded with strings.ToLower, is
// set_config, "" for a part that is not a String reading as no call of it.
func callsSetConfig(funcname []*pg_query.Node) bool {
	if len(funcname) == 0 {
		return false
	}
	last := funcname[len(funcname)-1].GetString_().GetSval()
	return strings.ToLower(last) == "set_config"
}

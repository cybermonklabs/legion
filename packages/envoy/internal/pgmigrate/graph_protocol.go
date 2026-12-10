package pgmigrate

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// The graph transaction protocol's SQL surface, as Dispatch's migrations
// 20261210183000_graph_transaction_protocol and 20261210183001_graph_transaction_arrivals create it
// and as the census reads it. A graph-writing migration above them opens a graph transaction with
// graph_tx_open, may lock the nodes of a document it opened exclusively with graph_tx_lock_nodes,
// appends tuples only with graph_tx_append_tuples, and ends with graph_tx_seal and then the firing
// of the deferred close trigger graph_transactions_close, each a direct top-level call with
// literal arguments, the one form whose rows the census can bound (protocolCall.rows).
const (
	graphTxOpen          = "graph_tx_open"
	graphTxLockNodes     = "graph_tx_lock_nodes"
	graphTxAppendTuples  = "graph_tx_append_tuples"
	graphTxSeal          = "graph_tx_seal"
	graphTxClose         = "graph_tx_close"
	graphTxMigrationFile = "graph_tx_migration_file"
	graphCloseConstraint = "graph_transactions_close"
	// migrationFileSetting is the transaction-local setting a graph-writing migration's first
	// statement sets to its own file name, and that graph_tx_open reads, through
	// graph_tx_migration_file alone, to admit the writer kind migration. This is its one spelling in
	// Go outside the open's refusal test and the fixture migrations (dispatch store's
	// TestNoGoSourceNamesTheMigrationFile): the census reads the name to tell the marker statement
	// (migrationFileMarker) and to refuse every other write or read of it (GraphMigrationRefusals),
	// and no Go code sets or reads the setting.
	migrationFileSetting = "dispatch.migration_file"
)

// tableWrite is one table a protocol statement writes, with what it does to the table's rows.
type tableWrite struct {
	table  string
	writes rowWrite
}

// The tables each protocol statement writes (Item 8 of the protocol's table): graph_tx_open the
// identity row, the declared node heads and, for a non-empty documents array, the document gates;
// graph_tx_lock_nodes node heads; graph_tx_append_tuples graph_tuples, with graph_tuples' own
// triggers; and the firing of a migration's sealed close the position, the tuple associations,
// the relation and value heads and the node heads. A migration's open and close take ROW
// EXCLUSIVE on each before their effect tests, so a write that matches no row locks them too, and
// the lock audit holds this reading to those locks. None of these tables has a foreign key.
var (
	openWrites   = []tableWrite{{"graph_transactions", insertsRows}, {"graph_node_heads", insertsRows | updatesRows}}
	gateWrite    = tableWrite{"graph_document_gates", insertsRows}
	lockWrites   = []tableWrite{{"graph_node_heads", insertsRows | updatesRows}}
	appendWrites = []tableWrite{{"graph_tuples", insertsRows}}
	closeWrites  = []tableWrite{
		{"graph_commit_positions", insertsRows},
		{"graph_tuple_transactions", insertsRows},
		{"graph_relation_heads", insertsRows | updatesRows},
		{"graph_value_heads", insertsRows | updatesRows},
		{"graph_node_heads", insertsRows | updatesRows},
	}
)

// protocolCallPattern finds, in a migration's code (readMigration), the name of a protocol
// function that writes rows followed by its argument list. Group 1 is set where the name follows
// function, routine or procedure (create function, drop function, comment on function, grant …
// on function): such a match names the function and calls nothing, so it is no touch. Group 2 is
// the function's name.
var protocolCallPattern = regexp.MustCompile(`(?is)(\b(?:function|routine|procedure)\s+(?:if\s+exists\s+)?)?(?:"?public"?\s*\.\s*)?"?\b(graph_tx_open|graph_tx_lock_nodes|graph_tx_append_tuples)\b"?\s*\(`)

// closeFiringPattern finds the statement that fires a migration's sealed close: set constraints
// graph_transactions_close immediate.
var closeFiringPattern = regexp.MustCompile(`(?is)\bset\s+constraints\s+(?:"?public"?\s*\.\s*)?"?graph_transactions_close"?\s+immediate\b`)

// protocolTouches names, as touches, the tables each protocol call and each close firing in code
// writes (protocolCallPattern, closeFiringPattern), each at the call's offset, so that a call in a
// DO block's body reads as conditional as any statement there does (CensusTables). They are named
// touches, not tables reached through a foreign key (TouchedTable.Through), so the size limit and
// the bounded-write rule apply to each.
func protocolTouches(code string) []touch {
	var out []touch
	for _, match := range protocolCallPattern.FindAllStringSubmatchIndex(code, -1) {
		if match[2] >= 0 {
			continue
		}
		var writes []tableWrite
		switch strings.ToLower(code[match[4]:match[5]]) {
		case graphTxOpen:
			writes = append(slices.Clone(openWrites), gateWrite)
		case graphTxLockNodes:
			writes = lockWrites
		case graphTxAppendTuples:
			writes = appendWrites
		}
		for _, write := range writes {
			out = append(out, touch{name: write.table, writes: write.writes, offset: match[0]})
		}
	}
	for _, match := range closeFiringPattern.FindAllStringIndex(code, -1) {
		for _, write := range closeWrites {
			out = append(out, touch{name: write.table, writes: write.writes, offset: match[0]})
		}
	}
	return out
}

// touches adds protocol calls to the ordinary textual reading, then uses the original parse
// tree to omit gates for a document-free open. An admitted graph migration has exactly one
// direct open. Unreadable or indirect forms keep the conservative named touches and get no
// bounded-write admission. No literal spelling is preserved in readMigration's code.
func (m migrationText) touches() []touch {
	matches := matchedTouches(m.code)
	openOffset, opens := 0, 0
	for _, call := range protocolCallPattern.FindAllStringSubmatchIndex(m.code, -1) {
		if call[2] < 0 && strings.EqualFold(m.code[call[4]:call[5]], graphTxOpen) {
			openOffset, opens = call[0], opens+1
		}
	}
	if opens != 1 {
		return matches
	}
	statements, parsed := parseStatements(m.sql)
	if !parsed {
		return matches
	}
	for _, statement := range statements {
		call, direct := protocolCallOf(statement)
		if !direct || call.function != graphTxOpen || len(call.args) != 5 {
			continue
		}
		documents, literal := arrayLiteral(call.args[1], "text")
		if literal && len(documents) == 0 {
			return slices.DeleteFunc(matches, func(t touch) bool { return t.name == "graph_document_gates" && t.offset == openOffset })
		}
	}
	return matches
}

// selectedCall reads s as a select of one function call and nothing else: select <name>(<args>),
// with no FROM, WHERE, alias, second target or set operation, and the call with no ORDER BY,
// FILTER, OVER, DISTINCT, star or VARIADIC. schema is the name's schema, "" where it gives none;
// each part is as the parser gives it, folded or unquoted.
func selectedCall(s statement) (schema, name string, args []*pg_query.Node, ok bool) {
	if s.node != "SelectStmt" {
		return "", "", nil, false
	}
	selected := s.tree.GetSelectStmt()
	if !protocolSelectFields.admits(selected.ProtoReflect()) || len(selected.GetTargetList()) != 1 ||
		selected.GetLimitOption() != pg_query.LimitOption_LIMIT_OPTION_DEFAULT || selected.GetOp() != pg_query.SetOperation_SETOP_NONE {
		return "", "", nil, false
	}
	target := selected.GetTargetList()[0].GetResTarget()
	if !protocolTargetFields.admits(target.ProtoReflect()) {
		return "", "", nil, false
	}
	call := target.GetVal().GetFuncCall()
	if !protocolCallFields.admits(call.ProtoReflect()) || call.GetFuncformat() != pg_query.CoercionForm_COERCE_EXPLICIT_CALL {
		return "", "", nil, false
	}
	parts := names(call.GetFuncname())
	switch len(parts) {
	case 1:
		return "", parts[0], call.GetArgs(), true
	case 2:
		return parts[0], parts[1], call.GetArgs(), true
	}
	return "", "", nil, false
}

// protocolCall is a direct call of a protocol function (protocolCallOf): its name and its
// arguments' parse nodes.
type protocolCall struct {
	function string
	args     []*pg_query.Node
}

// protocolCallOf reads s as a direct call of graph_tx_open, graph_tx_lock_nodes,
// graph_tx_append_tuples or graph_tx_seal, unqualified or in schema public (selectedCall).
func protocolCallOf(s statement) (protocolCall, bool) {
	schema, name, args, ok := selectedCall(s)
	if !ok || (schema != "" && schema != "public") {
		return protocolCall{}, false
	}
	switch name {
	case graphTxOpen, graphTxLockNodes, graphTxAppendTuples, graphTxSeal:
		return protocolCall{function: name, args: args}, true
	}
	return protocolCall{}, false
}

// protocolArgs are a protocol call's literal arguments (protocolCall.read): graph_tx_open's
// writer, documents, modes, node kinds and node ids; graph_tx_lock_nodes' node kinds and node ids;
// graph_tx_append_tuples' from kinds, from ids, kinds, to kinds, to ids and asserted flags.
type protocolArgs struct {
	writer                                    map[string]any
	documents, modes, nodeKinds, nodeIDs      []string
	fromKinds, fromIDs, kinds, toKinds, toIDs []string
	asserted                                  []bool
}

// read reads c's arguments as literals (writerLiteral, arrayLiteral) of one length per call:
// graph_tx_open's documents with its modes and its node kinds with its node ids, which may be
// empty; graph_tx_lock_nodes' two arrays, of at least one node; graph_tx_append_tuples' six, of at
// least one row. why is "" where it reads them, and otherwise says why not, in words that follow
// the call's name. Any other form is unbounded: its rows depend on what it computes.
func (c protocolCall) read() (protocolArgs, string) {
	var a protocolArgs
	texts := func(first int, into ...*[]string) string {
		for i, target := range into {
			values, ok := arrayLiteral(c.args[first+i], "text")
			if !ok {
				return fmt.Sprintf("gives argument %d otherwise than as a literal text[] with no null element ('{…}'::text[])", first+i+1)
			}
			*target = values
		}
		return ""
	}
	switch c.function {
	case graphTxOpen:
		if len(c.args) != 5 {
			return a, "takes five arguments"
		}
		writer, ok := writerLiteral(c.args[0])
		if !ok {
			return a, "gives its writer otherwise than as a JSON object literal"
		}
		a.writer = writer
		if why := texts(1, &a.documents, &a.modes, &a.nodeKinds, &a.nodeIDs); why != "" {
			return a, why
		}
		if len(a.documents) != len(a.modes) {
			return a, fmt.Sprintf("gives %d documents and %d modes, which must be of one length", len(a.documents), len(a.modes))
		}
		if len(a.nodeKinds) != len(a.nodeIDs) {
			return a, fmt.Sprintf("gives %d node kinds and %d node ids, which must be of one length", len(a.nodeKinds), len(a.nodeIDs))
		}
	case graphTxLockNodes:
		if len(c.args) != 2 {
			return a, "takes two arguments"
		}
		if why := texts(0, &a.nodeKinds, &a.nodeIDs); why != "" {
			return a, why
		}
		if len(a.nodeKinds) != len(a.nodeIDs) {
			return a, fmt.Sprintf("gives %d node kinds and %d node ids, which must be of one length", len(a.nodeKinds), len(a.nodeIDs))
		}
		if len(a.nodeKinds) == 0 {
			return a, "locks no node"
		}
	case graphTxAppendTuples:
		if len(c.args) != 6 {
			return a, "takes six arguments"
		}
		if why := texts(0, &a.fromKinds, &a.fromIDs, &a.kinds, &a.toKinds, &a.toIDs); why != "" {
			return a, why
		}
		flags, ok := arrayLiteral(c.args[5], "bool")
		if !ok {
			return a, "gives argument 6 otherwise than as a literal boolean[] with no null element ('{…}'::boolean[])"
		}
		for _, flag := range flags {
			value, ok := booleanInput(flag)
			if !ok {
				return a, fmt.Sprintf("gives the asserted flag %q, which is no boolean", flag)
			}
			a.asserted = append(a.asserted, value)
		}
		n := len(a.fromKinds)
		if len(a.fromIDs) != n || len(a.kinds) != n || len(a.toKinds) != n || len(a.toIDs) != n || len(a.asserted) != n {
			return a, "gives arrays of unequal lengths, which must be of one length"
		}
		if n == 0 {
			return a, "appends no row"
		}
	case graphTxSeal:
		if len(c.args) != 0 {
			return a, "takes no argument"
		}
	}
	return a, ""
}

// rows is what c, whose arguments read as a, writes at most, by table (Item 8's table):
// graph_tx_open exactly one graph_transactions row, at most len(documents) gates, none where that
// is empty, and at most len(node ids) heads; graph_tx_lock_nodes at most len(node ids) heads;
// graph_tx_append_tuples exactly len(from kinds) tuples; graph_tx_seal nothing.
func (c protocolCall) rows(a protocolArgs) map[string]int {
	switch c.function {
	case graphTxOpen:
		rows := map[string]int{"graph_transactions": 1, "graph_node_heads": len(a.nodeIDs)}
		if len(a.documents) > 0 {
			rows["graph_document_gates"] = len(a.documents)
		}
		return rows
	case graphTxLockNodes:
		return map[string]int{"graph_node_heads": len(a.nodeIDs)}
	case graphTxAppendTuples:
		return map[string]int{"graph_tuples": len(a.fromKinds)}
	}
	return nil
}

// closeRows is what the firing of a migration's sealed close writes at most, by table (Item 8's
// table), read from the protocol calls among statements, the migration's: one position, N tuple
// associations, at most N relation and N value heads, and at most N + n + m node heads, where N
// is the migration's appended tuples, n its declared nodes and m its lazily locked ones. why is ""
// where every statement that calls the protocol is a direct call whose arguments read
// (protocolCall.read), and otherwise names the first that is not, in words that follow "and":
// the census cannot count what the close reads of a call it cannot read.
func closeRows(statements []statement) (map[string]int, string) {
	appended, declared, locked := 0, 0, 0
	for i, s := range statements {
		if closeFiring(s) {
			continue
		}
		call, direct := protocolCallOf(s)
		if !direct {
			if len(protocolTouches(readMigration(s.text).code)) > 0 {
				return nil, fmt.Sprintf("statement %d of the migration calls the graph transaction protocol other than as one direct call, so the census cannot count the rows its close writes", i+1)
			}
			continue
		}
		args, why := call.read()
		if why != "" {
			return nil, fmt.Sprintf("statement %d of the migration, its call of %s, %s, so the census cannot count the rows its close writes", i+1, call.function, why)
		}
		switch call.function {
		case graphTxOpen:
			declared += len(args.nodeIDs)
		case graphTxLockNodes:
			locked += len(args.nodeIDs)
		case graphTxAppendTuples:
			appended += len(args.fromKinds)
		}
	}
	return map[string]int{
		"graph_commit_positions":   1,
		"graph_tuple_transactions": appended,
		"graph_relation_heads":     appended,
		"graph_value_heads":        appended,
		"graph_node_heads":         appended + declared + locked,
	}, ""
}

// boundedProtocolCall says why s, a select that calls the graph transaction protocol
// (protocolTouches), is no bounded write of table, in words that follow "and", or "" where it is
// one (boundedWrites): a direct call (protocolCallOf) whose arguments are literals of one length
// (protocolCall.read) and that writes at most BoundedWriteRows rows of table (protocolCall.rows).
// Such a call writes only the rows its literal arguments name, each found by its table's primary
// key, so what it costs grows with its arguments and not with the table.
func boundedProtocolCall(s statement, table string) string {
	call, ok := protocolCallOf(s)
	if !ok {
		return "a select that calls the graph transaction protocol other than as one direct call with literal arguments is not one"
	}
	args, why := call.read()
	if why != "" {
		return "a call of " + call.function + " that " + why + " is not one"
	}
	if rows := call.rows(args)[table]; rows > BoundedWriteRows {
		return fmt.Sprintf("a call of %s that writes %s rows of %s, above the %s a bounded write may hold, is not one",
			call.function, Thousands(int64(rows)), table, Thousands(BoundedWriteRows))
	}
	return ""
}

// boundedCloseFiring says why s, a set constraints that fires the close (protocolTouches), is no
// bounded write of table, in words that follow "and", or "" where it is one (boundedWrites): the
// firing of graph_transactions_close alone (closeFiring), in a migration whose every protocol call
// reads (closeRows), writing at most BoundedWriteRows rows of table. The close a migration fires is
// in noted discovery: it reads only the tuples its graph_tx_append_tuples calls noted, by seq, and
// the held nodes, by primary key (the close's reviewedTriggers entry).
func (w *writeReading) boundedCloseFiring(s statement, table string) string {
	if !closeFiring(s) {
		return "a set constraints that makes more than graph_transactions_close immediate is not one"
	}
	rows, why := closeRows(w.statements)
	if why != "" {
		return why
	}
	if rows[table] > BoundedWriteRows {
		return fmt.Sprintf("the firing of a close that writes %s rows of %s, above the %s a bounded write may hold, is not one",
			Thousands(int64(rows[table])), table, Thousands(BoundedWriteRows))
	}
	return ""
}

// closeFiring says whether s is set constraints graph_transactions_close immediate: the one
// constraint, unqualified or in public, made immediate. After the migration's graph_tx_seal it
// fires the sealed close, so the close runs inside the migration and its locks are the
// migration's.
func closeFiring(s statement) bool {
	if s.node != "ConstraintsSetStmt" {
		return false
	}
	set := s.tree.GetConstraintsSetStmt()
	if !closeFiringFields.admits(set.ProtoReflect()) || len(set.GetConstraints()) != 1 {
		return false
	}
	constraint := set.GetConstraints()[0].GetRangeVar()
	if !writtenTableFields.admits(constraint.ProtoReflect()) || constraint.GetCatalogname() != "" || constraint.GetAlias() != nil {
		return false
	}
	schema := constraint.GetSchemaname()
	return constraint.GetRelname() == graphCloseConstraint && (schema == "" || schema == "public")
}

// migrationFileMarker says whether s is exactly the marker statement of the migration file named
// file: select set_config('dispatch.migration_file', '<file>', true), the call unqualified or in
// pg_catalog, with three constants and nothing else. A setting name is compared lowercased, as
// PostgreSQL compares setting names; the parser has already joined adjacent string constants and
// decoded their escapes.
func migrationFileMarker(s statement, file string) bool {
	setting, value, local, ok := setConfigConstants(s)
	return ok && setting == migrationFileSetting && value == file && local
}

// setConfigConstants reads s as select set_config(<string>, <string>, <boolean>), the call
// unqualified or in pg_catalog and each argument one constant: the setting's name, lowercased,
// its value and whether it is local. ok is false for any other statement.
func setConfigConstants(s statement) (setting, value string, local, ok bool) {
	schema, name, args, selected := selectedCall(s)
	if !selected || (schema != "" && schema != "pg_catalog") || strings.ToLower(name) != "set_config" || len(args) != 3 {
		return "", "", false, false
	}
	setting, settingOK := bareString(args[0])
	value, valueOK := bareString(args[1])
	local, localOK := booleanConstant(args[2])
	return strings.ToLower(setting), value, local, settingOK && valueOK && localOK
}

// booleanConstant reads value as the constant true or false, ok false for anything else.
func booleanConstant(value *pg_query.Node) (bool, bool) {
	c := value.GetAConst()
	if _, ok := aConst(c); !ok || c.GetBoolval() == nil {
		return false, false
	}
	return c.GetBoolval().GetBoolval(), true
}

// writerLiteral reads node as graph_tx_open's writer literal: one string constant, bare or cast to
// jsonb, holding one JSON object. ok is false for any other form.
func writerLiteral(node *pg_query.Node) (map[string]any, bool) {
	text, ok := bareString(node)
	if !ok {
		cast := node.GetTypeCast()
		if !keyCastFields.admits(cast.ProtoReflect()) || !typeNamed(cast.GetTypeName(), "jsonb", false) {
			return nil, false
		}
		if text, ok = bareString(cast.GetArg()); !ok {
			return nil, false
		}
	}
	var writer map[string]any
	if err := json.Unmarshal([]byte(text), &writer); err != nil || writer == nil {
		return nil, false
	}
	return writer, true
}

// arrayLiteral reads node as a one-dimensional array literal whose elements are of type element
// ("text" or "bool"): one string constant cast to element[], '{…}'::text[] or '{…}'::boolean[].
// ok is false for any other form, for a null element and for a text PostgreSQL's array input
// would refuse or read otherwise (parseArrayLiteral).
func arrayLiteral(node *pg_query.Node, element string) ([]string, bool) {
	cast := node.GetTypeCast()
	if !keyCastFields.admits(cast.ProtoReflect()) || !typeNamed(cast.GetTypeName(), element, true) {
		return nil, false
	}
	if array := cast.GetArg().GetAArrayExpr(); array != nil {
		if _, literal := constant(cast.GetArg()); !literal {
			return nil, false
		}
		values := make([]string, 0, len(array.GetElements()))
		for _, item := range array.GetElements() {
			if element == "bool" {
				value, ok := booleanConstant(item)
				if !ok {
					return nil, false
				}
				if value {
					values = append(values, "true")
				} else {
					values = append(values, "false")
				}
			} else {
				value, ok := bareString(item)
				if !ok {
					return nil, false
				}
				values = append(values, value)
			}
		}
		return values, true
	}
	text, ok := bareString(cast.GetArg())
	if !ok {
		return nil, false
	}
	return parseArrayLiteral(text)
}

// typeNamed says whether t names the type typ, unqualified or in pg_catalog, as an array of one
// dimension with no bound where array is true and as no array otherwise, with no type modifier.
// The parser names boolean pg_catalog.bool and leaves text and jsonb as written.
func typeNamed(t *pg_query.TypeName, typ string, array bool) bool {
	if !typeNameFields.admits(t.ProtoReflect()) || len(t.GetTypmods()) > 0 {
		return false
	}
	bounds := t.GetArrayBounds()
	switch {
	case array && (len(bounds) != 1 || bounds[0].GetInteger().GetIval() != -1):
		return false
	case !array && len(bounds) != 0:
		return false
	}
	parts := names(t.GetNames())
	switch len(parts) {
	case 1:
		return parts[0] == typ
	case 2:
		return parts[0] == "pg_catalog" && parts[1] == typ
	}
	return false
}

// parseArrayLiteral reads the text of a one-dimensional array literal as PostgreSQL's array input
// reads it: braces around elements split by commas, each element either double-quoted, where a
// backslash takes the next byte as it is, or bare, with the white space around it dropped and a
// backslash taking the next byte as it is. ok is false for a bare NULL element, which the input
// reads as a null, for a dimension decoration ('[1:2]={…}'), for a nested array, for an empty
// element and for any text the input refuses.
func parseArrayLiteral(text string) ([]string, bool) {
	body, found := strings.CutPrefix(strings.TrimLeft(text, arraySpace), "{")
	if !found {
		return nil, false
	}
	body, found = strings.CutSuffix(strings.TrimRight(body, arraySpace), "}")
	if !found {
		return nil, false
	}
	elements := []string{}
	if strings.Trim(body, arraySpace) == "" {
		return elements, true
	}
	for i := 0; ; {
		for i < len(body) && strings.IndexByte(arraySpace, body[i]) >= 0 {
			i++
		}
		var element strings.Builder
		switch {
		case i == len(body):
			return nil, false
		case body[i] == '"':
			i++
			closed := false
			for i < len(body) && !closed {
				switch body[i] {
				case '\\':
					if i+1 == len(body) {
						return nil, false
					}
					element.WriteByte(body[i+1])
					i += 2
				case '"':
					closed = true
					i++
				default:
					element.WriteByte(body[i])
					i++
				}
			}
			if !closed {
				return nil, false
			}
			for i < len(body) && strings.IndexByte(arraySpace, body[i]) >= 0 {
				i++
			}
		default:
			escaped, trailing := false, 0
			for i < len(body) && body[i] != ',' {
				switch c := body[i]; {
				case c == '{' || c == '}' || c == '"':
					return nil, false
				case c == '\\':
					if i+1 == len(body) {
						return nil, false
					}
					element.WriteByte(body[i+1])
					escaped, trailing = true, 0
					i += 2
				default:
					element.WriteByte(c)
					if strings.IndexByte(arraySpace, c) >= 0 {
						trailing++
					} else {
						trailing = 0
					}
					i++
				}
			}
			value := element.String()
			value = value[:len(value)-trailing]
			if value == "" || (!escaped && strings.EqualFold(value, "null")) {
				return nil, false
			}
			element.Reset()
			element.WriteString(value)
		}
		elements = append(elements, element.String())
		switch {
		case i == len(body):
			return elements, true
		case body[i] != ',':
			return nil, false
		}
		i++
	}
}

// arraySpace is the white space PostgreSQL's array input passes over around an element
// (array_isspace).
const arraySpace = " \t\n\r\v\f"

// booleanInput reads text as PostgreSQL's boolean input reads it, folded to lower case: true, t,
// yes, y, on and 1 are true, and false, f, no, n, off and 0 are false. ok is false for any other
// text, which the census does not read as a boolean.
func booleanInput(text string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "true", "t", "yes", "y", "on", "1":
		return true, true
	case "false", "f", "no", "n", "off", "0":
		return false, true
	}
	return false, false
}

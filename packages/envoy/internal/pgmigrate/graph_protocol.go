package pgmigrate

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The graph transaction protocol's SQL surface, as Dispatch's migrations
// 20261210183000_graph_transaction_protocol and 20261210183001_graph_transaction_arrivals create it
// and as the graph migration reader (GraphMigrationRefusals) reads it. A graph-writing migration
// above them opens a graph transaction with graph_tx_open, may lock the nodes of a document it
// opened exclusively with graph_tx_lock_nodes, appends tuples only with graph_tx_append_tuples,
// and ends with graph_tx_seal and then the firing of the deferred close trigger
// graph_transactions_close, each a direct top-level call with literal arguments, the one form
// whose rows the reader can bound (protocolCall.rows).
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
	// TestNoGoSourceNamesTheMigrationFile): the reader reads the name to tell the marker statement
	// (migrationFileMarker) and to refuse every other write or read of it (GraphMigrationRefusals),
	// and no Go code sets or reads the setting.
	migrationFileSetting = "dispatch.migration_file"
)

// graphRowBound is the most rows of one table that one literal protocol call, the firing of a
// migration's close or one bounded graph_nodes write may name, and the most tuples one migration
// may append in all, which graph_tx_append_tuples also refuses past over a transaction (GX007).
const graphRowBound = 1000

// selectedCall reads s as a select of one function call and nothing else: select <name>(<args>),
// with no FROM, WHERE, alias, second target or set operation, and the call with no ORDER BY,
// FILTER, OVER, DISTINCT, star or VARIADIC. schema is the name's schema, "" where it gives none;
// each part is as the parser gives it, folded or unquoted.
func selectedCall(s sqlStatement) (schema, name string, args []*pg_query.Node, ok bool) {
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
func protocolCallOf(s sqlStatement) (protocolCall, bool) {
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

// rows is what c, whose arguments read as a, writes at most, by table: graph_tx_open exactly one
// graph_transactions row, at most len(documents) gates, none where that is empty, and at most
// len(node ids) heads; graph_tx_lock_nodes at most len(node ids) heads; graph_tx_append_tuples
// exactly len(from kinds) tuples; graph_tx_seal nothing. GraphMigrationRefusals refuses a call
// that names more than graphRowBound rows of a table.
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

// closeRows is what the firing of a migration's sealed close may write at most, by table, read
// from the direct protocol calls among statements whose arguments read (protocolCall.read): one
// position, N tuple associations, at most N relation and N value heads, and at most N + n + m node
// heads, where N is the migration's appended tuples, n its declared nodes and m its lazily locked
// ones. A call that does not read is refused by GraphMigrationRefusals itself. The installed close
// is inert and writes none of these rows; the bound is the one its active body will be held to.
func closeRows(statements []sqlStatement) map[string]int {
	appended, declared, locked := 0, 0, 0
	for _, s := range statements {
		call, direct := protocolCallOf(s)
		if !direct {
			continue
		}
		args, why := call.read()
		if why != "" {
			continue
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
	}
}

// closeFiring says whether s is set constraints graph_transactions_close immediate: the one
// constraint, unqualified or in public, made immediate. After the migration's graph_tx_seal it
// fires the sealed close, so the close runs inside the migration and its locks are the
// migration's.
func closeFiring(s sqlStatement) bool {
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
func migrationFileMarker(s sqlStatement, file string) bool {
	setting, value, local, ok := setConfigConstants(s)
	return ok && setting == migrationFileSetting && value == file && local
}

// setConfigConstants reads s as select set_config(<string>, <string>, <boolean>), the call
// unqualified or in pg_catalog and each argument one constant: the setting's name, lowercased,
// its value and whether it is local. ok is false for any other statement.
func setConfigConstants(s sqlStatement) (setting, value string, local, ok bool) {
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
// ("text" or "bool"): one string constant cast to element[], '{…}'::text[] or '{…}'::boolean[], or
// an ARRAY[…] of constants cast to element[]. ok is false for any other form, for a null element
// and for a text PostgreSQL's array input would refuse or read otherwise (parseArrayLiteral).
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
				values = append(values, strconv.FormatBool(value))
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
// text, which the reader does not read as a boolean.
func booleanInput(text string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "true", "t", "yes", "y", "on", "1":
		return true, true
	case "false", "f", "no", "n", "off", "0":
		return false, true
	}
	return false, false
}

// sqlStatement is one statement as the graph migration reader reads it: the kind of its parse
// node, by its message descriptor name ("SelectStmt"), the node, and its text, which a PL/pgSQL
// function's definition is parsed again from (executableBodies).
type sqlStatement struct {
	node string
	tree *pg_query.Node
	text string
}

// graphStatements reads sql with the runner's parser (parseTree) into its statements
// (statementsOf), ok false where the parser refuses the text, fails itself, or gives a statement
// nodeOf cannot read. A statement's text is the bytes the parser gives it: from StmtLocation for
// StmtLen bytes, where StmtLen 0 means to the end of the text, the bounds statementsOf has
// checked.
func graphStatements(sql string) ([]sqlStatement, bool) {
	tree, err := parseTree(sql)
	if err != nil {
		return nil, false
	}
	nodes, ok := statementsOf(sql, tree)
	if !ok {
		return nil, false
	}
	statements := make([]sqlStatement, len(nodes))
	for i, node := range nodes {
		kind, _, ok := nodeOf(node)
		if !ok {
			return nil, false
		}
		raw := tree.GetStmts()[i]
		location, end := int(raw.GetStmtLocation()), len(sql)
		if raw.GetStmtLen() > 0 {
			end = location + int(raw.GetStmtLen())
		}
		statements[i] = sqlStatement{node: kind, tree: node, text: sql[location:end]}
	}
	return statements, true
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

// names is a qualified name in the parse tree, as a list of String parts gives it: each part's
// sval, folded or unquoted as the parser reads it, and "" for a part that is not a String (an
// A_Star in a ColumnRef), so a name keeps its length.
func names(parts []*pg_query.Node) []string {
	out := make([]string, len(parts))
	for i, part := range parts {
		out[i] = part.GetString_().GetSval()
	}
	return out
}

// fieldList is one allow-list of the graph migration reader, for one use: the node kind it reads,
// by its message descriptor name, and the fields it admits, by FieldDescriptor.JSONName(). It
// admits false where the node is of another kind or sets a field outside the list, so that a
// field a later libpg_query adds to the grammar is refused until someone reads it.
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

// The graph migration reader's field allow-lists, one for each use, their words named by
// FieldDescriptor.JSONName(), libpg_query's JSON keys: a constant, a type name, the RangeVar of a
// close firing, a graph_nodes insert of VALUES rows, a graph_nodes update by its primary key and
// its parts, a cast of a literal, and the protocol's direct statements (selectedCall, closeFiring).
var (
	constantFields        = &fieldList{use: "constant", kind: "A_Const", fields: []string{"ival", "fval", "sval", "bsval", "boolval", "isnull", "location"}}
	typeNameFields        = &fieldList{use: "type name", kind: "TypeName", fields: []string{"names", "typemod", "typmods", "arrayBounds", "location"}}
	writtenTableFields    = &fieldList{use: "written table", kind: "RangeVar", fields: []string{"catalogname", "schemaname", "relname", "inh", "relpersistence", "alias", "location"}}
	insertFields          = &fieldList{use: "insert", kind: "InsertStmt", fields: []string{"relation", "cols", "selectStmt", "onConflictClause", "override", "returningList", "withClause"}}
	valuesQueryFields     = &fieldList{use: "VALUES query", kind: "SelectStmt", fields: []string{"valuesLists", "limitOption", "op"}}
	listItemsFields       = &fieldList{use: "list items", kind: "List", fields: []string{"items"}}
	updateFields          = &fieldList{use: "update", kind: "UpdateStmt", fields: []string{"relation", "targetList", "whereClause", "fromClause", "returningList", "withClause"}}
	setColumnFields       = &fieldList{use: "set column", kind: "ResTarget", fields: []string{"name", "val", "location"}}
	keyConjunctionFields  = &fieldList{use: "key conjunction", kind: "BoolExpr", fields: []string{"boolop", "args", "location"}}
	keyComparisonFields   = &fieldList{use: "key comparison", kind: "A_Expr", fields: []string{"kind", "name", "lexpr", "rexpr", "location"}}
	keyRowFields          = &fieldList{use: "key row", kind: "RowExpr", fields: []string{"args", "row_format", "location"}}
	columnReferenceFields = &fieldList{use: "column reference", kind: "ColumnRef", fields: []string{"fields", "location"}}
	keyCastFields         = &fieldList{use: "key cast", kind: "TypeCast", fields: []string{"arg", "typeName", "location"}}
	protocolSelectFields  = &fieldList{use: "protocol select", kind: "SelectStmt", fields: []string{"targetList", "limitOption", "op"}}
	protocolTargetFields  = &fieldList{use: "protocol target", kind: "ResTarget", fields: []string{"val", "location"}}
	protocolCallFields    = &fieldList{use: "protocol call", kind: "FuncCall", fields: []string{"funcname", "args", "funcformat", "location"}}
	closeFiringFields     = &fieldList{use: "close firing", kind: "ConstraintsSetStmt", fields: []string{"constraints"}}
)

// fieldLists holds each allow-list once, in the table's order, so a test can hold the reader's
// registry to exactly these lists by their use.
var fieldLists = []*fieldList{
	constantFields, typeNameFields, writtenTableFields, insertFields, valuesQueryFields,
	listItemsFields, updateFields, setColumnFields, keyConjunctionFields, keyComparisonFields,
	keyRowFields, columnReferenceFields, keyCastFields, protocolSelectFields, protocolTargetFields,
	protocolCallFields, closeFiringFields,
}

// constant says whether an expression is a constant, an A_Const or an A_ArrayExpr whose every
// element is an A_Const, and whether it is a null A_Const. A nested array is refused.
func constant(expr *pg_query.Node) (null, ok bool) {
	switch node := expr.GetNode().(type) {
	case *pg_query.Node_AConst:
		return aConst(node.AConst)
	case *pg_query.Node_AArrayExpr:
		for _, element := range node.AArrayExpr.GetElements() {
			if _, ok := aConst(element.GetAConst()); !ok {
				return false, false
			}
		}
		return false, true
	}
	return false, false
}

// aConst reads an A_Const's fields: one of ival, fval, sval, bsval, boolval and isnull beside its
// location, ok false for any other field (the constant allow-list). The parser sets the arm that
// holds the value, and a getter on an unset arm answers the arm's zero value, so which arm is set
// is what is read, never its value: 0 sets ival and false sets boolval, each one more arm, not a
// value. isnull marks the null constant.
func aConst(c *pg_query.A_Const) (null, ok bool) {
	if !constantFields.admits(c.ProtoReflect()) {
		return false, false
	}
	return c.GetIsnull(), true
}

// bareString reads value as a string constant with no cast and no COLLATE: an A_Const of the
// constant allow-list (aConst) that holds a string. ok is false for any other value, NULL among
// them, and for a cast, which can change the string: Postgres truncates 'copied_fromX'::varchar(11)
// to copied_from.
func bareString(value *pg_query.Node) (string, bool) {
	c := value.GetAConst()
	if _, ok := aConst(c); !ok || c.GetSval() == nil {
		return "", false
	}
	return c.GetSval().GetSval(), true
}

package pgmigrate

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// GraphMigrationRefusals is the graph migration reader: it reads one migration's text, with
// Postgres's own parser (graphStatements, through parseTree and statementsOf), for the store's CI
// test of every embedded migration (TestEveryGraphWritingMigrationOpensAndSealsItsTransaction).
// No runner, boot or deploy calls it. foundation is the version that creates the protocol.
// historical maps each approved pre-foundation file name to the SHA256 of its whole text; a
// listed file whose bytes changed is refused before its SQL is read. legacy is true only for one
// of the pinned historical graph writers, whose receipt must still match. A file below the
// foundation with no receipt is read as a file above it, and refused only for a graph or protocol
// write, which takes a version after foundation; DDL on a graph data table that writes no row is
// none (graphSchemaForms). Every other graph writer must follow the
// direct-literal open/append/seal/close protocol after foundation. A later migration cannot
// hide a writer in executable code, branch around one, compute a protocol argument, modify the
// marker helper or its schema, read or write the migration file setting elsewhere, or create a
// view that reads a graph or protocol table or a table that inherits one, through which a write
// would reach that table under a name the reader does not match.
// Above the foundation it protects counter settings, statistics and protocol objects; graph-writing
// files also forbid transaction controls and exception blocks that could hide rolled-back effects.
// The reader reads every statement whether or not a database would run it, so it refuses an untaken branch,
// a wrapper and a nonliteral argument, which a lock observer of the statements that ran cannot
// see. The foundation's own files are checked separately by the catalog and migration-lock tests.
func GraphMigrationRefusals(m Migration, foundation int, legacy bool, historical map[string]string) []string {
	beforeFoundation := m.Version < foundation
	receipted := false
	if beforeFoundation {
		want, listed := historical[m.Name]
		if listed {
			if got := Checksum([]byte(m.SQL)); got != want {
				return []string{fmt.Sprintf("historical migration %s has sha256 %s; receipt requires sha256 %s", m.Name, got, want)}
			}
			receipted = true
		} else if legacy {
			return []string{fmt.Sprintf("pinned legacy graph writer %s has no historical receipt", m.Name)}
		}
	}
	statements, parsed := graphStatements(m.SQL)
	if !parsed {
		return []string{"migration does not parse; its graph writers cannot be read"}
	}
	if receipted && legacy {
		return nil
	}
	// Exact historical receipts admit schema history, not data or protocol writes. Executable
	// bodies and routes through another relation use the same reader in both version modes.
	// A later file that writes no graph data may hold the DDL on a graph data table that writes no
	// row (graphSchemaForms); in a graph-writing file S3 still refuses it.
	later := !receipted
	definitions := graphDefinitions(statements, later)
	hidden := hiddenGraphWriters(definitions, later)
	schema := graphSchemaFunctions(definitions, hidden)
	graph := writesGraph(statements, hidden, schema, later)
	var refusals []string
	refuse := func(format string, args ...any) { refusals = append(refusals, fmt.Sprintf(format, args...)) }
	scope := graphSafetyScope{beforeFoundation: receipted, afterFoundation: later && m.Version != foundation, graphWriting: graph && m.Version > foundation, schema: schema}
	if receipted && graph {
		refuse("historical graph-writing migration is not one of the pinned legacy graph writers")
	}
	if beforeFoundation && !receipted && graph {
		return []string{fmt.Sprintf("unlisted migration %s predates the graph transaction protocol and writes a graph or protocol table; give it a version after foundation %d and the protocol", m.Name, foundation)}
	}
	for i, s := range statements {
		marker := i == 0 && migrationFileMarker(s, m.Name)
		for _, why := range graphStatementSafety(s, marker, false, scope) {
			refuse("statement %d: %s", i+1, why)
		}
	}
	// A definition is judged by its body and an execution by its call: a DO branch or statement
	// that calls a function this migration defines with a hidden graph writer is refused for that
	// call too, though the empty database of a test would never take the branch.
	for i, s := range statements {
		if name := callOfHiddenWriter(s, hidden); name != "" {
			refuse("statement %d calls %s, whose body hides a graph/protocol writer", i+1, name)
		}
	}
	if receipted {
		return refusals
	}
	if !graph {
		if len(statements) > 0 && migrationFileMarker(statements[0], m.Name) {
			refuse("a migration file marker is reserved to a graph-writing migration")
		}
		return refusals
	}
	if m.Version <= foundation {
		refuse("graph-writing migration must have a version above the protocol foundation")
	}
	if m.NonTransactional || nonTransactionalHeader(m.SQL) {
		refuse("graph-writing migration cannot be non-transactional")
	}
	if len(statements) == 0 || !migrationFileMarker(statements[0], m.Name) {
		refuse("first statement must set the migration file marker to its own file with true")
	}
	if len(statements) < 4 {
		refuse("graph-writing migration requires marker, open, seal and final close firing")
		return refusals
	}
	last := len(statements) - 1
	seal, sealed := protocolCallOf(statements[last-1])
	if !sealed || seal.function != graphTxSeal || len(seal.args) != 0 {
		refuse("second-last statement must be graph_tx_seal()")
	}
	if !closeFiring(statements[last]) {
		refuse("last statement must be set constraints graph_transactions_close immediate")
	}
	// declared holds each (kind, full id) pair the open declares or a lazy lock takes: the heads
	// the migration holds, H, whose count the close bounds. A pair, not a joined kind/id string,
	// so that (a, b/c) and (a/b, c) are two heads, as the close reads them.
	declared := map[graphNodeKey]bool{}
	documents := map[string]string{}
	opened, tuples := false, 0
	for i, s := range statements {
		call, direct := protocolCallOf(s)
		if direct {
			a, why := call.read()
			if why != "" {
				refuse("statement %d: %s %s", i+1, call.function, why)
				continue
			}
			written := call.rows(a)
			for _, table := range slices.Sorted(maps.Keys(written)) {
				if written[table] > graphRowBound {
					refuse("statement %d: %s writes %d rows of %s, above %d", i+1, call.function, written[table], table, graphRowBound)
				}
			}
			switch call.function {
			case graphTxOpen:
				if opened || i != 1 {
					refuse("graph_tx_open must follow the first-statement marker exactly once")
				}
				opened = true
				if a.writer["kind"] != "migration" || a.writer["service"] != "migration:"+m.Name {
					refuse("migration writer must have kind migration and service migration:%s", m.Name)
				}
				for j, d := range a.documents {
					mode := a.modes[j]
					if d == "" || (mode != "shared" && mode != "exclusive") {
						refuse("invalid document or gate mode at argument row %d", j+1)
					}
					if documents[d] != "exclusive" {
						documents[d] = mode
					}
				}
				for j, id := range a.nodeIDs {
					kind := a.nodeKinds[j]
					if d, has := graphDocument(kind, id); has && documents[d] == "" {
						refuse("declared %s/%s lacks its derived document %s", kind, id, d)
					}
					declared[graphNodeKey{kind, id}] = true
				}
			case graphTxLockNodes:
				if !opened {
					refuse("graph_tx_lock_nodes precedes the open")
				}
				for j, id := range a.nodeIDs {
					kind := a.nodeKinds[j]
					d, has := graphDocument(kind, id)
					if !has || documents[d] != "exclusive" {
						refuse("lazy node %s/%s is not in a held exclusive document", kind, id)
					}
					declared[graphNodeKey{kind, id}] = true
				}
			case graphTxAppendTuples:
				if !opened {
					refuse("graph_tx_append_tuples precedes the open")
				}
				tuples += len(a.fromIDs)
				for j, id := range a.fromIDs {
					if !declared[graphNodeKey{a.fromKinds[j], id}] {
						refuse("tuple from-end %s/%s was neither declared nor locked", a.fromKinds[j], id)
					}
					if a.kinds[j] == "copied_from" && a.toKinds[j] == "ask" {
						refuse("a migration cannot append a copied_from tuple to an ask")
					}
				}
			case graphTxSeal:
				if i != last-1 {
					refuse("graph_tx_seal is reserved to the second-last statement")
				}
			}
			continue
		}
		if closeFiring(s) {
			if i != last {
				refuse("graph close firing is reserved to the last statement")
			}
			continue
		}
		if !graphStatement(s.tree) {
			continue
		}
		if !opened {
			refuse("graph write precedes graph_tx_open")
		}
		keys, why := graphNodeWriteKeys(s)
		if why != "" {
			refuse("statement %d: %s", i+1, why)
			continue
		}
		for _, key := range keys {
			if !declared[key] {
				refuse("graph_nodes write of %s/%s was neither declared nor locked", key.kind, key.id)
			}
		}
	}
	if !opened {
		refuse("graph-writing migration has no direct graph_tx_open")
	}
	if tuples > graphRowBound {
		refuse("migration appends %d tuples, above %d", tuples, graphRowBound)
	}
	if len(declared) > graphRowBound {
		refuse("migration holds %d distinct node heads, above %d", len(declared), graphRowBound)
	}
	return refusals
}

// graphNodeKey is a node's primary key, its kind and its full id, as graph_node_heads keys a head.
type graphNodeKey struct{ kind, id string }

// graphDocument derives document identity from a full node address, before the first '#'.
func graphDocument(kind, id string) (string, bool) {
	switch kind {
	case "artifact":
		return id, true
	case "block":
		document, _, _ := strings.Cut(id, "#")
		return document, true
	}
	return "", false
}

// writesGraph reads executed statements, including DO branches and calls of locally defined
// hidden writers. A definition alone does not execute its body; graphStatementSafety judges it.
// includeDDL also counts a graph or protocol table's DDL as a write (graphStatementWithDDL), except
// a statement of graphSchemaForms, for which schema names the functions a trigger may execute.
func writesGraph(statements []sqlStatement, hidden, schema map[string]bool, includeDDL bool) bool {
	for _, s := range statements {
		if s.node == "CreateFunctionStmt" {
			continue
		}
		if graphStatementWithDDL(s.tree, includeDDL && graphSchemaForms(s, schema) == nil) {
			return true
		}
		if s.node == "DoStmt" {
			bodies, _ := executableBodies(s)
			if writesGraph(bodies, hidden, schema, includeDDL) {
				return true
			}
		} else if callOfHiddenWriter(s, hidden) != "" {
			return true
		}
	}
	return false
}

// graphDefinition is a function or procedure a migration defines, at any depth: the parts of its
// name as written and its executable bodies.
type graphDefinition struct {
	name   []string
	bodies []sqlStatement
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
				definitions = append(definitions, graphDefinition{parts, bodies})
			}
			collect(bodies)
		}
	}
	collect(statements)
	return definitions
}

// hiddenGraphWriters names, by the last part of their names, the definitions whose executable
// bodies write graph data, call the protocol, or reach another hidden writer. includeDDL also
// counts graph-table DDL.
func hiddenGraphWriters(definitions []graphDefinition, includeDDL bool) map[string]bool {
	defined := graphSchemaFunctions(definitions, nil)
	hidden := map[string]bool{}
	for {
		changed := false
		for _, definition := range definitions {
			name := definition.name[len(definition.name)-1]
			if !hidden[name] && writesGraph(definition.bodies, hidden, defined, includeDDL) {
				hidden[name] = true
				changed = true
			}
		}
		if !changed {
			return hidden
		}
	}
}

// graphSchemaFunctions names each definition outside hidden by its whole name (qualifiedFunction):
// the functions a trigger on graph_nodes or graph_tuples may execute as schema (graphSchemaForms).
// A trigger of a hidden writer stays a graph write, which callOfHiddenWriter also finds.
func graphSchemaFunctions(definitions []graphDefinition, hidden map[string]bool) map[string]bool {
	functions := map[string]bool{}
	for _, definition := range definitions {
		if !hidden[definition.name[len(definition.name)-1]] {
			functions[qualifiedFunction(definition.name)] = true
		}
	}
	return functions
}

// qualifiedFunction joins a function name's parts, reading an unqualified name as public's, the
// schema the migrations run in. A trigger is schema only for a function of the same whole name, so
// a trigger that executes another schema's function of a defined name stays a graph write.
func qualifiedFunction(parts []string) string {
	if len(parts) == 1 {
		return "public." + parts[0]
	}
	return strings.Join(parts, ".")
}

// callOfHiddenWriter names the first function of hidden that s calls, in its own parse tree or,
// for a DO block or a function definition, in its executable body; "" where it calls none.
func callOfHiddenWriter(s sqlStatement, hidden map[string]bool) string {
	if len(hidden) == 0 {
		return ""
	}
	if s.node == "DoStmt" || s.node == "CreateFunctionStmt" {
		bodies, _ := executableBodies(s)
		for _, body := range bodies {
			if called := callOfHiddenWriter(body, hidden); called != "" {
				return called
			}
		}
		return ""
	}
	_, msg, ok := nodeOf(s.tree)
	if !ok {
		return ""
	}
	called := ""
	walk(msg, func(m protoreflect.Message) {
		if called != "" {
			return
		}
		var function []*pg_query.Node
		switch n := m.Interface().(type) {
		case *pg_query.FuncCall:
			function = n.GetFuncname()
		case *pg_query.CreateTrigStmt:
			function = n.GetFuncname()
		}
		if len(function) > 0 {
			if name := function[len(function)-1].GetString_().GetSval(); hidden[name] {
				called = name
			}
		}
	})
	return called
}

// graphStatement finds graph/protocol writes or calls anywhere in a statement's parsed tree.
// Function bodies encoded as strings are read separately by graphStatementSafety.
func graphStatement(node *pg_query.Node) bool {
	return graphStatementWithDDL(node, true)
}

func graphStatementWithDDL(node *pg_query.Node, includeDDL bool) bool {
	_, msg, ok := nodeOf(node)
	if !ok {
		return false
	}
	found := false
	walk(msg, func(m protoreflect.Message) {
		if includeDDL && graphDDLTable(m, true) != "" {
			found = true
		}
		switch n := m.Interface().(type) {
		case *pg_query.FuncCall:
			parts := names(n.GetFuncname())
			if len(parts) > 0 && slices.Contains([]string{graphTxOpen, graphTxLockNodes, graphTxAppendTuples, graphTxSeal}, parts[len(parts)-1]) {
				found = true
			}
		case *pg_query.InsertStmt:
			found = found || GraphTable(n.GetRelation().GetRelname())
		case *pg_query.UpdateStmt:
			found = found || GraphTable(n.GetRelation().GetRelname())
		case *pg_query.DeleteStmt:
			found = found || GraphTable(n.GetRelation().GetRelname())
		case *pg_query.MergeStmt:
			found = found || GraphTable(n.GetRelation().GetRelname())
		case *pg_query.CopyStmt:
			found = found || (n.GetIsFrom() && GraphTable(n.GetRelation().GetRelname()))
		case *pg_query.TruncateStmt:
			for _, relation := range n.GetRelations() {
				found = found || GraphTable(relation.GetRangeVar().GetRelname())
			}
		}
	})
	return found
}

// GraphTable reports whether name is a graph data table (graph_nodes, graph_tuples) or a table of
// the graph transaction protocol.
func GraphTable(name string) bool {
	return slices.Contains([]string{"graph_nodes", "graph_tuples", "graph_transactions", "graph_commit_positions", "graph_tuple_transactions", "graph_document_gates", "graph_node_heads", "graph_relation_heads", "graph_value_heads", "graph_head_state", "graph_horizon", "graph_legacy_arrivals", "graph_read_epochs", "graph_transaction_events"}, name)
}

// GraphSchemaKind names a form of DDL on graph_nodes or graph_tuples that writes no row.
type GraphSchemaKind string

const (
	GraphSchemaRowSecurity     GraphSchemaKind = "row security"
	GraphSchemaPolicy          GraphSchemaKind = "policy"
	GraphSchemaColumn          GraphSchemaKind = "column"
	GraphSchemaTrigger         GraphSchemaKind = "trigger"
	GraphSchemaIndex           GraphSchemaKind = "index"
	GraphSchemaConcurrentIndex GraphSchemaKind = "concurrent index"
)

// GraphSchemaForm is one statement, or one command of an ALTER TABLE, of that DDL.
type GraphSchemaForm struct {
	Table string
	Kind  GraphSchemaKind
}

// GraphSchemaForms names each statement m runs directly or in a DO block that the graph migration
// reader reads as schema on graph_nodes or graph_tuples (graphSchemaForms), for the store's
// observer of a file with no matrix row; nil where m does not parse.
func GraphSchemaForms(m Migration) []GraphSchemaForm {
	statements, ok := graphStatements(m.SQL)
	if !ok {
		return nil
	}
	definitions := graphDefinitions(statements, true)
	schema := graphSchemaFunctions(definitions, hiddenGraphWriters(definitions, true))
	var forms []GraphSchemaForm
	var read func([]sqlStatement)
	read = func(statements []sqlStatement) {
		for _, s := range statements {
			if s.node == "DoStmt" {
				bodies, _ := executableBodies(s)
				read(bodies)
				continue
			}
			forms = append(forms, graphSchemaForms(s, schema)...)
		}
	}
	read(statements)
	return forms
}

// graphSchemaForms reads s as DDL on graph_nodes or graph_tuples that writes no row of the table,
// one form for each statement or command of an ALTER TABLE: ENABLE or FORCE ROW LEVEL SECURITY;
// CREATE, ALTER (its RENAME included) or DROP POLICY; ADD COLUMN of a column that writes no value
// (rowlessColumn); CREATE TRIGGER that executes a function of schema; CREATE INDEX, concurrent or
// not. It is nil for any other statement, for another table, and for an ALTER TABLE with any other
// command, such as one that rewrites the table.
func graphSchemaForms(s sqlStatement, schema map[string]bool) []GraphSchemaForm {
	var table string
	var kinds []GraphSchemaKind
	switch s.node {
	case "AlterTableStmt":
		alter := s.tree.GetAlterTableStmt()
		table = alter.GetRelation().GetRelname()
		for _, raw := range alter.GetCmds() {
			command := raw.GetAlterTableCmd()
			switch command.GetSubtype() {
			case pg_query.AlterTableType_AT_EnableRowSecurity, pg_query.AlterTableType_AT_ForceRowSecurity:
				kinds = append(kinds, GraphSchemaRowSecurity)
			case pg_query.AlterTableType_AT_AddColumn:
				if !rowlessColumn(command.GetDef().GetColumnDef()) {
					return nil
				}
				kinds = append(kinds, GraphSchemaColumn)
			default:
				return nil
			}
		}
	case "CreatePolicyStmt":
		table, kinds = s.tree.GetCreatePolicyStmt().GetTable().GetRelname(), []GraphSchemaKind{GraphSchemaPolicy}
	case "AlterPolicyStmt":
		table, kinds = s.tree.GetAlterPolicyStmt().GetTable().GetRelname(), []GraphSchemaKind{GraphSchemaPolicy}
	case "RenameStmt":
		if rename := s.tree.GetRenameStmt(); rename.GetRenameType() == pg_query.ObjectType_OBJECT_POLICY {
			table, kinds = rename.GetRelation().GetRelname(), []GraphSchemaKind{GraphSchemaPolicy}
		}
	case "DropStmt":
		if drop := s.tree.GetDropStmt(); drop.GetRemoveType() == pg_query.ObjectType_OBJECT_POLICY && len(drop.GetObjects()) == 1 {
			if parts := names(drop.GetObjects()[0].GetList().GetItems()); len(parts) > 1 {
				table, kinds = parts[len(parts)-2], []GraphSchemaKind{GraphSchemaPolicy}
			}
		}
	case "CreateTrigStmt":
		if trigger := s.tree.GetCreateTrigStmt(); schema[qualifiedFunction(names(trigger.GetFuncname()))] {
			table, kinds = trigger.GetRelation().GetRelname(), []GraphSchemaKind{GraphSchemaTrigger}
		}
	case "IndexStmt":
		index := s.tree.GetIndexStmt()
		kind := GraphSchemaIndex
		if index.GetConcurrent() {
			kind = GraphSchemaConcurrentIndex
		}
		table, kinds = index.GetRelation().GetRelname(), []GraphSchemaKind{kind}
	}
	if table != "graph_nodes" && table != "graph_tuples" {
		return nil
	}
	forms := make([]GraphSchemaForm, len(kinds))
	for i, kind := range kinds {
		forms[i] = GraphSchemaForm{Table: table, Kind: kind}
	}
	return forms
}

// rowlessColumn says whether ADD COLUMN of def writes no value into any row: def sets no field
// outside addedColumnFields, its type is no serial, which PostgreSQL expands into a nextval()
// default, and its only constraints are NULL, NOT NULL and a DEFAULT of a constant or a cast of one.
// A volatile or computed default, an identity, a generated column, a reference and a check are
// outside the form.
func rowlessColumn(def *pg_query.ColumnDef) bool {
	if !addedColumnFields.admits(def.ProtoReflect()) {
		return false
	}
	if typeName := names(def.GetTypeName().GetNames()); len(typeName) == 1 && slices.Contains([]string{"smallserial", "serial", "bigserial", "serial2", "serial4", "serial8"}, typeName[0]) {
		return false
	}
	for _, raw := range def.GetConstraints() {
		constraint := raw.GetConstraint()
		if !addedConstraintFields.admits(constraint.ProtoReflect()) {
			return false
		}
		switch constraint.GetContype() {
		case pg_query.ConstrType_CONSTR_NULL, pg_query.ConstrType_CONSTR_NOTNULL:
			if constraint.GetRawExpr() != nil {
				return false
			}
		case pg_query.ConstrType_CONSTR_DEFAULT:
			if !constantDefault(constraint.GetRawExpr()) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// constantDefault says whether a column default is a constant or a cast of one: a value every
// existing row reads the same, so adding the column changes no row's data.
func constantDefault(expr *pg_query.Node) bool {
	if cast := expr.GetTypeCast(); cast != nil {
		return keyCastFields.admits(cast.ProtoReflect()) && constantDefault(cast.GetArg())
	}
	return constant(expr)
}

// graphDDLTable reads only DDL target fields, never strings in expressions or comments.
// includeData admits graph_nodes/graph_tuples; protocol tables are protected in every later file.
func graphDDLTable(m protoreflect.Message, includeData bool) string {
	protected := func(name string) bool {
		return GraphTable(name) && (includeData || (name != "graph_nodes" && name != "graph_tuples"))
	}
	var relation *pg_query.RangeVar
	switch n := m.Interface().(type) {
	case *pg_query.TruncateStmt:
		for _, raw := range n.GetRelations() {
			if name := raw.GetRangeVar().GetRelname(); protected(name) {
				return name
			}
		}
	case *pg_query.AlterTableStmt:
		relation = n.GetRelation()
	case *pg_query.ClusterStmt:
		relation = n.GetRelation()
	case *pg_query.CreateTrigStmt:
		relation = n.GetRelation()
	case *pg_query.RuleStmt:
		relation = n.GetRelation()
	case *pg_query.CreatePolicyStmt:
		relation = n.GetTable()
	case *pg_query.AlterPolicyStmt:
		relation = n.GetTable()
	case *pg_query.RenameStmt:
		relation = n.GetRelation()
	case *pg_query.AlterObjectSchemaStmt:
		relation = n.GetRelation()
	case *pg_query.AlterOwnerStmt:
		relation = n.GetRelation()
	case *pg_query.AlterObjectDependsStmt:
		relation = n.GetRelation()
	case *pg_query.DropStmt:
		switch n.GetRemoveType() {
		case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_FOREIGN_TABLE:
			for _, object := range n.GetObjects() {
				parts := names(object.GetList().GetItems())
				if len(parts) > 0 && protected(parts[len(parts)-1]) {
					return parts[len(parts)-1]
				}
			}
		case pg_query.ObjectType_OBJECT_TRIGGER, pg_query.ObjectType_OBJECT_RULE, pg_query.ObjectType_OBJECT_POLICY:
			for _, object := range n.GetObjects() {
				parts := names(object.GetList().GetItems())
				if len(parts) > 1 && protected(parts[len(parts)-2]) {
					return parts[len(parts)-2]
				}
			}
		}
	}
	if name := relation.GetRelname(); protected(name) {
		return name
	}
	return ""
}

func graphProtocolFunction(parts []*pg_query.Node) bool {
	if len(parts) == 0 {
		return false
	}
	switch parts[len(parts)-1].GetString_().GetSval() {
	case graphTxOpen, graphTxLockNodes, graphTxAppendTuples, graphTxSeal, graphTxClose, graphTxMigrationFile:
		return true
	}
	return false
}

func graphFunctionChange(m protoreflect.Message) bool {
	switch n := m.Interface().(type) {
	case *pg_query.DropStmt:
		if slices.Contains([]pg_query.ObjectType{pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE}, n.GetRemoveType()) {
			for _, object := range n.GetObjects() {
				if graphProtocolFunction(object.GetObjectWithArgs().GetObjname()) {
					return true
				}
			}
		}
	case *pg_query.AlterFunctionStmt:
		return graphProtocolFunction(n.GetFunc().GetObjname())
	case *pg_query.RenameStmt:
		return graphProtocolFunction(n.GetObject().GetObjectWithArgs().GetObjname())
	case *pg_query.AlterObjectSchemaStmt:
		return graphProtocolFunction(n.GetObject().GetObjectWithArgs().GetObjname())
	case *pg_query.AlterOwnerStmt:
		return graphProtocolFunction(n.GetObject().GetObjectWithArgs().GetObjname())
	case *pg_query.AlterObjectDependsStmt:
		return graphProtocolFunction(n.GetObject().GetObjectWithArgs().GetObjname())
	}
	return false
}

func graphCloseTriggerChange(m protoreflect.Message) bool {
	switch n := m.Interface().(type) {
	case *pg_query.DropStmt:
		if n.GetRemoveType() == pg_query.ObjectType_OBJECT_TRIGGER {
			for _, object := range n.GetObjects() {
				parts := names(object.GetList().GetItems())
				if len(parts) > 0 && parts[len(parts)-1] == graphCloseConstraint {
					return true
				}
			}
		}
	case *pg_query.RenameStmt:
		return n.GetRenameType() == pg_query.ObjectType_OBJECT_TRIGGER && n.GetSubname() == graphCloseConstraint
	case *pg_query.AlterObjectDependsStmt:
		parts := names(n.GetObject().GetList().GetItems())
		return n.GetObjectType() == pg_query.ObjectType_OBJECT_TRIGGER && len(parts) > 0 && parts[len(parts)-1] == graphCloseConstraint
	}
	return false
}

func graphRawWriteTable(m protoreflect.Message) string {
	var relation *pg_query.RangeVar
	switch n := m.Interface().(type) {
	case *pg_query.InsertStmt:
		relation = n.GetRelation()
	case *pg_query.UpdateStmt:
		relation = n.GetRelation()
	case *pg_query.DeleteStmt:
		relation = n.GetRelation()
	case *pg_query.MergeStmt:
		relation = n.GetRelation()
	case *pg_query.CopyStmt:
		if n.GetIsFrom() {
			relation = n.GetRelation()
		}
	}
	if name := relation.GetRelname(); name != "graph_nodes" && GraphTable(name) {
		return name
	}
	return ""
}

// graphViewTable names the graph or protocol base table of a simple, single-relation CREATE VIEW,
// or "" when the query has a clause, or a window function at its own level, that prevents
// automatic updates. A write through such a view names only the view, so the reader would miss its
// graph target. Non-updatable queries, including graph_edges' UNION, do not provide that write path.
func graphViewTable(m protoreflect.Message) string {
	view, ok := m.Interface().(*pg_query.ViewStmt)
	if !ok {
		return ""
	}
	query := view.GetQuery().GetSelectStmt()
	if query == nil || query.GetOp() != pg_query.SetOperation_SETOP_NONE || query.GetWithClause() != nil ||
		len(query.GetDistinctClause()) != 0 || len(query.GetGroupClause()) != 0 || query.GetHavingClause() != nil ||
		query.GetLimitCount() != nil || query.GetLimitOffset() != nil || len(query.GetFromClause()) != 1 {
		return ""
	}
	windowFunction := false
	var nestedCalls map[*pg_query.FuncCall]bool
	for _, target := range query.GetTargetList() {
		walk(target.ProtoReflect(), func(m protoreflect.Message) {
			switch n := m.Interface().(type) {
			case *pg_query.SubLink:
				// A subquery's window functions do not prevent updates to the view.
				walk(n.GetSubselect().ProtoReflect(), func(m protoreflect.Message) {
					if call, ok := m.Interface().(*pg_query.FuncCall); ok {
						if nestedCalls == nil {
							nestedCalls = map[*pg_query.FuncCall]bool{}
						}
						nestedCalls[call] = true
					}
				})
			case *pg_query.FuncCall:
				if !nestedCalls[n] && n.GetOver() != nil {
					windowFunction = true
				}
			}
		})
	}
	if windowFunction {
		return ""
	}
	if name := query.GetFromClause()[0].GetRangeVar().GetRelname(); GraphTable(name) {
		return name
	}
	return ""
}

// graphParentTable names the graph or protocol table (GraphTable) that m makes the parent of
// another table, and "" for any other node: a parent in a CREATE TABLE's INHERITS or PARTITION OF
// list, a CREATE FOREIGN TABLE's among them, or the parent of an ALTER TABLE … INHERIT. A row
// written to the child is a row its parent's readers read, under a name the reader does not match,
// so graphWriteRoute refuses the link itself in both version modes, as for a view (graphViewTable).
func graphParentTable(m protoreflect.Message) string {
	switch n := m.Interface().(type) {
	case *pg_query.CreateStmt:
		for _, parent := range n.GetInhRelations() {
			if name := parent.GetRangeVar().GetRelname(); GraphTable(name) {
				return name
			}
		}
	case *pg_query.AlterTableCmd:
		if n.GetSubtype() == pg_query.AlterTableType_AT_AddInherit {
			if name := n.GetDef().GetRangeVar().GetRelname(); GraphTable(name) {
				return name
			}
		}
	}
	return ""
}

// graphWriteRoute names a view or inheritance link through which a write reaches a graph table
// under a relation name the reader does not match.
func graphWriteRoute(m protoreflect.Message) string {
	if table := graphViewTable(m); table != "" {
		return "a view that reads graph/protocol table " + table + " routes a write past the reader"
	}
	if table := graphParentTable(m); table != "" {
		return "an inheritance child of graph/protocol table " + table + " routes a write past the reader"
	}
	return ""
}

type graphSafetyScope struct {
	beforeFoundation bool
	afterFoundation  bool
	graphWriting     bool
	// schema names the functions a trigger on a graph data table may execute as schema
	// (graphSchemaForms), for the DDL a body holds.
	schema map[string]bool
}

// graphStatementSafety compares decoded names in statements and executable bodies. Strings in a
// function definition are not executable SQL until the language-specific reader parses them.
func graphStatementSafety(s sqlStatement, marker, protocolBody bool, scope graphSafetyScope) []string {
	switch s.node {
	case "PLpgSQL_exception_block", "PLpgSQL_stmt_commit", "PLpgSQL_stmt_rollback":
		if scope.graphWriting {
			return []string{"S1: graph-writing migration contains " + s.node}
		}
		return nil
	}
	var refusals []string
	refuse := func(why string) { refusals = append(refusals, why) }
	_, msg, ok := nodeOf(s.tree)
	if !ok {
		return []string{"unreadable statement"}
	}
	var allowedHelper map[*pg_query.String]bool
	if !scope.beforeFoundation {
		allowedHelper = map[*pg_query.String]bool{}
		walk(msg, func(m protoreflect.Message) {
			if call, ok := m.Interface().(*pg_query.FuncCall); ok {
				parts := names(call.GetFuncname())
				if len(parts) > 0 && parts[len(parts)-1] == graphTxMigrationFile {
					if protocolBody && (len(parts) != 2 || parts[0] != "public") {
						refuse("protocol functions must call public.graph_tx_migration_file() by its qualified name")
					}
					for _, part := range call.GetFuncname() {
						allowedHelper[part.GetString_()] = true
					}
				}
			}
		})
	}
	walk(msg, func(m protoreflect.Message) {
		if !scope.beforeFoundation && len(m.GetUnknown()) > 0 {
			refuse("parse tree has an unreadable field")
		}
		// Every message's own string fields, a String's sval among them, so each name is
		// compared in one place; a part of a graph_tx_migration_file() call's name is skipped.
		if helper, isString := m.Interface().(*pg_query.String); !scope.beforeFoundation && (!isString || !allowedHelper[helper]) {
			m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
				if field.Kind() == protoreflect.StringKind && !field.IsList() {
					if value.String() == graphTxMigrationFile {
						refuse("graph_tx_migration_file may be named only as a function call")
					}
					if !marker && strings.EqualFold(value.String(), migrationFileSetting) {
						refuse("migration file setting is read or written outside its first-statement marker")
					}
				}
				return true
			})
		}
		if scope.afterFoundation {
			if table := graphDDLTable(m, scope.graphWriting); table != "" {
				refuse("S3: graph/protocol table DDL is forbidden: " + table)
			}
			if graphFunctionChange(m) || graphCloseTriggerChange(m) {
				refuse("S3: protocol functions and the close trigger may not be altered or removed")
			}
			if !protocolBody {
				if table := graphRawWriteTable(m); table != "" {
					refuse("S4: raw graph/protocol DML is forbidden: " + table)
				}
			}
		}
		if scope.beforeFoundation || scope.afterFoundation {
			if why := graphWriteRoute(m); why != "" {
				refuse(why)
			}
		}
		if scope.beforeFoundation {
			return
		}
		switch n := m.Interface().(type) {
		case *pg_query.TransactionStmt:
			if scope.graphWriting {
				refuse("S1: graph-writing migration contains transaction or savepoint control")
			}
		case *pg_query.VariableSetStmt:
			if scope.afterFoundation && (strings.EqualFold(n.GetName(), "track_counts") || n.GetKind() == pg_query.VariableSetKind_VAR_RESET_ALL) {
				refuse("S2: track_counts may not be changed or reset")
			}
			if n.GetKind() == pg_query.VariableSetKind_VAR_RESET_ALL {
				refuse("RESET ALL may not reset the migration file setting")
			}
		case *pg_query.VariableShowStmt:
			if strings.EqualFold(n.GetName(), "all") {
				refuse("SHOW ALL may not read the migration file setting")
			}
		case *pg_query.FuncCall:
			parts := names(n.GetFuncname())
			if len(parts) == 0 {
				return
			}
			function := strings.ToLower(parts[len(parts)-1])
			if scope.afterFoundation && (function == "pg_stat_reset" || strings.HasPrefix(function, "pg_stat_reset_")) {
				refuse("S2: statistics reset is forbidden: " + function)
			}
			if function == "set_config" || function == "current_setting" {
				if len(n.GetArgs()) == 0 {
					refuse(function + " has no literal setting name")
					return
				}
				setting, literal := bareString(n.GetArgs()[0])
				if !literal {
					refuse(function + " computes a setting name")
				}
				if scope.afterFoundation && literal && function == "set_config" && strings.EqualFold(setting, "track_counts") {
					refuse("S2: track_counts may not be changed by set_config")
				}
			}
		case *pg_query.DropStmt:
			if n.GetRemoveType() == pg_query.ObjectType_OBJECT_SCHEMA {
				refuse("DROP SCHEMA can remove the migration file helper")
			}
		case *pg_query.DropOwnedStmt:
			refuse("DROP OWNED can remove the migration file helper")
		case *pg_query.ReassignOwnedStmt:
			refuse("REASSIGN OWNED can change the migration file helper")
		case *pg_query.GrantStmt:
			if !n.GetIsGrant() && n.GetTargtype() == pg_query.GrantTargetType_ACL_TARGET_ALL_IN_SCHEMA && slices.Contains([]pg_query.ObjectType{pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE}, n.GetObjtype()) {
				refuse("schema-wide REVOKE on functions can remove access to the migration file helper")
			}
			if n.GetObjtype() == pg_query.ObjectType_OBJECT_SCHEMA && treeHasString(m, "public") {
				refuse("GRANT or REVOKE on schema public can change access to the migration file helper")
			}
		case *pg_query.RenameStmt:
			if n.GetRenameType() == pg_query.ObjectType_OBJECT_SCHEMA && treeHasString(m, "public") {
				refuse("ALTER SCHEMA public can move the migration file helper")
			}
		case *pg_query.AlterOwnerStmt:
			if n.GetObjectType() == pg_query.ObjectType_OBJECT_SCHEMA && treeHasString(m, "public") {
				refuse("ALTER SCHEMA public can change access to the migration file helper")
			}
		}
	})
	if s.node == "CreateFunctionStmt" {
		function := s.tree.GetCreateFunctionStmt()
		parts := names(function.GetFuncname())
		name := ""
		if len(parts) > 0 {
			name = parts[len(parts)-1]
		}
		allowed := !scope.beforeFoundation && protocolReplacement(function, name)
		bodies, why := executableBodies(s)
		if why != "" {
			refuse(why)
		}
		for _, body := range bodies {
			refusals = append(refusals, graphStatementSafety(body, false, allowed, scope)...)
			if !allowed && graphStatementWithDDL(body.tree, !scope.beforeFoundation && graphSchemaForms(body, scope.schema) == nil) {
				refuse("function or procedure body hides a graph/protocol writer")
			}
		}
		if !scope.beforeFoundation && strings.HasPrefix(name, "graph_tx_") && !allowed {
			refuse("only the approved protocol functions may be replaced, with their final signatures")
		}
	}
	if s.node == "DoStmt" {
		bodies, why := executableBodies(s)
		if why != "" {
			refuse(why)
		}
		for _, body := range bodies {
			refusals = append(refusals, graphStatementSafety(body, false, false, scope)...)
			if graphStatementWithDDL(body.tree, !scope.beforeFoundation && graphSchemaForms(body, scope.schema) == nil) {
				refuse("DO body hides a graph/protocol writer")
			}
		}
	}
	return slices.Compact(refusals)
}

func treeHasString(msg protoreflect.Message, value string) bool {
	found := false
	walk(msg, func(m protoreflect.Message) {
		m.Range(func(field protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			if field.Kind() == protoreflect.StringKind && !field.IsList() && v.String() == value {
				found = true
			}
			return true
		})
	})
	return found
}

// protocolReplacement permits only the later active close and address-key changes. The helper,
// append and seal are never replaceable; parameter names, types and return type stay fixed.
func protocolReplacement(f *pg_query.CreateFunctionStmt, name string) bool {
	if !f.GetReplace() || f.GetIsProcedure() {
		return false
	}
	parts := names(f.GetFuncname())
	if len(parts) > 2 || (len(parts) == 2 && parts[0] != "public") {
		return false
	}
	type parameter struct {
		name, typ string
		array     bool
	}
	var parameters []parameter
	var result string
	switch name {
	case graphTxOpen:
		parameters = []parameter{{"writer", "jsonb", false}, {"documents", "text", true}, {"modes", "text", true}, {"node_kinds", "text", true}, {"node_ids", "text", true}}
		result = "uuid"
	case graphTxLockNodes:
		parameters = []parameter{{"node_kinds", "text", true}, {"node_ids", "text", true}}
		result = "void"
	case graphTxClose:
		result = "trigger"
	default:
		return false
	}
	if len(parameters) != len(f.GetParameters()) || !typeNamed(f.GetReturnType(), result, false) {
		return false
	}
	for i, node := range f.GetParameters() {
		p := node.GetFunctionParameter()
		want := parameters[i]
		if p.GetName() != want.name || p.GetDefexpr() != nil || !typeNamed(p.GetArgType(), want.typ, want.array) {
			return false
		}
	}
	return true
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
		encoded, err := pgquery.ParsePlPgSqlToJSON(plpgsqlRowType.ReplaceAllString(input, "record"))
		if err != nil {
			return nil, "PL/pgSQL body does not parse"
		}
		var parsed any
		if err := json.Unmarshal([]byte(encoded), &parsed); err != nil {
			return nil, "PL/pgSQL parser returned an unreadable body"
		}
		var statements []sqlStatement
		var failure string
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

// graphNodeWriteKeys reads the bounded literal INSERT and primary-key UPDATE forms of a graph_nodes
// write as their candidate node keys, including rows an untargeted ON CONFLICT DO NOTHING may skip.
// Every other graph/protocol write is refused, even when an empty database would execute none.
func graphNodeWriteKeys(s sqlStatement) ([]graphNodeKey, string) {
	var rows [][]*pg_query.Node
	var columns []string
	switch s.node {
	case "InsertStmt":
		insert := s.tree.GetInsertStmt()
		if insert.GetRelation().GetRelname() != "graph_nodes" {
			return nil, "graph_tuples and protocol tables may be written only through direct protocol calls"
		}
		if !insertFields.admits(insert.ProtoReflect()) || insert.GetWithClause() != nil || len(insert.GetReturningList()) != 0 {
			return nil, "graph_nodes insert is not a bounded literal write"
		}
		if conflict := insert.GetOnConflictClause(); conflict != nil &&
			(!conflictClauseFields.admits(conflict.ProtoReflect()) || conflict.GetAction() != pg_query.OnConflictAction_ONCONFLICT_NOTHING) {
			return nil, "graph_nodes insert's conflict clause must be an untargeted DO NOTHING"
		}
		query := insert.GetSelectStmt().GetSelectStmt()
		if !valuesQueryFields.admits(query.ProtoReflect()) || len(query.GetValuesLists()) == 0 {
			return nil, "graph_nodes insert must use literal VALUES rows"
		}
		for _, c := range insert.GetCols() {
			columns = append(columns, c.GetResTarget().GetName())
		}
		for _, list := range query.GetValuesLists() {
			rows = append(rows, list.GetList().GetItems())
		}
	case "UpdateStmt":
		update := s.tree.GetUpdateStmt()
		if update.GetRelation().GetRelname() != "graph_nodes" {
			return nil, "protocol tables may be written only through direct protocol calls"
		}
		if !updateFields.admits(update.ProtoReflect()) || update.GetWithClause() != nil || len(update.GetFromClause()) != 0 || len(update.GetReturningList()) != 0 {
			return nil, "graph_nodes update is not a bounded primary-key update"
		}
		for _, node := range update.GetTargetList() {
			target := node.GetResTarget()
			if !setColumnFields.admits(target.ProtoReflect()) || slices.Contains([]string{"kind", "id"}, target.GetName()) || !graphLiteral(target.GetVal()) {
				return nil, "graph_nodes update must set only non-key columns to literals"
			}
		}
		qualifier := update.GetRelation().GetRelname()
		if update.GetRelation().GetAlias() != nil {
			qualifier = update.GetRelation().GetAlias().GetAliasname()
		}
		var ok bool
		columns, rows, ok = keyRows(update.GetWhereClause(), qualifier)
		if !ok || !sameColumns(columns, []string{"kind", "id"}) {
			return nil, "graph_nodes update must name literal kind/id primary keys"
		}
	default:
		return nil, "graph write is not a direct protocol call or bounded graph_nodes write"
	}
	if len(rows) == 0 || len(rows) > graphRowBound {
		return nil, "graph_nodes write is outside the bounded row limit"
	}
	kindColumn, idColumn := slices.Index(columns, "kind"), slices.Index(columns, "id")
	if kindColumn < 0 || idColumn < 0 {
		return nil, "graph_nodes write must name kind and id"
	}
	var keys []graphNodeKey
	for _, row := range rows {
		if len(row) != len(columns) {
			return nil, "graph_nodes literal row has the wrong column count"
		}
		for _, value := range row {
			if !graphLiteral(value) {
				return nil, "graph_nodes write contains a nonliteral value"
			}
		}
		kind, kindOK := bareString(row[kindColumn])
		id, idOK := bareString(row[idColumn])
		if !kindOK || !idOK {
			return nil, "graph_nodes kind and id must be string constants"
		}
		keys = append(keys, graphNodeKey{kind, id})
	}
	return keys, ""
}

func graphLiteral(node *pg_query.Node) bool {
	if constant(node) {
		return true
	}
	if cast := node.GetTypeCast(); cast != nil {
		return keyCastFields.admits(cast.ProtoReflect()) && graphLiteral(cast.GetArg())
	}
	if node.GetSqlvalueFunction() != nil {
		return true
	}
	if call := node.GetFuncCall(); call != nil {
		parts := names(call.GetFuncname())
		return len(call.GetArgs()) == 0 && ((len(parts) == 1 && parts[0] == "now") || (len(parts) == 2 && parts[0] == "pg_catalog" && parts[1] == "now"))
	}
	return false
}

// keyRows reads a graph_nodes update's WHERE clause as the keys it names, ok false where it is
// none of four forms, each comparing a column of the table the update writes with =: column =
// value; column IN (value, …); (column, …) IN ((value, …), …); and column = value AND column =
// value …. columns are the columns the clause names, in its order, and rows the values each key
// gives them, in the same order. Postgres reads an IN of values as an = ANY of an array, and an IN
// of rows as an OR of the rows' equalities, which it searches the primary key's index for, one
// probe a key. NOT IN, <> and any other operator are refused.
func keyRows(where *pg_query.Node, qualifier string) (columns []string, rows [][]*pg_query.Node, ok bool) {
	kind, _, ok := nodeOf(where)
	if !ok {
		return nil, nil, false
	}
	if kind == "BoolExpr" {
		and := where.GetBoolExpr()
		if !keyConjunctionFields.admits(and.ProtoReflect()) || and.GetBoolop() != pg_query.BoolExprType_AND_EXPR {
			return nil, nil, false
		}
		var row []*pg_query.Node
		for _, arg := range and.GetArgs() {
			expr := arg.GetAExpr()
			if !equality(expr) || expr.GetKind() != pg_query.A_Expr_Kind_AEXPR_OP {
				return nil, nil, false
			}
			column, ok := columnOf(expr.GetLexpr(), qualifier)
			if !ok {
				return nil, nil, false
			}
			columns, row = append(columns, column), append(row, expr.GetRexpr())
		}
		return columns, [][]*pg_query.Node{row}, true
	}
	expr := where.GetAExpr()
	if !equality(expr) {
		return nil, nil, false
	}
	switch expr.GetKind() {
	case pg_query.A_Expr_Kind_AEXPR_OP:
		column, ok := columnOf(expr.GetLexpr(), qualifier)
		return []string{column}, [][]*pg_query.Node{{expr.GetRexpr()}}, ok
	case pg_query.A_Expr_Kind_AEXPR_IN:
		items, ok := nodeFields(expr.GetRexpr(), listItemsFields)
		if !ok {
			return nil, nil, false
		}
		if column, ok := columnOf(expr.GetLexpr(), qualifier); ok {
			for _, item := range items {
				rows = append(rows, []*pg_query.Node{item})
			}
			return []string{column}, rows, true
		}
		args, ok := nodeFields(expr.GetLexpr(), keyRowFields)
		if !ok {
			return nil, nil, false
		}
		for _, arg := range args {
			column, ok := columnOf(arg, qualifier)
			if !ok {
				return nil, nil, false
			}
			columns = append(columns, column)
		}
		for _, item := range items {
			values, ok := nodeFields(item, keyRowFields)
			if !ok || len(values) != len(columns) {
				return nil, nil, false
			}
			rows = append(rows, values)
		}
		return columns, rows, true
	}
	return nil, nil, false
}

// equality says whether expr, an A_Expr of keyRows, holds no field outside its kind, its operator,
// its two sides and its location, and whether its operator is an unqualified =.
func equality(expr *pg_query.A_Expr) bool {
	if !keyComparisonFields.admits(expr.ProtoReflect()) {
		return false
	}
	name := names(expr.GetName())
	return len(name) == 1 && name[0] == "="
}

// nodeFields reads a node of list's kind, admitted by list, as the items of its one list field:
// a List's items or a RowExpr's args; ok false where that list is empty, and for any other node.
func nodeFields(raw *pg_query.Node, list *fieldList) ([]*pg_query.Node, bool) {
	_, m, _ := nodeOf(raw)
	if !list.admits(m) {
		return nil, false
	}
	var items []*pg_query.Node
	switch list.kind {
	case "List":
		items = raw.GetList().GetItems()
	case "RowExpr":
		items = raw.GetRowExpr().GetArgs()
	}
	if len(items) == 0 {
		return nil, false
	}
	return items, true
}

// columnOf reads a ColumnRef as the column it names: one part, or two whose first is qualifier,
// the name the update reads the table by. A star, a column of another relation and a name of three
// parts are refused.
func columnOf(raw *pg_query.Node, qualifier string) (string, bool) {
	ref := raw.GetColumnRef()
	if !columnReferenceFields.admits(ref.ProtoReflect()) {
		return "", false
	}
	name := names(ref.GetFields())
	if slices.Contains(name, "") {
		return "", false
	}
	switch {
	case len(name) == 1:
		return name[0], true
	case len(name) == 2 && name[0] == qualifier:
		return name[1], true
	}
	return "", false
}

// sameColumns says whether columns names each column of key once and no other.
func sameColumns(columns, key []string) bool {
	if len(columns) != len(key) {
		return false
	}
	for _, column := range key {
		if i := slices.Index(columns, column); i < 0 || slices.Contains(columns[i+1:], column) {
			return false
		}
	}
	return true
}

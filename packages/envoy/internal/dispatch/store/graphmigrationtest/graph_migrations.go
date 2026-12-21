// Package graphmigrationtest is Dispatch's graph migration reader, a test helper: the store's CI
// tests read every embedded migration with it, and no runner, boot or deploy imports it.
package graphmigrationtest

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// GraphMigrationRefusals is the graph migration reader: it reads one migration's text, with
// Postgres's own parser (graphStatements, through pgmigrate.ParseTree and pgmigrate.StatementsOf), for the store's CI
// test of every embedded migration (TestEveryGraphWritingMigrationOpensAndSealsItsTransaction).
// No runner, boot or deploy calls it. foundation is the version that creates the protocol.
// historical maps each approved pre-foundation file name to the SHA256 of its whole text; a
// listed file that the receipt no longer admits (ReceiptAdmits) is refused before its SQL is read.
// legacy is true only for one of the pinned historical graph writers, whose receipt must still
// admit it, or for a graph writer main landed above the foundation before the protocol reached
// main, which its caller pins by name and byte receipt and this reader then admits as it admits a
// receipted historical writer. A file below the foundation with no receipt is read as a file
// above it, and refused only for a graph or protocol write, which takes a version after
// foundation; DDL on a graph data table that writes no row is none (graphSchemaForms). Every
// other graph writer must follow the direct-literal open/append/seal/close protocol after
// foundation. A later migration cannot hide a writer in executable code, branch around one,
// compute a protocol argument, modify the marker helper or its schema, read or write the
// migration file setting elsewhere, or create a view that reads a graph or protocol table or a
// table that inherits one, through which a write would reach that table under a name the reader
// does not match.
// Above the foundation it protects counter settings, statistics and protocol objects; graph-writing
// files also forbid transaction controls and exception blocks that could hide rolled-back effects.
// The reader reads every statement whether or not a database would run it, so it refuses an untaken branch,
// a wrapper and a nonliteral argument, which a lock observer of the statements that ran cannot
// see. The foundation's own files are checked separately by the catalog and migration-lock tests.
func GraphMigrationRefusals(m pgmigrate.Migration, foundation int, legacy bool, historical map[string]string) []string {
	beforeFoundation := m.Version < foundation
	receipted := false
	if beforeFoundation {
		want, listed := historical[m.Name]
		if listed {
			if got := pgmigrate.Checksum([]byte(m.SQL)); !ReceiptAdmits(m, want) {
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
	if receipted && legacy || legacy && !beforeFoundation {
		return nil
	}
	// Exact historical receipts admit schema history, not data or protocol writes. Executable
	// bodies and routes through another relation use the same reader in both version modes.
	// A later file that writes no graph data may hold the DDL on a graph data table that writes no
	// row (graphSchemaForms); in a graph-writing file S3 still refuses it.
	later := !receipted
	definitions := graphDefinitions(statements, later)
	added := graphAddedColumns(statements)
	hidden := hiddenGraphWriters(definitions, added, later)
	schema := graphSchemaOf(definitions, hidden, added).withTriggers(statements)
	graph := writesGraph(statements, hidden, schema, later)
	var refusals []string
	refuse := func(format string, args ...any) { refusals = append(refusals, fmt.Sprintf(format, args...)) }
	scope := graphSafetyScope{beforeFoundation: receipted, afterFoundation: later && m.Version != foundation, graphWriting: graph && m.Version > foundation, schema: schema}
	if receipted && graph {
		refuse("historical graph-writing migration is not one of the pinned legacy graph writers")
	}
	if beforeFoundation && !receipted && graph {
		return []string{unlistedWriterRefusal(m, foundation, statements, hidden, scope)}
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
	if m.NonTransactional || pgmigrate.NonTransactionalHeader(m.SQL) {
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

// ReceiptAdmits says whether receipt, the SHA256 a test pins of an approved migration's whole
// text, still admits m: m is that text byte for byte, or one of m's own -- replaces: lines names
// that text under m's name. Such a line marks an edit of a landed migration, and the pre-merge
// statement rule (pgmigrate.StatementRule, run by //packages/envoy:edited_migrations) refuses any
// such edit that changes a statement or a -- pgmigrate: directive line, so the statements the
// receipt approved stand, and only comments or the space between tokens differ.
func ReceiptAdmits(m pgmigrate.Migration, receipt string) bool {
	return pgmigrate.Checksum([]byte(m.SQL)) == receipt ||
		slices.Contains(m.Replaces, pgmigrate.Identity{Name: m.Name, Checksum: receipt})
}

// unlistedWriterRefusal is the one refusal of a file below the foundation with no receipt that
// writes a graph or protocol table. It names what refuses the file, its statements read as a later
// graph-writing file's are (graphStatementSafety, callOfHiddenWriter), each with its rule and
// table, or, for a statement no rule names, the table it writes (graphWriteTable), as a graph_nodes
// update by its primary key, which only the protocol admits. A statement the reader reads as
// schema (graphSchemaForms) is read with that form admitted, so rowless DDL on a graph data table
// is no reason: only what makes the file a graph writer is named. Then the fix: a version after
// the foundation and the protocol, or, for protocol-table DDL, that it is forbidden in any version.
func unlistedWriterRefusal(m pgmigrate.Migration, foundation int, statements []sqlStatement, hidden map[string]bool, scope graphSafetyScope) string {
	scope.graphWriting = true
	var reasons []string
	protocolDDL, trigger := false, false
	for i, s := range statements {
		named := len(reasons)
		schemaForm := graphSchemaForms(s, scope.schema) != nil
		for _, why := range graphStatementSafety(s, i == 0 && migrationFileMarker(s, m.Name), false, scope) {
			table, ddl := strings.CutPrefix(why, "S3: graph/protocol table DDL is forbidden: ")
			switch {
			case ddl && schemaForm && (table == "graph_nodes" || table == "graph_tuples"):
				continue
			case ddl && table != "graph_nodes" && table != "graph_tuples":
				protocolDDL = true
			case ddl && s.node == "CreateTrigStmt":
				trigger = true
				why = "adds a trigger on " + table + " the reader cannot read as schema"
			}
			reasons = append(reasons, fmt.Sprintf("statement %d: %s", i+1, why))
		}
		if name := callOfHiddenWriter(s, hidden); name != "" {
			reasons = append(reasons, fmt.Sprintf("statement %d calls %s, whose body hides a graph/protocol writer", i+1, name))
		}
		table := graphWriteTable(s)
		if len(reasons) != named || table == "" || schemaForm {
			continue
		}
		if s.node == "CreateTrigStmt" {
			trigger = true
			reasons = append(reasons, fmt.Sprintf("statement %d adds a trigger on %s the reader cannot read as schema", i+1, table))
			continue
		}
		reasons = append(reasons, fmt.Sprintf("statement %d writes %s outside the graph transaction protocol", i+1, table))
	}
	found := ""
	if len(reasons) > 0 {
		found = " (" + strings.Join(reasons, "; ") + ")"
	}
	fix := fmt.Sprintf("give it a version after foundation %d and the protocol", foundation)
	switch {
	case protocolDDL:
		fix = "protocol-table DDL is forbidden in any version"
	case trigger:
		fix = "a trigger on a graph data table is admitted in any version only as schema: a row-level BEFORE trigger only on INSERT or UPDATE, whose function returns new and assigns no field of NEW but a column the same file adds, and every other trigger of a function the same file defines that writes no graph data"
	}
	return fmt.Sprintf("unlisted migration %s predates the graph transaction protocol and writes a graph or protocol table%s; %s", m.Name, found, fix)
}

// graphWriteTable names the graph or protocol table s inserts into, updates, deletes from, merges
// into or alters, "" where it names none directly.
func graphWriteTable(s sqlStatement) string {
	_, msg, ok := nodeOf(s.tree)
	if !ok {
		return ""
	}
	var table string
	switch n := msg.Interface().(type) {
	case *pg_query.InsertStmt:
		table = n.GetRelation().GetRelname()
	case *pg_query.UpdateStmt:
		table = n.GetRelation().GetRelname()
	case *pg_query.DeleteStmt:
		table = n.GetRelation().GetRelname()
	case *pg_query.MergeStmt:
		table = n.GetRelation().GetRelname()
	default:
		table = graphDDLTable(msg, true)
	}
	if !GraphTable(table) {
		return ""
	}
	return table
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
// a statement of graphSchemaForms, which reads schema for what the file's own statements say.
func writesGraph(statements []sqlStatement, hidden map[string]bool, schema graphSchema, includeDDL bool) bool {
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

// hiddenGraphWriters names, by the last part of their names, the definitions whose executable
// bodies write graph data, call the protocol, or reach another hidden writer. includeDDL also
// counts graph-table DDL; columns is what the file says about the columns it adds
// (graphAddedColumns).
func hiddenGraphWriters(definitions []graphDefinition, columns graphColumns, includeDDL bool) map[string]bool {
	defined := graphSchemaOf(definitions, nil, columns)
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
	case *pg_query.IndexStmt:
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

// graphDataIndexes is every index of the graph data tables, graph_nodes and graph_tuples, by its
// name, with its table: the indexes the embedded migrations leave them, which the store's
// TestTheReaderKnowsEveryGraphDataIndex holds to the migrated catalog. A DROP INDEX names the index
// alone, so the reader refuses the removal of one of these by its name (graphIndexRemoval), as the
// store's observer refuses it by comparing the tables' indexes before and after a file.
var graphDataIndexes = map[string]string{
	"graph_nodes_pkey":             "graph_nodes",
	"graph_nodes_supertag":         "graph_nodes",
	"graph_nodes_project":          "graph_nodes",
	"graph_nodes_proposed":         "graph_nodes",
	"graph_nodes_interaction_live": "graph_nodes",
	"graph_nodes_hidden":           "graph_nodes",
	"graph_tuples_pkey":            "graph_tuples",
	"graph_tuples_once":            "graph_tuples",
	"graph_tuples_value_once":      "graph_tuples",
	"graph_tuples_current":         "graph_tuples",
	"graph_tuples_current_in":      "graph_tuples",
	"graph_tuples_values":          "graph_tuples",
	"graph_tuples_as_of_out":       "graph_tuples",
	"graph_tuples_as_of_in":        "graph_tuples",
}

// GraphDataIndexes is a copy of graphDataIndexes, for the store's test that holds it to the
// migrated catalog.
func GraphDataIndexes() map[string]string {
	return maps.Clone(graphDataIndexes)
}

// graphIndexRemoval names the graph data index m drops and its table, unqualified or in schema
// public, and "" where it drops none.
func graphIndexRemoval(m protoreflect.Message) (index, table string) {
	drop, ok := m.Interface().(*pg_query.DropStmt)
	if !ok || drop.GetRemoveType() != pg_query.ObjectType_OBJECT_INDEX {
		return "", ""
	}
	for _, object := range drop.GetObjects() {
		parts := names(object.GetList().GetItems())
		if len(parts) == 0 || len(parts) > 2 || (len(parts) == 2 && parts[0] != "public") {
			continue
		}
		if table, found := graphDataIndexes[parts[len(parts)-1]]; found {
			return parts[len(parts)-1], table
		}
	}
	return "", ""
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
	// schema is what the file's own statements say about its schema forms (graphSchemaForms), for
	// the DDL a body holds.
	schema graphSchema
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
			if index, table := graphIndexRemoval(m); index != "" {
				refuse("S3: an index of a graph data table may not be removed: " + index + " on " + table)
			}
			if graphFunctionChange(m) || graphCloseTriggerChange(m) {
				refuse("S3: protocol functions and the close trigger may not be altered or removed")
			}
			if object := graphArrivalObjectChange(m, protocolBody); object != "" {
				refuse("S3: the graph arrival protocol's objects may not be altered or removed: " + object)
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
					refuse(function + " computes a setting name; pass the setting name as a literal")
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
			if n.GetObjtype() == pg_query.ObjectType_OBJECT_SCHEMA && treeHasString(m, "public") && !usageGrant(n) {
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

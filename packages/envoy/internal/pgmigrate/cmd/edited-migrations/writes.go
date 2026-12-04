package main

import (
	"fmt"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type relation struct{ catalog, schema, name string }

func relationOf(rel *pg.RangeVar) relation {
	schema := rel.GetSchemaname()
	if schema == "" {
		schema = "public"
	}
	return relation{rel.GetCatalogname(), schema, rel.GetRelname()}
}

func (r relation) String() string {
	return sqltree.RelationName(&pg.RangeVar{Catalogname: r.catalog, Schemaname: r.schema, Relname: r.name})
}

type writeReader struct {
	*ownership
	ownerJudge
	functions     map[string][]string
	deferredCalls []sqltree.FunctionName
	report        func(protoreflect.ProtoMessage, error) error
}

type ownership struct {
	owner            string
	baseSet, headSet *tables.Set
	created          map[relation]bool
	createdFunctions map[relation]bool
	localObjects     map[tableObjectName]bool
	history          objectHistories
	triggers         map[triggerKey]relation
}

type ownerJudge interface {
	check(relation, map[string]tables.Record, bool) error
	checkOwner(action, kind string, object relation, owner string) error
	checkListed(action string, kind pg.ObjectType, name relation, unlistedOK bool) error
	checkRoutineSequences(sqltree.FunctionName) error
	objectChange(string, pg.ObjectType, relation) error
	liveObject(pg.ObjectType, relation) bool
	checkChildren(action, kind string, object, parent relation, partitionsOnly bool) error
}

type migrationJudge struct{ *ownership }

func (w migrationJudge) check(rel relation, records map[string]tables.Record, creates bool) error {
	if rel.name == "" {
		return fmt.Errorf("cannot read the statement's table target")
	}
	if owner := w.tableOwner(rel, records); owner != "" {
		return w.checkOwner("write or alter", "table", rel, owner)
	}
	if creates {
		if w.created == nil {
			w.created = map[relation]bool{}
		}
		w.created[rel] = true
		return nil
	}
	return fmt.Errorf("table %q has no owner record and is not created by this migration", rel)
}

func (w *ownership) tableOwner(rel relation, records map[string]tables.Record) string {
	if owner := recordOwner(rel, records); owner != "" {
		return owner
	}
	if w.created[rel] {
		return w.owner
	}
	return ""
}

func recordOwner(rel relation, records map[string]tables.Record) string {
	if rel.catalog == "" && rel.schema == "public" {
		return records[rel.name].Owner
	}
	return ""
}

func (w migrationJudge) checkOwner(action, kind string, object relation, owner string) error {
	if owner == "" || object.name == "" {
		return fmt.Errorf("cannot attribute %s %s %q to one owner", action, kind, object)
	}
	if owner != w.owner {
		return fmt.Errorf("owner %q cannot %s %s %q, owned by %q; put it in a migration of its own whose `-- owner:` line names %s", w.owner, action, kind, object, owner, owner)
	}
	return nil
}

func (w *writeReader) tableChange(action, kind string, object, table relation) error {
	if w.isView(table) {
		return w.changeListed(action, pg.ObjectType_OBJECT_VIEW, table, false)
	}
	return w.checkTableOwner(action, kind, object, table, w.tableOwner(table, w.headSet.Records))
}

func (w *writeReader) checkTableOwner(action, kind string, object, table relation, owner string) error {
	return tableDiagnostic(w.checkOwner(action, kind, object, owner), kind, object, table)
}

func tableDiagnostic(err error, kind string, object, table relation) error {
	if err != nil && table.name != "" && (kind != "table" || object != table) {
		return fmt.Errorf("%w (on table %q)", err, table)
	}
	return err
}

func objectKind(kind pg.ObjectType) string {
	switch kind {
	case indexObject:
		return "index"
	case sequenceObject:
		return "sequence"
	case pg.ObjectType_OBJECT_MATVIEW:
		return "materialized view"
	default:
		return "table"
	}
}

func (w migrationJudge) objectChange(action string, kind pg.ObjectType, object relation) error {
	key := tableObjectName{kind, object}
	bindingBefore := w.history.base.objects[key]
	bindingAfter := w.history.head.objects[key]
	if kind == sequenceObject && (bindingBefore.free || bindingAfter.free) {
		if bindingBefore.free != bindingAfter.free {
			return fmt.Errorf("cannot attribute %s sequence %q to one owner: the base and head histories disagree on its OWNED BY binding", action, object)
		}
		return w.checkListed(action, kind, object, false)
	}
	before := w.history.base.tables[bindingBefore.table]
	after := w.history.head.tables[bindingAfter.table]
	oldOwner := w.historyOwner(before, w.baseSet.Records, w.headSet.Records)
	newOwner := w.historyOwner(after, w.headSet.Records, w.baseSet.Records)
	kindName := objectKind(kind)
	if oldOwner == newOwner && (before.name == after.name || newOwner == w.owner) {
		return tableDiagnostic(w.checkOwner(action, kindName, object, newOwner), kindName, object, after.name)
	}
	if oldOwner == newOwner {
		return fmt.Errorf("%w (on table %q in the base history and %q in the head history)",
			w.checkOwner(action, kindName, object, newOwner), before.name, after.name)
	}
	return fmt.Errorf("cannot attribute %s %s %q to one owner: base and head bindings disagree (base table %q, owner %q; head table %q, owner %q)",
		action, kindName, object, before.name, oldOwner, after.name, newOwner)
}

func (w migrationJudge) historyOwner(table historyTable, first, second map[string]tables.Record) string {
	if table.view {
		before, after := w.listedOwners(pg.ObjectType_OBJECT_VIEW, table.publicName)
		if before != "" && after != "" && before != after {
			return ""
		}
		if before != "" {
			return before
		}
		if after != "" {
			return after
		}
		if w.localObjects[tableObjectName{pg.ObjectType_OBJECT_VIEW, table.name}] {
			return w.owner
		}
		return ""
	}
	for _, name := range [2]relation{table.name, table.publicName} {
		if owner := recordOwner(name, first); owner != "" {
			return owner
		}
		if owner := recordOwner(name, second); owner != "" {
			return owner
		}
	}
	if w.created[table.name] {
		return w.owner
	}
	return ""
}

func (w migrationJudge) liveObject(kind pg.ObjectType, name relation) bool {
	key := tableObjectName{kind, name}
	return w.history.base.objects[key].live || w.history.head.objects[key].live
}

// partitionsOnly limits the check to declarative partitions, not ordinary inheritance.
func (w migrationJudge) checkChildren(action, kind string, object, parent relation, partitionsOnly bool) error {
	for i, history := range [2]*objectHistory{w.history.base, w.history.head} {
		first, second := w.baseSet.Records, w.headSet.Records
		if i == 1 {
			first, second = second, first
		}
		root := history.names[parent]
		if !history.tables[root].known {
			return fmt.Errorf("cannot attribute %s %s %q: cannot read partitions of table %q", action, kind, object, parent)
		}
		if len(history.edges) == 0 {
			continue
		}
		seen := map[int]bool{root: true}
		var visit func(int) error
		visit = func(id int) error {
			for _, edge := range history.edges {
				if edge.parent != id || seen[edge.child] || partitionsOnly && !edge.partition {
					continue
				}
				seen[edge.child] = true
				child := history.tables[edge.child]
				if !child.known {
					return fmt.Errorf("cannot attribute %s %s %q: cannot read partition %q of table %q", action, kind, object, child.name, parent)
				}
				err := w.checkOwner(action, kind, object, w.historyOwner(child, first, second))
				if err := tableDiagnostic(err, kind, object, child.name); err != nil {
					return err
				}
				if err := visit(edge.child); err != nil {
					return err
				}
			}
			return nil
		}
		if err := visit(root); err != nil {
			return err
		}
	}
	return nil
}

func (w *writeReader) functionOwner(name relation) string {
	if name.catalog == "" && name.schema == "public" {
		if owner := w.baseSet.FunctionOwners[name.name]; owner != "" {
			return owner
		}
		if owner := w.headSet.FunctionOwners[name.name]; owner != "" {
			return owner
		}
	}
	if w.createdFunctions[name] {
		return w.owner
	}
	return ""
}

func (w *writeReader) triggerChange(action string, trigger, table, function relation, records map[string]tables.Record) error {
	if w.isView(table) {
		return w.changeListed(action+" trigger on", pg.ObjectType_OBJECT_VIEW, table, false)
	}
	owner := w.tableOwner(table, records)
	if owner == w.owner || w.functionOwner(function) == w.owner {
		return nil
	}
	return w.checkTableOwner(action, "trigger", trigger, table, owner)
}

type triggerKey struct {
	table relation
	name  string
}

func (w *writeReader) priorTrigger(table, trigger relation) (relation, map[string]tables.Record) {
	records := w.baseSet.Records
	if table.catalog == "" && table.schema == "public" {
		if _, ok := records[table.name]; !ok {
			records = w.headSet.Records
		}
	}
	if function, ok := w.triggers[triggerKey{table, trigger.name}]; ok {
		return function, records
	}
	if table.catalog == "" && table.schema == "public" {
		for _, t := range records[table.name].Triggers {
			if t.Name == trigger.name {
				return relation{schema: "public", name: t.Function}, records
			}
		}
	}
	return relation{}, records
}

func (w *writeReader) note(stmt *pg.Node) {
	w.history.base.apply(stmt)
	w.history.head.apply(stmt)
	switch n := stmt.Node.(type) {
	case *pg.Node_CreateTrigStmt:
		trigger := n.CreateTrigStmt
		w.noteTrigger(relationOf(trigger.Relation), trigger.Trigname, qualifiedName(trigger.Funcname))
	case *pg.Node_DropStmt:
		if n.DropStmt.RemoveType == pg.ObjectType_OBJECT_TRIGGER {
			for _, target := range n.DropStmt.Objects {
				table, trigger := memberTarget(target)
				w.noteTrigger(table, trigger.name, relation{})
			}
		}
	}
}

func (w *writeReader) noteTrigger(table relation, name string, function relation) {
	if w.triggers == nil {
		w.triggers = make(map[triggerKey]relation)
	}
	w.triggers[triggerKey{table, name}] = function
}

func (w *writeReader) write(rel *pg.RangeVar) error {
	return w.check(relationOf(rel), w.headSet.Records, false)
}

type sqlMode uint8

const (
	migrationFile sqlMode = iota
	migrationBlock
	storedBody
)

func (w *writeReader) readSQL(sql string, mode sqlMode) error {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return fmt.Errorf("parse SQL: %w", err)
	}
	return w.readParsedSQL(sql, parsed, mode)
}

func (w *writeReader) readParsedSQL(sql string, parsed *pg.ParseResult, mode sqlMode) error {
	for _, stmt := range parsed.Stmts {
		root := stmt.Stmt.ProtoReflect()
		if root.WhichOneof(root.Descriptor().Oneofs().Get(0)) == nil {
			return fmt.Errorf("statement kind <empty> has no rule")
		}
		if mode == storedBody {
			if err := w.walk(root, mode); err != nil {
				return err
			}
			continue
		}
		switch n := stmt.Stmt.Node.(type) {
		case *pg.Node_CreateFunctionStmt:
			if err := w.visit(n.CreateFunctionStmt, mode); err != nil {
				return err
			}
			if mode == migrationFile {
				if name, definition := newRoutine(stmt, sql); definition != nil {
					w.history.base.putRoutine(name, definition)
					w.history.head.putRoutine(name, definition)
				}
			}
			if err := w.readBody(stmt, sql, storedBody); err != nil {
				return err
			}
		case *pg.Node_DoStmt:
			if err := w.readBody(stmt, sql, migrationBlock); err != nil {
				return err
			}
		default:
			if err := w.walk(root, mode); err != nil {
				return err
			}
			if mode == migrationFile {
				w.note(stmt.Stmt)
			}
		}
	}
	if mode == migrationFile {
		for _, name := range w.deferredCalls {
			if err := w.checkRoutineSequences(name); err != nil {
				return fmt.Errorf("cannot read SQL body: %w", err)
			}
		}
	}
	return nil
}

func statementSource(stmt *pg.RawStmt, sql string) string {
	end := len(sql)
	if stmt.StmtLen > 0 {
		end = int(stmt.StmtLocation + stmt.StmtLen)
	}
	return sql[stmt.StmtLocation:end]
}

func (w *writeReader) readBody(stmt *pg.RawStmt, sql string, mode sqlMode) error {
	err := catalogstore.WalkBody(stmt.Stmt, statementSource(stmt, sql),
		func(body string) error { return w.readSQL(body, mode) },
		func(body protoreflect.Message) error { return w.walk(body, mode) })
	if err != nil {
		return w.report(stmt.Stmt, fmt.Errorf("cannot read SQL body: %w", err))
	}
	return nil
}

// Match statement targets rather than every RangeVar: a SELECT source or foreign-key
// reference is not a write. Recurse into expressions and CTEs for nested statements.
func (w *writeReader) walk(tree protoreflect.Message, mode sqlMode) error {
	return sqltree.Walk(tree, func(node protoreflect.Message) error { return w.visit(node.Interface(), mode) })
}

func (w *writeReader) visit(node protoreflect.ProtoMessage, mode sqlMode) error {
	if mode == storedBody {
		if err := sqltree.CheckStoredStatement(node); err != nil {
			return w.report(node, err)
		}
	}
	return w.report(node, w.checkNode(node, mode))
}

func ruleError(_ protoreflect.ProtoMessage, err error) error {
	return err
}

func (w *writeReader) checkNode(node protoreflect.ProtoMessage, mode sqlMode) error {
	switch n := node.(type) {
	case *pg.DropOwnedStmt, *pg.ReassignOwnedStmt:
		return fmt.Errorf("DROP OWNED and REASSIGN OWNED have no statically readable targets")
	case *pg.CreateStmt:
		return w.createTable(n)
	case *pg.CreateForeignTableStmt:
		return w.createTable(n.BaseStmt)
	case *pg.CreateTableAsStmt:
		return w.createTableAs(n)
	case *pg.CreateSchemaStmt:
		return w.createSchema(n)
	case *pg.CreateExtensionStmt:
		return w.createExtension(n)
	case *pg.AlterExtensionStmt:
		return w.platformChange("alter", "extension", n.Extname)
	case *pg.CreateEventTrigStmt:
		return w.platformChange("create", "event trigger", n.Trigname)
	case *pg.AlterEventTrigStmt:
		return w.platformChange("alter", "event trigger", n.Trigname)
	case *pg.AlterDefaultPrivilegesStmt:
		return nil // The nested GrantStmt checks cascade and the platform owner.
	case *pg.CreatePublicationStmt:
		return w.publication(n.Pubname, n.ForAllTables, n.Pubobjects)
	case *pg.AlterPublicationStmt:
		return w.publication(n.Pubname, n.ForAllTables, n.Pubobjects)
	case *pg.CreateDomainStmt:
		return w.changeListed("create", pg.ObjectType_OBJECT_DOMAIN, qualifiedName(n.Domainname), true)
	case *pg.CreateEnumStmt:
		return w.changeListed("create", pg.ObjectType_OBJECT_TYPE, qualifiedName(n.TypeName), true)
	case *pg.CreateRangeStmt:
		return w.changeListed("create", pg.ObjectType_OBJECT_TYPE, qualifiedName(n.TypeName), true)
	case *pg.CompositeTypeStmt:
		return w.changeListed("create", pg.ObjectType_OBJECT_TYPE, relationOf(n.Typevar), true)
	case *pg.DefineStmt:
		return w.define(n)
	case *pg.AlterTypeStmt:
		return w.changeListed("alter", pg.ObjectType_OBJECT_TYPE, qualifiedName(n.TypeName), false)
	case *pg.AlterEnumStmt:
		return w.changeListed("alter", pg.ObjectType_OBJECT_TYPE, qualifiedName(n.TypeName), false)
	case *pg.AlterDomainStmt:
		return w.alterDomain(n)
	case *pg.IntoClause:
		return w.createInto(n)
	case *pg.ViewStmt:
		return w.createView(n)
	case *pg.TruncateStmt:
		return w.truncate(n)
	case *pg.AlterTableStmt:
		return w.alterTable(n)
	case *pg.IndexStmt:
		return w.createIndex(n)
	case *pg.CreateSeqStmt:
		return w.createSequence(n)
	case *pg.AlterSeqStmt:
		return w.alterSequence(n)
	case *pg.CreateFunctionStmt:
		return w.createFunction(n)
	case *pg.AlterFunctionStmt:
		return w.functionChange("alter", n.Func)
	case *pg.CreateTrigStmt:
		return w.createTrigger(n)
	case *pg.RuleStmt:
		return w.write(n.Relation)
	case *pg.CreateStatsStmt:
		return w.createStatistics(n)
	case *pg.CreatePolicyStmt:
		return w.tableChange("create", "policy", relation{name: n.PolicyName}, relationOf(n.Table))
	case *pg.AlterPolicyStmt:
		return w.tableChange("alter", "policy", relation{name: n.PolicyName}, relationOf(n.Table))
	case *pg.RefreshMatViewStmt:
		return w.changeListed("refresh", pg.ObjectType_OBJECT_MATVIEW, relationOf(n.Relation), false)
	case *pg.GrantStmt:
		return w.grant(n)
	case *pg.AlterTableMoveAllStmt:
		return fmt.Errorf("cannot attribute ALTER %s ALL IN TABLESPACE %q to one owner", objectKind(n.Objtype), n.OrigTablespacename)
	case *pg.ReindexStmt:
		return w.reindex(n)
	case *pg.ClusterStmt:
		return w.cluster(n)
	case *pg.RenameStmt:
		return w.rename(n)
	case *pg.AlterObjectSchemaStmt:
		return w.setSchema(n)
	case *pg.AlterOwnerStmt:
		return w.alterObject("alter owner of", n.ObjectType, n.Relation, n.Object)
	case *pg.AlterObjectDependsStmt:
		return w.alterObject("alter extension dependency of", n.ObjectType, n.Relation, n.Object)
	case *pg.AlterExtensionContentsStmt:
		return w.alterExtensionContents(n)
	case *pg.DropStmt:
		return w.drop(n)
	case *pg.CommentStmt:
		return w.namedChange("comment on", n.Objtype, n.Object)
	case *pg.SecLabelStmt:
		return w.namedChange("set security label on", n.Objtype, n.Object)
	case *pg.FuncCall:
		return w.call(n, mode)
	case *pg.ExecuteStmt, *pg.CallStmt, *pg.DoStmt:
		return fmt.Errorf("cannot read the body executed by %s", sqltree.StatementKind(node))
	}
	if sqltree.IsStoredStatement(node) {
		return w.writeTargets(node)
	}
	if kind := sqltree.StatementKind(node); kind != "" {
		return fmt.Errorf("statement kind %s has no rule", kind)
	}
	return nil
}

func (w *writeReader) call(fn *pg.FuncCall, mode sqlMode) error {
	name, ok := sqltree.CallName(fn)
	if !ok {
		return fmt.Errorf("unreadable SQL function name")
	}
	if targetKind := sqltree.ObjectCall(name); targetKind != pg.ObjectType_OBJECT_TYPE_UNDEFINED {
		return w.changeRelationArgument(name.Name, targetKind, fn)
	}
	// Relation-changing builtins have already taken precedence over public names.
	kind, writes, builtin := sqltree.ResolveFunction(name, w.functions, sqltree.LookupBuiltin, false)
	switch kind {
	case sqltree.CallUnresolved:
		if name.MayBePublic() && w.createdFunctions[relation{schema: "public", name: name.Name}] {
			return w.checkCalledRoutine(name, mode)
		}
		return fmt.Errorf("unresolved SQL function %s", name)
	case sqltree.CallRecorded:
		for _, table := range writes {
			if err := w.check(relation{schema: "public", name: table}, w.headSet.Records, false); err != nil {
				return err
			}
		}
		return w.checkCalledRoutine(name, mode)
	case sqltree.CallBuiltin:
		_, err := sqltree.BuiltinCallRule(builtin)
		return err
	}
	return nil
}

func (w *writeReader) checkCalledRoutine(name sqltree.FunctionName, mode sqlMode) error {
	if mode != storedBody {
		return w.checkRoutineSequences(name)
	}
	// A stored body can refer to a function declared later in the file.
	w.deferredCalls = append(w.deferredCalls, name)
	return nil
}

func (w *writeReader) changeRelationArgument(action string, kind pg.ObjectType, fn *pg.FuncCall) error {
	if target := catalogstore.RelationArgument(fn); target != nil {
		return w.objectChange(action+" on", kind, relationOf(target))
	}
	return fmt.Errorf("cannot attribute %s %s argument to one owner", action, objectKind(kind))
}

func functionObject(kind pg.ObjectType) bool {
	switch kind {
	case pg.ObjectType_OBJECT_FUNCTION, pg.ObjectType_OBJECT_PROCEDURE, pg.ObjectType_OBJECT_ROUTINE:
		return true
	}
	return false
}

func tableObject(kind pg.ObjectType) bool {
	switch kind {
	case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_FOREIGN_TABLE,
		pg.ObjectType_OBJECT_VIEW, pg.ObjectType_OBJECT_MATVIEW:
		return true
	}
	return false
}

func tableMember(kind pg.ObjectType) bool {
	switch kind {
	case pg.ObjectType_OBJECT_COLUMN, pg.ObjectType_OBJECT_POLICY,
		pg.ObjectType_OBJECT_RULE, pg.ObjectType_OBJECT_TRIGGER,
		pg.ObjectType_OBJECT_TABCONSTRAINT:
		return true
	}
	return false
}

func objectRelation(node *pg.Node, member bool) relation {
	parts := node.GetList().GetItems()
	if member && len(parts) > 0 {
		parts = parts[:len(parts)-1]
	}
	return qualifiedName(parts)
}

func memberTarget(node *pg.Node) (relation, relation) {
	parts := node.GetList().GetItems()
	if len(parts) == 0 {
		return relation{}, relation{}
	}
	return qualifiedName(parts[:len(parts)-1]), relation{name: parts[len(parts)-1].GetString_().GetSval()}
}

func qualifiedName(parts []*pg.Node) relation {
	rel := relation{schema: "public"}
	switch len(parts) {
	case 3:
		rel.catalog = parts[0].GetString_().GetSval()
		parts = parts[1:]
		fallthrough
	case 2:
		rel.schema = parts[0].GetString_().GetSval()
		parts = parts[1:]
		fallthrough
	case 1:
		rel.name = parts[0].GetString_().GetSval()
	}
	return rel
}

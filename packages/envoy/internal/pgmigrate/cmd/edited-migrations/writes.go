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
	// created holds, by registryKind, each relation, free sequence, type or domain that this migration
	// created or gave a new name and has not dropped or renamed since: a table or a view under the kind
	// of the statement that created it. Each is the migration owner's. createdFunctions holds the
	// functions of the same kind, by name, with the input argument types of each overload. Both are
	// state of one added file: the next file starts with none.
	created          map[tableObjectName]bool
	createdFunctions map[relation]map[string]bool
	// defined holds, by name, the input argument types of each public function overload that the pull
	// request's added migrations, admitted ones too, create, replace, rename a function to or move into
	// public. Every added file reads the same set.
	defined  map[string]map[string]bool
	history  objectHistories
	triggers map[triggerKey]relation
}

type ownerJudge interface {
	check(relation) error
	createRelation(action string, kind pg.ObjectType, name relation, ifNotExists bool) (bool, error)
	checkOwner(action, kind string, object relation, owner string) error
	checkRoutineSequences(sqltree.FunctionName) error
	objectChange(string, pg.ObjectType, relation) error
	liveObject(pg.ObjectType, relation) bool
	checkChildren(action, kind string, object, parent relation, partitionsOnly bool) error
}

type migrationJudge struct{ *ownership }

// check checks a write to, an alter, a rename or a drop of the table rel.
func (w migrationJudge) check(rel relation) error {
	if rel.name == "" {
		return fmt.Errorf("cannot read the statement's table target")
	}
	switch owner := w.relationOwner(rel); {
	case owner.kind == pg.ObjectType_OBJECT_TABLE:
		return w.checkOwner("write or alter", "table", rel, owner.owner)
	case owner.kind != 0:
		// A write to a view runs rules and INSTEAD OF triggers whose writes the check does not read,
		// and a statement that renames or drops a table cannot name a view or a sequence.
		return fmt.Errorf("cannot attribute write or alter %s %q to one owner: it is not a table", objectKind(owner.kind), rel)
	case rel.catalog != "":
		return w.checkOwner("write or alter", "table", rel, "")
	}
	return fmt.Errorf("table %q has no owner record and is not created by this migration", rel)
}

// createRelation checks a statement that creates a relation of kind (a table, a view, a materialized
// view or a sequence) named name, or gives a relation that name. A name that a relation already
// holds stays that relation's: the relation of the same kind that ownerOf reads, else the relation
// that relationOwner reads, else an index or a sequence that the history holds live. With IF NOT
// EXISTS, the statement leaves that relation as it is and is judged as a change of it. Without, it
// may re-create or replace a relation of the same kind, which only that relation's owner may do, and
// it cannot take the name of a relation of another kind. createRelation remembers the relation that
// the statement creates and reports whether it creates one.
func (w migrationJudge) createRelation(action string, kind pg.ObjectType, name relation, ifNotExists bool) (bool, error) {
	if name.name == "" {
		return false, fmt.Errorf("cannot read the statement's table target")
	}
	if name.catalog != "" {
		// A catalog-qualified name can be another name of any relation, so it names no new one.
		return false, listedDiagnostic(w.checkOwner(action, objectKind(kind), name, ""), kind)
	}
	held := relationOwnership{w.ownerOf(kind, name), registryKind(kind)}
	if held.owner == "" {
		held = w.relationOwner(name)
	}
	for _, object := range [...]pg.ObjectType{indexObject, sequenceObject} {
		if held.kind == 0 && w.liveObject(object, name) {
			held.kind = object
		}
	}
	switch {
	case held.kind == 0:
	case ifNotExists:
		return false, w.changeHeld("create if not exists", name, held)
	case held.kind != registryKind(kind):
		return false, fmt.Errorf("cannot %s %s %q: %s %q holds the name", action, objectKind(kind), name, objectKind(held.kind), name)
	default:
		if err := w.changeHeld(action, name, held); err != nil {
			return false, err
		}
	}
	w.remember(kind, name)
	return true, nil
}

// changeHeld checks a change of the relation held, which holds name: by the owner that this
// migration, the records or the owner files give it, or, for an index or a sequence that only the
// history holds, by the owner of the relation that the history binds it to.
func (w migrationJudge) changeHeld(action string, name relation, held relationOwnership) error {
	if held.owner == "" {
		return w.objectChange(action, held.kind, name)
	}
	return listedDiagnostic(w.checkOwner(action, objectKind(held.kind), name, held.owner), held.kind)
}

// relationOwnership is the owner of a relation and the relation's kind.
type relationOwnership struct {
	owner string
	kind  pg.ObjectType // OBJECT_TABLE, OBJECT_VIEW, OBJECT_MATVIEW or OBJECT_SEQUENCE; zero for no known relation.
}

// relationKinds are the kinds of relation that this migration remembers and the records and owner
// files name, in the order in which a statement that does not say its target's kind reads them.
var relationKinds = [...]pg.ObjectType{pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_VIEW, sequenceObject}

// relationOwner reads the owner and the kind of a relation that a statement names without saying
// its kind, as a write, ALTER TABLE, GRANT and COMMENT ON TABLE do. A relation that this migration
// created is its owner's, of the kind of the statement that created it. Any other name is a table
// where a record names it, else a view where an owner file lists it, else a free sequence where an
// owner file lists it, each read at the head and then at the base. A catalog-qualified name can be
// another name of any relation, so it has no owner.
func (w *ownership) relationOwner(rel relation) relationOwnership {
	if rel.name == "" || rel.catalog != "" {
		return relationOwnership{}
	}
	for _, kind := range relationKinds {
		if w.created[tableObjectName{kind, rel}] {
			return relationOwnership{w.owner, kind}
		}
	}
	for _, kind := range relationKinds {
		if owner := w.declared(kind, rel); owner != "" {
			return relationOwnership{owner, kind}
		}
	}
	return relationOwnership{}
}

// relationOwnerAs reads the owner of a relation that a statement names as kind. A view, a
// materialized view or a sequence has the owner of an object of that kind and name; a table, a kind
// that ALTER TABLE, GRANT and COMMENT ON TABLE also take for another relation, is read as
// relationOwner reads it.
func (w *ownership) relationOwnerAs(kind pg.ObjectType, rel relation) relationOwnership {
	if !viewObject(kind) && kind != sequenceObject {
		return w.relationOwner(rel)
	}
	if owner := w.ownerOf(kind, rel); owner != "" {
		return relationOwnership{owner, kind}
	}
	return relationOwnership{}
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

// tableChange checks a change to object, which is the relation table or a member of it.
func (w *writeReader) tableChange(action, kind string, object, table relation) error {
	return w.checkRelation(action, kind, object, table, w.relationOwner(table))
}

// relationChange checks a change to the relation name, which the statement names as kind.
func (w *writeReader) relationChange(action string, kind pg.ObjectType, name relation) error {
	return w.checkRelation(action, objectKind(kind), name, name, w.relationOwnerAs(kind, name))
}

// checkRelation refuses a change to object unless the migration's owner owns table, the relation that
// object is or belongs to; owner is the owner and the kind read for table. A refusal names a relation
// by its kind.
func (w *writeReader) checkRelation(action, kind string, object, table relation, owner relationOwnership) error {
	if object == table && owner.kind != 0 {
		kind = objectKind(owner.kind)
	}
	return relationDiagnostic(w.checkOwner(action, kind, object, owner.owner), object, table, owner.kind)
}

// relationDiagnostic names the relation, of the given kind, that holds the object a refusal names.
func relationDiagnostic(err error, object, table relation, kind pg.ObjectType) error {
	if err != nil && table.name != "" && object != table {
		err = fmt.Errorf("%w (on %s %q)", err, objectKind(kind), table)
	}
	return listedDiagnostic(err, kind)
}

// objectKind labels an object kind in a diagnostic.
func objectKind(kind pg.ObjectType) string {
	switch kind {
	case indexObject:
		return "index"
	case sequenceObject:
		return "sequence"
	case pg.ObjectType_OBJECT_VIEW:
		return "view"
	case pg.ObjectType_OBJECT_MATVIEW:
		return "materialized view"
	case pg.ObjectType_OBJECT_TYPE:
		return "type"
	case pg.ObjectType_OBJECT_DOMAIN:
		return "domain"
	case pg.ObjectType_OBJECT_COLUMN:
		return "column"
	case pg.ObjectType_OBJECT_TABCONSTRAINT:
		return "constraint"
	case pg.ObjectType_OBJECT_TRIGGER:
		return "trigger"
	case pg.ObjectType_OBJECT_RULE:
		return "rule"
	case pg.ObjectType_OBJECT_POLICY:
		return "policy"
	case pg.ObjectType_OBJECT_FUNCTION, pg.ObjectType_OBJECT_PROCEDURE, pg.ObjectType_OBJECT_ROUTINE:
		return "function"
	default:
		return "table"
	}
}

// objectChange checks a change to an index or a sequence. A sequence that an owner file lists, or
// that this migration created free of an OWNED BY column, has the owner of its name; any other index
// or sequence belongs to the relation that each history binds it to.
func (w migrationJudge) objectChange(action string, kind pg.ObjectType, object relation) error {
	kindName := objectKind(kind)
	if kind == sequenceObject {
		if owner := w.ownerOf(sequenceObject, object); owner != "" {
			return listedDiagnostic(w.checkOwner(action, kindName, object, owner), kind)
		}
	}
	key := tableObjectName{kind, object}
	before := w.history.base.tables[w.history.base.objects[key].table]
	after := w.history.head.tables[w.history.head.objects[key].table]
	oldOwner, newOwner := w.historyOwner(before), w.historyOwner(after)
	if oldOwner.owner == newOwner.owner && (before.name == after.name || newOwner.owner == w.owner) {
		return relationDiagnostic(w.checkOwner(action, kindName, object, newOwner.owner), object, after.name, newOwner.kind)
	}
	if oldOwner.owner == newOwner.owner {
		return fmt.Errorf("%w (on table %q in the base history and %q in the head history)",
			w.checkOwner(action, kindName, object, newOwner.owner), before.name, after.name)
	}
	return fmt.Errorf("cannot attribute %s %s %q to one owner: base and head bindings disagree (base table %q, owner %q; head table %q, owner %q)",
		action, kindName, object, before.name, oldOwner.owner, after.name, newOwner.owner)
}

// historyOwner reads the owner of a relation that a history holds as the relation of a member, by
// the kind of the statement that created it, as relationOwnerAs reads it; a relation whose creation
// the history does not hold is read as relationOwner reads it. It reads the owner of the relation's
// name, else of the public name that a move out of public kept.
func (w migrationJudge) historyOwner(table historyTable) relationOwnership {
	if owner := w.relationOwnerAs(table.kind, table.name); owner.owner != "" {
		return owner
	}
	return w.relationOwnerAs(table.kind, table.publicName)
}

func (w migrationJudge) liveObject(kind pg.ObjectType, name relation) bool {
	key := tableObjectName{kind, name}
	return w.history.base.objects[key].live || w.history.head.objects[key].live
}

// partitionsOnly limits the check to declarative partitions, not ordinary inheritance.
func (w migrationJudge) checkChildren(action, kind string, object, parent relation, partitionsOnly bool) error {
	for _, history := range [2]*objectHistory{w.history.base, w.history.head} {
		root := history.names[parent]
		if !history.tables[root].known() {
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
				if !child.known() {
					return fmt.Errorf("cannot attribute %s %s %q: cannot read partition %q of table %q", action, kind, object, child.name, parent)
				}
				owner := w.historyOwner(child)
				if err := relationDiagnostic(w.checkOwner(action, kind, object, owner.owner), object, child.name, owner.kind); err != nil {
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

func (w *writeReader) triggerChange(action string, trigger, table, function relation) error {
	owner := w.relationOwner(table)
	// A trigger on a table runs its function, so the function's owner may change it. A view's INSTEAD
	// OF trigger makes the view's writes, which belong to the view's owner. A catalog-qualified name
	// can name any table.
	if !viewObject(owner.kind) && table.catalog == "" && w.ownerOf(pg.ObjectType_OBJECT_FUNCTION, function) == w.owner {
		return nil
	}
	return w.checkRelation(action, "trigger", trigger, table, owner)
}

type triggerKey struct {
	table relation
	name  string
}

// priorTrigger returns the function of the trigger that a replace or a drop of trigger on table
// finds: one that this migration created, else the one that the base's record of the table lists, or
// the head's for a table that the base does not record.
func (w *writeReader) priorTrigger(table, trigger relation) relation {
	if function, ok := w.triggers[triggerKey{table, trigger.name}]; ok {
		return function
	}
	if table.catalog == "" && table.schema == "public" {
		records := w.baseSet.Records
		if _, ok := records[table.name]; !ok {
			records = w.headSet.Records
		}
		for _, t := range records[table.name].Triggers {
			if t.Name == trigger.name {
				return relation{schema: "public", name: t.Function}
			}
		}
	}
	return relation{}
}

func (w *writeReader) note(stmt *pg.RawStmt, sql string) {
	applyStatement(stmt, sql, w.history.base, w.history.head)
	switch n := stmt.Stmt.Node.(type) {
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
	return w.check(relationOf(rel))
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
				w.note(stmt, sql)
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
				w.note(stmt, sql)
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
	node := tree.Interface()
	if err := w.visit(node, mode); err != nil {
		return err
	}
	var skip protoreflect.Name
	if _, ok := node.(*pg.CreateTableAsStmt); ok {
		skip = "into" // createTableAs checks the relation that the IntoClause names.
	}
	return sqltree.WalkChildren(tree, skip, func(child protoreflect.Message) error { return w.walk(child, mode) })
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
		return w.createRule(n)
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
	kind, writes, builtin := sqltree.ResolveFunction(name, w.functions, sqltree.LookupBuiltin)
	switch kind {
	case sqltree.CallUnresolved:
		if w.createdFunction(name) {
			return w.checkCalledRoutine(name, mode)
		}
		return fmt.Errorf("unresolved SQL function %s", name)
	case sqltree.CallRecorded:
		for _, table := range writes {
			if err := w.check(relation{schema: "public", name: table}); err != nil {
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
	if target := sqltree.RelationArgument(fn); target != nil {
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

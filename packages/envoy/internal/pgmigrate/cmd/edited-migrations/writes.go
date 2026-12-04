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
	functions map[string][]string
	report    func(protoreflect.ProtoMessage, error) error
}

type ownership struct {
	owner                        string
	base, head                   map[string]tables.Record
	baseFunctions, headFunctions map[string]string
	created                      map[relation]bool
	createdFunctions             map[relation]bool
	createdTypes                 map[relation]bool
	history                      objectHistories
	writableHistory              bool
	triggers                     map[triggerKey]relation
}

type ownerJudge interface {
	check(relation, map[string]tables.Record, bool) error
	checkOwner(action, kind string, object relation, owner string) error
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
	return w.checkTableOwner(action, kind, object, table, w.tableOwner(table, w.head))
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
	before := w.history.base.tables[w.history.base.objects[key].table]
	after := w.history.head.tables[w.history.head.objects[key].table]
	oldOwner := w.historyOwner(before, w.base, w.head)
	newOwner := w.historyOwner(after, w.head, w.base)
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
		first, second := w.base, w.head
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
		if owner := w.baseFunctions[name.name]; owner != "" {
			return owner
		}
		if owner := w.headFunctions[name.name]; owner != "" {
			return owner
		}
	}
	if w.createdFunctions[name] {
		return w.owner
	}
	return ""
}

func (w *writeReader) triggerChange(action string, trigger, table, function relation, records map[string]tables.Record) error {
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
	records := w.base
	if table.catalog == "" && table.schema == "public" {
		if _, ok := records[table.name]; !ok {
			records = w.head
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
	if changesHistory(stmt) {
		if !w.writableHistory {
			base, head := w.history.base, w.history.head
			w.history.base = base.clone()
			w.history.head = w.history.base
			if head != base {
				w.history.head = head.clone()
			}
			w.writableHistory = true
		}
		w.history.base.apply(stmt)
		if w.history.head != w.history.base {
			w.history.head.apply(stmt)
		}
	}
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
	return w.check(relationOf(rel), w.head, false)
}

func (w *writeReader) readSQL(sql string) error {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return fmt.Errorf("parse SQL: %w", err)
	}
	return w.readParsedSQL(sql, parsed, false)
}

func (w *writeReader) readParsedSQL(sql string, parsed *pg.ParseResult, track bool) error {
	for _, stmt := range parsed.Stmts {
		root := stmt.Stmt.ProtoReflect()
		if root.WhichOneof(root.Descriptor().Oneofs().Get(0)) == nil {
			return fmt.Errorf("statement kind <empty> has no rule")
		}
		if fn := stmt.Stmt.GetCreateFunctionStmt(); fn != nil {
			if err := w.visit(fn); err != nil {
				return err
			}
		}
		if do := stmt.Stmt.GetDoStmt(); do != nil {
			w.report(do, nil)
		}
		if stmt.Stmt.GetDoStmt() != nil || stmt.Stmt.GetCreateFunctionStmt() != nil {
			end := len(sql)
			if stmt.StmtLen > 0 {
				end = int(stmt.StmtLocation + stmt.StmtLen)
			}
			if err := catalogstore.WalkBody(stmt.Stmt, sql[stmt.StmtLocation:end], w.readSQL, w.walk); err != nil {
				if err := w.report(stmt.Stmt, fmt.Errorf("cannot read SQL body: %w", err)); err != nil {
					return err
				}
			}
			continue
		}
		if err := w.walk(stmt.Stmt.ProtoReflect()); err != nil {
			return err
		}
		if track {
			w.note(stmt.Stmt)
		}
	}
	return nil
}

// Match statement targets rather than every RangeVar: a SELECT source or foreign-key
// reference is not a write. Recurse into expressions and CTEs for nested statements.
func (w *writeReader) walk(tree protoreflect.Message) error {
	return sqltree.Walk(tree, func(node protoreflect.Message) error { return w.visit(node.Interface()) })
}

func (w *writeReader) visit(node protoreflect.ProtoMessage) error {
	return w.report(node, w.checkNode(node))
}

func ruleError(_ protoreflect.ProtoMessage, err error) error {
	return err
}

func (w *writeReader) checkNode(node protoreflect.ProtoMessage) error {
	targets, readable := sqltree.WriteTargets(node)
	if !readable {
		return fmt.Errorf("%s", sqltree.TruncateCascade)
	}
	for _, target := range targets {
		if err := w.write(target); err != nil {
			return err
		}
	}
	switch n := node.(type) {
	case *pg.SelectStmt, *pg.ReturnStmt, *pg.VariableSetStmt, *pg.VariableShowStmt, *pg.NotifyStmt, *pg.LockStmt:
		return nil
	case *pg.InsertStmt, *pg.UpdateStmt, *pg.DeleteStmt, *pg.MergeStmt, *pg.CopyStmt:
		return nil // WriteTargets above checks the written table; COPY TO writes none.
	case *pg.DropOwnedStmt, *pg.ReassignOwnedStmt:
		return fmt.Errorf("DROP OWNED and REASSIGN OWNED have no statically readable targets")
	case *pg.CreateStmt:
		return w.createTable(n)
	case *pg.CreateForeignTableStmt:
		return w.createTable(n.BaseStmt)
	case *pg.CreateTableAsStmt:
		return w.check(relationOf(n.Into.GetRel()), w.head, true)
	case *pg.CreateSchemaStmt:
		name := n.Schemaname
		if name == "" {
			name = n.Authrole.GetRolename()
		}
		if len(n.SchemaElts) != 0 {
			return fmt.Errorf("cannot attribute embedded statements in CREATE SCHEMA %q to one owner", name)
		}
		return w.platformChange("create", "schema", name)
	case *pg.CreateExtensionStmt:
		for _, option := range n.Options {
			if option.GetDefElem().GetDefname() == "cascade" {
				return fmt.Errorf("CREATE EXTENSION CASCADE has no statically readable targets")
			}
		}
		return w.platformChange("create", "extension", n.Extname)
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
		return w.typeChange("create", "domain", qualifiedName(n.Domainname), true)
	case *pg.CreateEnumStmt:
		return w.typeChange("create", "type", qualifiedName(n.TypeName), true)
	case *pg.CreateRangeStmt:
		return w.typeChange("create", "type", qualifiedName(n.TypeName), true)
	case *pg.CompositeTypeStmt:
		return w.typeChange("create", "type", relationOf(n.Typevar), true)
	case *pg.DefineStmt:
		if n.Kind == pg.ObjectType_OBJECT_TYPE {
			return w.typeChange("create", "type", qualifiedName(n.Defnames), true)
		}
		return noObjectRule("define", n.Kind)
	case *pg.AlterTypeStmt:
		return w.typeChange("alter", "type", qualifiedName(n.TypeName), false)
	case *pg.AlterEnumStmt:
		return w.typeChange("alter", "type", qualifiedName(n.TypeName), false)
	case *pg.AlterDomainStmt:
		if n.Behavior == pg.DropBehavior_DROP_CASCADE {
			return fmt.Errorf("ALTER DOMAIN CASCADE has no statically readable targets")
		}
		return w.typeChange("alter", "domain", qualifiedName(n.TypeName), false)
	case *pg.IntoClause:
		return w.check(relationOf(n.Rel), w.head, true)
	case *pg.ViewStmt:
		return w.check(relationOf(n.View), w.head, !n.Replace)
	case *pg.TruncateStmt:
		for _, target := range n.Relations {
			rv := target.GetRangeVar()
			if rv.GetInh() {
				table := relationOf(rv)
				if err := w.checkChildren("truncate", "table", table, table, false); err != nil {
					return err
				}
			}
		}
	case *pg.AlterTableStmt:
		return w.alterTable(n)
	case *pg.IndexStmt:
		table := relationOf(n.Relation)
		index := inSchema(table, n.Idxname)
		action, kind, target := "create", "index", index
		if index.name == "" {
			action, kind, target = "create index on", "table", table
		}
		if err := w.tableChange(action, kind, target, table); err != nil {
			return err
		}
		if n.IfNotExists && w.liveObject(indexObject, index) {
			if err := w.objectChange(action, indexObject, index); err != nil {
				return err
			}
		}
		if n.Relation.GetInh() {
			return w.checkChildren(action, kind, target, table, true)
		}
	case *pg.CreateSeqStmt:
		name := relationOf(n.Sequence)
		if w.liveObject(sequenceObject, name) {
			if err := w.objectChange("create", sequenceObject, name); err != nil {
				return err
			}
		}
		return w.tableChange("create", "sequence", name, ownedBy(n.Options))
	case *pg.AlterSeqStmt:
		name := relationOf(n.Sequence)
		if err := w.objectChange("alter", sequenceObject, name); err != nil {
			return err
		}
		if table := ownedBy(n.Options); table.name != "" {
			return w.tableChange("alter ownership of", "sequence", name, table)
		}
	case *pg.CreateFunctionStmt:
		name := qualifiedName(n.Funcname)
		owner := w.functionOwner(name)
		if owner == "" {
			if w.createdFunctions == nil {
				w.createdFunctions = make(map[relation]bool)
			}
			w.createdFunctions[name] = true
			owner = w.owner
		}
		action := "create"
		if n.Replace {
			action = "create or replace"
		}
		return w.checkOwner(action, "function", name, owner)
	case *pg.AlterFunctionStmt:
		return w.functionChange("alter", n.Func)
	case *pg.CreateTrigStmt:
		table, trigger := relationOf(n.Relation), relation{name: n.Trigname}
		action := "create"
		if n.Replace {
			action = "create or replace"
			if previous, records := w.priorTrigger(table, trigger); previous.name != "" {
				if err := w.triggerChange(action, trigger, table, previous, records); err != nil {
					return err
				}
			}
		}
		return w.triggerChange(action, trigger, table, qualifiedName(n.Funcname), w.head)
	case *pg.RuleStmt:
		return w.write(n.Relation)
	case *pg.CreateStatsStmt:
		if len(n.Relations) != 1 || n.Relations[0].GetRangeVar().GetRelname() == "" {
			return fmt.Errorf("cannot attribute CREATE STATISTICS to one owner: cannot read its table")
		}
		table := relationOf(n.Relations[0].GetRangeVar())
		name := qualifiedName(n.Defnames)
		if name.name == "" {
			return w.tableChange("create statistics on", "table", table, table)
		}
		return w.tableChange("create", "statistics", name, table)
	case *pg.CreatePolicyStmt:
		return w.tableChange("create", "policy", relation{name: n.PolicyName}, relationOf(n.Table))
	case *pg.AlterPolicyStmt:
		return w.tableChange("alter", "policy", relation{name: n.PolicyName}, relationOf(n.Table))
	case *pg.RefreshMatViewStmt:
		return w.write(n.Relation)
	case *pg.GrantStmt:
		return w.grant(n)
	case *pg.AlterTableMoveAllStmt:
		return fmt.Errorf("cannot attribute ALTER %s ALL IN TABLESPACE %q to one owner", objectKind(n.Objtype), n.OrigTablespacename)
	case *pg.ReindexStmt:
		name := relationOf(n.Relation)
		switch n.Kind {
		case pg.ReindexObjectType_REINDEX_OBJECT_INDEX:
			return w.objectChange("reindex", indexObject, name)
		case pg.ReindexObjectType_REINDEX_OBJECT_TABLE:
			return w.tableChange("reindex", "table", name, name)
		default:
			return fmt.Errorf("cannot attribute REINDEX of %q to one owner", n.Name)
		}
	case *pg.ClusterStmt:
		table := relationOf(n.Relation)
		return w.tableChange("cluster", "table", table, table)
	case *pg.RenameStmt:
		if n.RenameType == indexObject || n.RenameType == sequenceObject {
			return w.objectChange("rename", n.RenameType, relationOf(n.Relation))
		}
		if n.RenameType == pg.ObjectType_OBJECT_SCHEMA {
			return w.platformChange("rename", "schema", n.Subname)
		}
		if typeObject(n.RenameType) {
			from := nameTarget(n.Object)
			return w.moveType("rename", n.RenameType, from, inSchema(from, n.Newname))
		}
		if n.RelationType == pg.ObjectType_OBJECT_TYPE {
			return w.typeChange("rename attribute of", "type", relationOf(n.Relation), false)
		}
		if functionObject(n.RenameType) {
			return w.namedChange("rename", n.RenameType, n.Object)
		}
		if n.RenameType == pg.ObjectType_OBJECT_POLICY {
			return w.tableChange("rename", "policy", relation{name: n.Subname}, relationOf(n.Relation))
		}
		if n.Relation != nil && n.RelationType != pg.ObjectType_OBJECT_TYPE {
			if tableObject(n.RenameType) {
				rel := relationOf(n.Relation)
				if err := w.check(rel, w.base, false); err != nil {
					return err
				}
				rel.name = n.Newname
				return w.check(rel, w.head, true)
			}
			return w.write(n.Relation)
		}
		return w.namedChange("rename", n.RenameType, n.Object)
	case *pg.AlterObjectSchemaStmt:
		if typeObject(n.ObjectType) {
			from := nameTarget(n.Object)
			to := from
			to.schema = n.Newschema
			return w.moveType("set schema of", n.ObjectType, from, to)
		}
		if tableObject(n.ObjectType) {
			rel := relationOf(n.Relation)
			if err := w.check(rel, w.base, false); err != nil {
				return err
			}
			rel.schema = n.Newschema
			return w.check(rel, w.head, true)
		}
		return w.alterObject("set schema of", n.ObjectType, n.Relation, n.Object)
	case *pg.AlterOwnerStmt:
		return w.alterObject("alter owner of", n.ObjectType, n.Relation, n.Object)
	case *pg.AlterObjectDependsStmt:
		return w.alterObject("alter extension dependency of", n.ObjectType, n.Relation, n.Object)
	case *pg.AlterExtensionContentsStmt:
		if err := w.platformChange("alter", "extension", n.Extname); err != nil {
			return err
		}
		return w.namedChange("alter extension membership of", n.Objtype, n.Object)
	case *pg.DropStmt:
		if n.Behavior == pg.DropBehavior_DROP_CASCADE {
			return fmt.Errorf("DROP %s CASCADE has no statically readable targets", n.RemoveType)
		}
		for _, target := range n.Objects {
			var err error
			switch {
			case tableObject(n.RemoveType):
				table := objectRelation(target, false)
				err = w.check(table, w.base, false)
				if err == nil && n.RemoveType == pg.ObjectType_OBJECT_TABLE {
					err = w.checkChildren("drop", "table", table, table, true)
				}
			case n.RemoveType == pg.ObjectType_OBJECT_TRIGGER:
				table, trigger := memberTarget(target)
				function, records := w.priorTrigger(table, trigger)
				err = w.triggerChange("drop", trigger, table, function, records)
			default:
				err = w.namedChange("drop", n.RemoveType, target)
			}
			if err != nil {
				return err
			}
		}
	case *pg.CommentStmt:
		return w.namedChange("comment on", n.Objtype, n.Object)
	case *pg.SecLabelStmt:
		return w.namedChange("set security label on", n.Objtype, n.Object)
	case *pg.FuncCall:
		return w.call(n)
	case *pg.ExecuteStmt, *pg.CallStmt, *pg.DoStmt:
		return fmt.Errorf("cannot read the body executed by %s", sqltree.StatementKind(node))
	default:
		if kind := sqltree.StatementKind(node); kind != "" {
			return fmt.Errorf("statement kind %s has no rule", kind)
		}
	}
	return nil
}

func (w *writeReader) alterObject(action string, kind pg.ObjectType, target *pg.RangeVar, object *pg.Node) error {
	if target != nil {
		name := relationOf(target)
		switch {
		case kind == indexObject || kind == sequenceObject:
			return w.objectChange(action, kind, name)
		case tableObject(kind):
			return w.tableChange(action, "table", name, name)
		}
	}
	return w.namedChange(action, kind, object)
}

func (w *writeReader) namedChange(action string, kind pg.ObjectType, target *pg.Node) error {
	switch {
	case kind == indexObject || kind == sequenceObject:
		return w.objectChange(action, kind, objectRelation(target, false))
	case functionObject(kind):
		return w.functionChange(action, target.GetObjectWithArgs())
	case tableObject(kind):
		name := objectRelation(target, false)
		return w.tableChange(action, "table", name, name)
	case kind == pg.ObjectType_OBJECT_POLICY:
		table, policy := memberTarget(target)
		return w.tableChange(action, "policy", policy, table)
	case tableMember(kind):
		table := objectRelation(target, true)
		return w.tableChange(action, "table", table, table)
	case typeObject(kind):
		return w.typeChange(action, typeName(kind), nameTarget(target), false)
	case platformObject(kind):
		return w.platformChange(action, platformKind(kind), nameTarget(target).name)
	}
	return noObjectRule(action, kind)
}

func (w *writeReader) functionChange(action string, target *pg.ObjectWithArgs) error {
	name := qualifiedName(target.GetObjname())
	return w.checkOwner(action, "function", name, w.functionOwner(name))
}

func (w *writeReader) grant(n *pg.GrantStmt) error {
	if n.Behavior == pg.DropBehavior_DROP_CASCADE {
		return fmt.Errorf("REVOKE CASCADE has no statically readable targets")
	}
	if n.Targtype == pg.GrantTargetType_ACL_TARGET_DEFAULTS {
		return w.platformChange("alter", "default privileges", "default privileges")
	}
	kind := n.Objtype
	action := "grant on"
	if !n.IsGrant {
		action = "revoke on"
	}
	for _, target := range n.Objects {
		if n.Targtype != pg.GrantTargetType_ACL_TARGET_OBJECT {
			return fmt.Errorf("cannot attribute %s all objects in schema %q to one owner", action, target.GetString_().GetSval())
		}
		if rel := target.GetRangeVar(); rel != nil {
			if err := w.alterObject(action, kind, rel, nil); err != nil {
				return err
			}
		} else if err := w.namedChange(action, kind, target); err != nil {
			return err
		}
	}
	return nil
}

func (w *writeReader) call(fn *pg.FuncCall) error {
	name, writes, kind, builtin := sqltree.ResolveCall(fn, w.functions)
	if objectKind := sqltree.ObjectCall(name); objectKind != pg.ObjectType_OBJECT_TYPE_UNDEFINED {
		return w.changeRelationArgument(name.Name, objectKind, fn)
	}
	switch kind {
	case sqltree.CallUnreadable:
		return fmt.Errorf("unreadable SQL function name")
	case sqltree.CallUnresolved:
		return fmt.Errorf("unresolved SQL function %s", name)
	case sqltree.CallRecorded:
		for _, table := range writes {
			if err := w.check(relation{schema: "public", name: table}, w.head, false); err != nil {
				return err
			}
		}
	case sqltree.CallBuiltin:
		_, err := sqltree.BuiltinCallRule(builtin)
		return err
	}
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

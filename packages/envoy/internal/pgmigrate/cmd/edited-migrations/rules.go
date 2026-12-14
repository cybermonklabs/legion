package main

import (
	"fmt"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	"google.golang.org/protobuf/proto"
)

func (w *writeReader) createTable(n *pg.CreateStmt) error {
	for _, parent := range n.InhRelations {
		if err := w.write(parent.GetRangeVar()); err != nil {
			return err
		}
	}
	_, err := w.createRelation("create", pg.ObjectType_OBJECT_TABLE, relationOf(n.Relation), ifNotExistsMode(n.IfNotExists), temporary(n.Relation))
	return err
}

// temporary reports whether rel names a temporary relation, which PostgreSQL creates in the
// session's temporary schema.
func temporary(rel *pg.RangeVar) bool { return rel.GetRelpersistence() == "t" }

func (w *writeReader) alterTable(n *pg.AlterTableStmt) error {
	table := relationOf(n.Relation)
	rowSecurity := false
	recurse := false
	for _, node := range n.Cmds {
		cmd := node.GetAlterTableCmd()
		if cmd.GetBehavior() == pg.DropBehavior_DROP_CASCADE {
			return fmt.Errorf("ALTER TABLE %s CASCADE has no statically readable targets", cmd.GetSubtype())
		}
		switch cmd.GetSubtype() {
		case pg.AlterTableType_AT_AddColumn, pg.AlterTableType_AT_DropColumn,
			pg.AlterTableType_AT_AlterColumnType, pg.AlterTableType_AT_ColumnDefault,
			pg.AlterTableType_AT_DropNotNull, pg.AlterTableType_AT_SetNotNull,
			pg.AlterTableType_AT_SetExpression, pg.AlterTableType_AT_DropExpression,
			pg.AlterTableType_AT_SetStatistics, pg.AlterTableType_AT_SetStorage,
			pg.AlterTableType_AT_AddConstraint, pg.AlterTableType_AT_AlterConstraint,
			pg.AlterTableType_AT_ValidateConstraint, pg.AlterTableType_AT_DropConstraint,
			pg.AlterTableType_AT_AddIdentity, pg.AlterTableType_AT_SetIdentity, pg.AlterTableType_AT_DropIdentity,
			pg.AlterTableType_AT_EnableTrig, pg.AlterTableType_AT_EnableAlwaysTrig,
			pg.AlterTableType_AT_EnableReplicaTrig, pg.AlterTableType_AT_DisableTrig,
			pg.AlterTableType_AT_EnableTrigAll, pg.AlterTableType_AT_DisableTrigAll,
			pg.AlterTableType_AT_EnableTrigUser, pg.AlterTableType_AT_DisableTrigUser:
			recurse = true
		case pg.AlterTableType_AT_SetOptions, pg.AlterTableType_AT_ResetOptions, pg.AlterTableType_AT_SetCompression,
			pg.AlterTableType_AT_AddIndexConstraint, pg.AlterTableType_AT_ChangeOwner,
			pg.AlterTableType_AT_ClusterOn, pg.AlterTableType_AT_DropCluster,
			pg.AlterTableType_AT_SetLogged, pg.AlterTableType_AT_SetUnLogged, pg.AlterTableType_AT_SetAccessMethod,
			pg.AlterTableType_AT_SetTableSpace, pg.AlterTableType_AT_SetRelOptions, pg.AlterTableType_AT_ResetRelOptions,
			pg.AlterTableType_AT_EnableRule, pg.AlterTableType_AT_EnableAlwaysRule,
			pg.AlterTableType_AT_EnableReplicaRule, pg.AlterTableType_AT_DisableRule, pg.AlterTableType_AT_ReplicaIdentity:
			// These subcommands change only the named relation.
		case pg.AlterTableType_AT_AddInherit, pg.AlterTableType_AT_DropInherit:
			if err := w.write(cmd.Def.GetRangeVar()); err != nil {
				return err
			}
		case pg.AlterTableType_AT_AttachPartition, pg.AlterTableType_AT_DetachPartition, pg.AlterTableType_AT_DetachPartitionFinalize:
			part := cmd.Def.GetPartitionCmd().GetName()
			if n.Objtype == indexObject {
				if err := w.objectChange("attach partition to", indexObject, relationOf(part)); err != nil {
					return err
				}
			} else if err := w.write(part); err != nil {
				return err
			}
		case pg.AlterTableType_AT_EnableRowSecurity, pg.AlterTableType_AT_DisableRowSecurity,
			pg.AlterTableType_AT_ForceRowSecurity, pg.AlterTableType_AT_NoForceRowSecurity:
			rowSecurity = true
		default:
			return fmt.Errorf("ALTER TABLE subtype %s has no rule", cmd.GetSubtype())
		}
	}
	action := "alter"
	if rowSecurity {
		action = "alter row-level security on"
	}
	switch {
	case n.Objtype == indexObject || n.Objtype == sequenceObject:
		return w.objectChange(action, n.Objtype, table)
	case typeObject(n.Objtype):
		return w.changeListed(action, n.Objtype, table, false)
	case tableObject(n.Objtype):
		if table.catalog != "" {
			return w.checkOwner(action, objectKind(n.Objtype), table, "")
		}
		o, err := w.catalog.relation(table, n.Objtype)
		if err != nil {
			return err
		}
		err = w.checkRelation(action, objectKind(n.Objtype), table, table, o)
		if err == nil && recurse && o.kind == pg.ObjectType_OBJECT_TABLE && n.Relation.GetInh() {
			err = w.checkChildren("alter", "table", table, table, false)
		}
		return err
	default:
		return noObjectRule(action, n.Objtype)
	}
}

// publication checks a publication of named tables, which belongs to their owner: the rule
// attributes the publication's own row to the file's owner.
func (w *writeReader) publication(name string, all bool, objects []*pg.Node) error {
	if all || len(objects) == 0 {
		return fmt.Errorf("cannot attribute publication %q to named tables", name)
	}
	for _, object := range objects {
		spec := object.GetPublicationObjSpec()
		kind := spec.GetPubobjtype()
		if kind != pg.PublicationObjSpecType_PUBLICATIONOBJ_TABLE && kind != pg.PublicationObjSpecType_PUBLICATIONOBJ_CONTINUATION {
			return fmt.Errorf("cannot attribute publication %q to named tables: %s", name, kind)
		}
		var table relation
		if rel := spec.GetPubtable().GetRelation(); rel != nil {
			table = relationOf(rel)
		} else if kind == pg.PublicationObjSpecType_PUBLICATIONOBJ_CONTINUATION && spec.GetName() != "" {
			table = relation{name: spec.GetName()}
		} else {
			return fmt.Errorf("cannot read table of publication %q", name)
		}
		if err := w.tableChange("change", "publication", relation{name: name}, table); err != nil {
			return err
		}
	}
	w.attribute(publicationKey(name))
	return nil
}

func (w *writeReader) platformChange(action, kind, name string) error {
	return w.checkOwner(action, kind, relation{name: name}, "platform")
}

func platformObject(kind pg.ObjectType) bool { return platformKind(kind) != "" }

func platformKind(kind pg.ObjectType) string {
	switch kind {
	case pg.ObjectType_OBJECT_SCHEMA:
		return "schema"
	case pg.ObjectType_OBJECT_EXTENSION:
		return "extension"
	case pg.ObjectType_OBJECT_EVENT_TRIGGER:
		return "event trigger"
	}
	return ""
}

func typeObject(kind pg.ObjectType) bool {
	return kind == pg.ObjectType_OBJECT_TYPE || kind == pg.ObjectType_OBJECT_DOMAIN
}

func nameTarget(target *pg.Node) relation {
	if name := target.GetString_().GetSval(); name != "" {
		return relation{name: name}
	}
	if names := target.GetTypeName().GetNames(); len(names) != 0 {
		return qualifiedName(names)
	}
	return objectRelation(target, false)
}

func noObjectRule(action string, kind pg.ObjectType) error {
	return fmt.Errorf("object kind %s has no rule for %s", kind, action)
}

func (w *writeReader) alterObject(action string, kind pg.ObjectType, target *pg.RangeVar, object *pg.Node) error {
	if target != nil {
		name := relationOf(target)
		switch {
		case kind == indexObject || kind == sequenceObject:
			return w.objectChange(action, kind, name)
		case tableObject(kind):
			return w.relationChange(action, kind, name)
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
		return w.relationChange(action, kind, objectRelation(target, false))
	case tableMember(kind):
		table, member := memberTarget(target)
		return w.tableChange(action, objectKind(kind), member, table)
	case typeObject(kind):
		return w.changeListed(action, kind, nameTarget(target), false)
	case platformObject(kind):
		return w.platformChange(action, platformKind(kind), nameTarget(target).name)
	}
	return noObjectRule(action, kind)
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

// writeTargets checks each table a write names and each table its rows reach: an UPDATE, a DELETE,
// and a MERGE that updates or deletes reach each inheritance child and partition of a table they
// name without ONLY, and an INSERT, a COPY FROM and a MERGE that inserts reach each partition of a
// partitioned table, where PostgreSQL routes their rows. Each table it reaches, and each table a
// foreign key's referential action carries its updates and deletes to (writtenTables), runs what
// its catalog holds for a write (judgeStored). A write also fires the triggers of the tables it
// reaches, cascades among them, which run as PostgreSQL resolves their names when each one runs:
// firedTriggers reads them.
func (w *writeReader) writeTargets(node proto.Message) error {
	targets, readable := sqltree.WriteTargets(node)
	if !readable {
		return fmt.Errorf("%s", sqltree.TruncateCascade)
	}
	for _, target := range targets {
		if err := w.write(target); err != nil {
			return err
		}
	}
	if err := w.checkReached(node, targets); err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil
	}
	tables, err := w.writtenTables(node, targets)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if err := w.judgeStored(table, reachWrite); err != nil {
			return err
		}
	}
	return w.firedTriggers()
}

// checkReached checks the inheritance children and partitions that the write of node to targets
// reaches beyond the table it names.
func (w *writeReader) checkReached(node proto.Message, targets []*pg.RangeVar) error {
	if len(targets) != 1 || targets[0] == nil {
		return nil
	}
	inherited, routed := writeReach(node)
	table := relationOf(targets[0])
	if inherited && targets[0].GetInh() {
		return w.checkChildren("write", "table", table, table, false)
	}
	if inherited || routed {
		return w.checkChildren("write", "table", table, table, true)
	}
	return nil
}

func (w *writeReader) truncate(n *pg.TruncateStmt) error {
	if err := w.writeTargets(n); err != nil {
		return err
	}
	for _, target := range n.Relations {
		rv := target.GetRangeVar()
		if rv.GetInh() {
			table := relationOf(rv)
			if err := w.checkChildren("truncate", "table", table, table, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *writeReader) createSchema(n *pg.CreateSchemaStmt) error {
	name := n.Schemaname
	if name == "" {
		name = n.Authrole.GetRolename()
	}
	if len(n.SchemaElts) != 0 {
		return fmt.Errorf("cannot attribute embedded statements in CREATE SCHEMA %q to one owner", name)
	}
	return w.platformChange("create", "schema", name)
}

func (w *writeReader) createExtension(n *pg.CreateExtensionStmt) error {
	for _, option := range n.Options {
		if option.GetDefElem().GetDefname() == "cascade" {
			return fmt.Errorf("CREATE EXTENSION CASCADE has no statically readable targets")
		}
	}
	return w.platformChange("create", "extension", n.Extname)
}

// define checks a DefineStmt. Of a type, it is CREATE TYPE of a base type, which names its own input
// and output functions, or of a shell type, which exists only to be completed as a base type: an
// added migration creates neither.
func (w *writeReader) define(n *pg.DefineStmt) error {
	if n.Kind != pg.ObjectType_OBJECT_TYPE {
		return noObjectRule("define", n.Kind)
	}
	name := qualifiedName(n.Defnames)
	if len(n.Definition) == 0 {
		return fmt.Errorf("cannot create shell type %q: a shell type exists only to be completed as a base type, and %s", name, noBaseType)
	}
	return fmt.Errorf("cannot create base type %q: %s", name, noBaseType)
}

func (w *writeReader) createIndex(n *pg.IndexStmt) error {
	table := relationOf(n.Relation)
	index := inSchema(table, n.Idxname)
	action, kind, target := "create", "index", index
	if index.name == "" {
		action, kind, target = "create index on", "table", table
	}
	if err := w.tableChange(action, kind, target, table); err != nil {
		return err
	}
	if n.IfNotExists && index.name != "" {
		// The statement leaves an index of its name in the table's schema as it is: a change of it.
		o, err := w.catalog.relation(table, 0)
		if err != nil {
			return err
		}
		if o.found() {
			held, err := w.catalog.inSchema(o.name.schema, index.name)
			if err != nil {
				return err
			}
			if held.found() {
				if err := w.checkHeld(action, index, held); err != nil {
					return err
				}
			}
		}
	}
	if n.Relation.GetInh() {
		return w.checkChildren(action, kind, target, table, true)
	}
	return nil
}

func (w *writeReader) createSequence(n *pg.CreateSeqStmt) error {
	name := relationOf(n.Sequence)
	creates, err := w.createRelation("create", sequenceObject, name, ifNotExistsMode(n.IfNotExists), temporary(n.Sequence))
	if err != nil || !creates {
		return err
	}
	if table := ownedBy(n.Options); table.name != "" {
		return sequenceColumnChange(w.tableChange("create", "sequence", name, table))
	}
	return nil
}

func ownedBy(options []*pg.Node) relation {
	table, _ := sequenceOwnership(options)
	return table
}

// sequenceOwnership reads the table of an OWNED BY option, and whether there is one: OWNED BY NONE
// has no table.
func sequenceOwnership(options []*pg.Node) (relation, bool) {
	for _, option := range options {
		if def := option.GetDefElem(); def.GetDefname() == "owned_by" {
			return objectRelation(def.Arg, true), true
		}
	}
	return relation{}, false
}

func (w *writeReader) alterSequence(n *pg.AlterSeqStmt) error {
	name := relationOf(n.Sequence)
	if err := w.objectChange("alter", sequenceObject, name); err != nil {
		return err
	}
	if table, ownership := sequenceOwnership(n.Options); table.name != "" {
		return sequenceColumnChange(w.tableChange("alter ownership of", "sequence", name, table))
	} else if ownership {
		// OWNED BY NONE makes the sequence free: it is then the owner's whose owner file names it.
		o, err := w.catalog.relation(name, sequenceObject)
		if err != nil {
			return err
		}
		if o.name.schema == "public" {
			if owner := w.declared(sequenceObject, o.name.name); owner != "" {
				return listedDiagnostic(w.checkOwner("remove OWNED BY from", "sequence", name, owner), sequenceObject)
			}
		}
	}
	return nil
}

func sequenceColumnChange(err error) error {
	if err != nil {
		return fmt.Errorf("%w (OWNED BY column)", err)
	}
	return nil
}

func (w *writeReader) createTrigger(n *pg.CreateTrigStmt) error {
	table, trigger := relationOf(n.Relation), relation{name: n.Trigname}
	action := createAction(n.Replace)
	if n.Replace {
		previous, err := w.priorTrigger(table, trigger)
		if err != nil {
			return err
		}
		if previous.found() {
			if err := w.triggerChange(action, trigger, table, previous); err != nil {
				return err
			}
		}
	}
	function, err := w.triggerFunction("trigger", n.Trigname, qualifiedName(n.Funcname))
	if err != nil {
		return err
	}
	return w.triggerChange(action, trigger, table, function)
}

// triggerFunction reads the function a trigger or an event trigger named name runs, which takes no
// arguments. It refuses a function whose body the check cannot read: one of PostgreSQL or of an
// extension, or one in a language other than SQL and PL/pgSQL. The trigger runs after the file,
// where its function can write any table its code or the trigger's arguments name.
func (w *writeReader) triggerFunction(kind, name string, function relation) (object, error) {
	if function.catalog != "" {
		return object{}, nil
	}
	r, err := w.catalog.function(function, nil)
	switch {
	case err != nil || !r.found():
		return r.object, err
	case r.builtin:
		return object{}, fmt.Errorf("%s %q runs function %s, which is PostgreSQL's or an extension's: the check cannot read what it writes", kind, name, r.name)
	case r.language != "sql" && r.language != "plpgsql":
		return object{}, fmt.Errorf("%s %q runs function %s, whose body is in language %s: the check cannot read what it writes", kind, name, r.name, r.language)
	}
	return r.object, nil
}

// createAction names the action of a CREATE statement, or of CREATE OR REPLACE when replace is set.
func createAction(replace bool) string {
	if replace {
		return "create or replace"
	}
	return "create"
}

func (w *writeReader) createRule(n *pg.RuleStmt) error {
	return w.tableChange(createAction(n.Replace), "rule", relation{name: n.Rulename}, relationOf(n.Relation))
}

func (w *writeReader) createStatistics(n *pg.CreateStatsStmt) error {
	if len(n.Relations) != 1 || n.Relations[0].GetRangeVar().GetRelname() == "" {
		return fmt.Errorf("cannot attribute CREATE STATISTICS to one owner: cannot read its table")
	}
	table := relationOf(n.Relations[0].GetRangeVar())
	name := qualifiedName(n.Defnames)
	if name.name == "" {
		return w.tableChange("create statistics on", "table", table, table)
	}
	return w.tableChange("create", "statistics", name, table)
}

func (w *writeReader) reindex(n *pg.ReindexStmt) error {
	name := relationOf(n.Relation)
	switch n.Kind {
	case pg.ReindexObjectType_REINDEX_OBJECT_INDEX:
		return w.objectChange("reindex", indexObject, name)
	case pg.ReindexObjectType_REINDEX_OBJECT_TABLE:
		return w.tableChange("reindex", "table", name, name)
	default:
		return fmt.Errorf("cannot attribute REINDEX of %q to one owner", n.Name)
	}
}

func (w *writeReader) cluster(n *pg.ClusterStmt) error {
	table := relationOf(n.Relation)
	return w.tableChange("cluster", "table", table, table)
}

func (w *writeReader) rename(n *pg.RenameStmt) error {
	from := relationOf(n.Relation)
	switch {
	case n.RenameType == indexObject || n.RenameType == sequenceObject:
		return w.moveIndexOrSequence("rename", n.RenameType, from, func(o object) relation { return inSchema(o.name, n.Newname) })
	case n.RenameType == pg.ObjectType_OBJECT_SCHEMA:
		return w.platformChange("rename", "schema", n.Subname)
	case n.RenameType == pg.ObjectType_OBJECT_DOMAIN || n.RenameType == pg.ObjectType_OBJECT_DOMCONSTRAINT:
		return domainRefusal("alter", nameTarget(n.Object))
	case typeObject(n.RenameType):
		name := nameTarget(n.Object)
		return w.moveListed("rename", n.RenameType, name, inSchema(name, n.Newname))
	case functionObject(n.RenameType):
		from, to, args := functionRename(n)
		return w.moveFunction("rename", from, to, args)
	case n.RelationType == pg.ObjectType_OBJECT_TYPE:
		return w.changeListed("rename attribute of", pg.ObjectType_OBJECT_TYPE, from, false)
	case tableObject(n.RenameType) && n.Relation != nil:
		return w.moveRelation("rename", n.RenameType, from, func(o object) relation { return inSchema(o.name, n.Newname) })
	case tableMember(n.RenameType) && n.Relation != nil:
		return w.tableChange("rename", objectKind(n.RenameType), relation{name: n.Subname}, from)
	}
	return w.namedChange("rename", n.RenameType, n.Object)
}

func (w *writeReader) setSchema(n *pg.AlterObjectSchemaStmt) error {
	if functionObject(n.ObjectType) {
		from, to, args := functionMove(n)
		return w.moveFunction("set schema of", from, to, args)
	}
	moved := func(o object) relation { return relation{schema: n.Newschema, name: o.name.name} }
	switch {
	case n.ObjectType == pg.ObjectType_OBJECT_DOMAIN:
		return domainRefusal("alter", nameTarget(n.Object))
	case typeObject(n.ObjectType):
		from := nameTarget(n.Object)
		to := from
		to.schema = n.Newschema
		return w.moveListed("set schema of", n.ObjectType, from, to)
	case n.ObjectType == sequenceObject:
		return w.moveIndexOrSequence("set schema of", sequenceObject, relationOf(n.Relation), moved)
	case tableObject(n.ObjectType):
		return w.moveRelation("set schema of", n.ObjectType, relationOf(n.Relation), moved)
	}
	return w.alterObject("set schema of", n.ObjectType, n.Relation, n.Object)
}

// moveRelation checks a rename or a schema change of the relation from, which the statement names as
// kind: a view or a free sequence as a change of it, and a table, or a relation of no known kind, as
// a write of it. The relation's new name, which to gives, is then checked as a new name is
// (createRelation).
func (w *writeReader) moveRelation(action string, kind pg.ObjectType, from relation, to func(object) relation) error {
	if from.catalog != "" {
		return w.checkOwner(action, objectKind(kind), from, "")
	}
	o, err := w.catalog.relation(from, kind)
	if err != nil {
		return err
	}
	moved := o.kind
	if !o.found() && viewObject(kind) {
		moved = kind // The refusal names the view that the statement names.
	}
	if viewObject(moved) || moved == sequenceObject {
		err = w.checkRelation(action, objectKind(moved), from, from, o)
	} else {
		moved, err = pg.ObjectType_OBJECT_TABLE, w.check(from)
	}
	if err != nil {
		return err
	}
	_, err = w.createRelation(action, moved, to(o), createNew, false)
	return err
}

// moveIndexOrSequence checks a rename or a schema change of an index or sequence. A free sequence's
// new name is then checked as a new name is (createRelation).
func (w *writeReader) moveIndexOrSequence(action string, kind pg.ObjectType, from relation, to func(object) relation) error {
	if err := w.objectChange(action, kind, from); err != nil {
		return err
	}
	o, err := w.catalog.relation(from, kind)
	if err != nil || !o.freeSequence() {
		return err
	}
	_, err = w.createRelation(action, sequenceObject, to(o), createNew, false)
	return err
}

func (w *writeReader) alterExtensionContents(n *pg.AlterExtensionContentsStmt) error {
	if err := w.platformChange("alter", "extension", n.Extname); err != nil {
		return err
	}
	return w.namedChange("alter extension membership of", n.Objtype, n.Object)
}

func (w *writeReader) drop(n *pg.DropStmt) error {
	if n.Behavior == pg.DropBehavior_DROP_CASCADE {
		return fmt.Errorf("DROP %s CASCADE has no statically readable targets", n.RemoveType)
	}
	for _, target := range n.Objects {
		var err error
		switch {
		case viewObject(n.RemoveType):
			err = w.relationChange("drop", n.RemoveType, objectRelation(target, false))
		case tableObject(n.RemoveType):
			table := objectRelation(target, false)
			err = w.check(table)
			if err == nil && n.RemoveType == pg.ObjectType_OBJECT_TABLE {
				err = w.checkChildren("drop", "table", table, table, true)
			}
		case n.RemoveType == pg.ObjectType_OBJECT_TRIGGER:
			table, trigger := memberTarget(target)
			var function object
			if function, err = w.priorTrigger(table, trigger); err == nil {
				err = w.triggerChange("drop", trigger, table, function)
			}
		default:
			err = w.namedChange("drop", n.RemoveType, target)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

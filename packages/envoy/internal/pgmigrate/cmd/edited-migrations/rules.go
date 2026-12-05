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
	return w.check(relationOf(n.Relation), w.headSet.Records, true)
}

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
	case n.Objtype == indexObject:
		return w.objectChange(action, indexObject, table)
	case typeObject(n.Objtype):
		return w.changeListed(action, n.Objtype, table, false)
	case tableObject(n.Objtype), n.Objtype == sequenceObject && changesOwnerOnly(n.Cmds):
		owner := w.relationOwner(table, w.headSet.Records)
		err := w.checkRelation(action, objectKind(n.Objtype), table, table, owner)
		if err == nil && recurse && owner.kind == pg.ObjectType_OBJECT_TABLE && n.Relation.GetInh() {
			err = w.checkChildren("alter", "table", table, table, false)
		}
		return err
	default:
		return noObjectRule(action, n.Objtype)
	}
}

// changesOwnerOnly reports whether each ALTER TABLE subcommand is OWNER TO.
func changesOwnerOnly(cmds []*pg.Node) bool {
	for _, node := range cmds {
		if node.GetAlterTableCmd().GetSubtype() != pg.AlterTableType_AT_ChangeOwner {
			return false
		}
	}
	return true
}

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
			table = relation{schema: "public", name: spec.GetName()}
		} else {
			return fmt.Errorf("cannot read table of publication %q", name)
		}
		if err := w.tableChange("change", "publication", relation{name: name}, table); err != nil {
			return err
		}
	}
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
		return relation{schema: "public", name: name}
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
			return w.tableChange(action, objectKind(kind), name, name)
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
		return w.tableChange(action, objectKind(kind), name, name)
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

func (w *writeReader) define(n *pg.DefineStmt) error {
	if n.Kind == pg.ObjectType_OBJECT_TYPE {
		return w.changeListed("create", pg.ObjectType_OBJECT_TYPE, qualifiedName(n.Defnames), true)
	}
	return noObjectRule("define", n.Kind)
}

func (w *writeReader) alterDomain(n *pg.AlterDomainStmt) error {
	if n.Behavior == pg.DropBehavior_DROP_CASCADE {
		return fmt.Errorf("ALTER DOMAIN CASCADE has no statically readable targets")
	}
	return w.changeListed("alter", pg.ObjectType_OBJECT_DOMAIN, qualifiedName(n.TypeName), false)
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
	if n.IfNotExists && w.liveObject(indexObject, index) {
		if err := w.objectChange(action, indexObject, index); err != nil {
			return err
		}
	}
	if n.Relation.GetInh() {
		return w.checkChildren(action, kind, target, table, true)
	}
	return nil
}

func (w *writeReader) createSequence(n *pg.CreateSeqStmt) error {
	name := relationOf(n.Sequence)
	if w.liveObject(sequenceObject, name) {
		if err := w.objectChange("create", sequenceObject, name); err != nil {
			return err
		}
	}
	if table := ownedBy(n.Options); table.name != "" {
		return sequenceColumnChange(w.tableChange("create", "sequence", name, table))
	}
	if n.IfNotExists && w.liveObject(sequenceObject, name) && !w.isFreeSequence(name) {
		return nil // The statement leaves the existing column-owned sequence in place.
	}
	return w.changeListed("create", sequenceObject, name, true)
}

func (w *writeReader) alterSequence(n *pg.AlterSeqStmt) error {
	name := relationOf(n.Sequence)
	if err := w.objectChange("alter", sequenceObject, name); err != nil {
		return err
	}
	if table, ownership := sequenceOwnership(n.Options); table.name != "" {
		return sequenceColumnChange(w.tableChange("alter ownership of", "sequence", name, table))
	} else if ownership {
		return w.changeListed("remove OWNED BY from", sequenceObject, name, true)
	}
	return nil
}

func (w *writeReader) createFunction(n *pg.CreateFunctionStmt) error {
	name := qualifiedName(n.Funcname)
	owner := w.functionOwner(name)
	// A catalog-qualified name can be another name of an existing function, so it names no new one.
	if owner == "" && name.catalog == "" {
		if w.createdFunctions == nil {
			w.createdFunctions = make(map[relation]bool)
		}
		w.createdFunctions[name] = true
		owner = w.owner
	}
	return w.checkOwner(createAction(n.Replace), "function", name, owner)
}

// createAction names the action of a CREATE statement, or of CREATE OR REPLACE when replace is set.
func createAction(replace bool) string {
	if replace {
		return "create or replace"
	}
	return "create"
}

func (w *writeReader) createTrigger(n *pg.CreateTrigStmt) error {
	table, trigger := relationOf(n.Relation), relation{name: n.Trigname}
	action := createAction(n.Replace)
	if n.Replace {
		if previous, records := w.priorTrigger(table, trigger); previous.name != "" {
			if err := w.triggerChange(action, trigger, table, previous, records); err != nil {
				return err
			}
		}
	}
	return w.triggerChange(action, trigger, table, qualifiedName(n.Funcname), w.headSet.Records)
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
		return w.moveIndexOrSequence("rename", n.RenameType, from, inSchema(from, n.Newname))
	case n.RenameType == pg.ObjectType_OBJECT_SCHEMA:
		return w.platformChange("rename", "schema", n.Subname)
	case typeObject(n.RenameType):
		name := nameTarget(n.Object)
		return w.moveListed("rename", n.RenameType, name, inSchema(name, n.Newname))
	case n.RelationType == pg.ObjectType_OBJECT_TYPE:
		return w.changeListed("rename attribute of", pg.ObjectType_OBJECT_TYPE, from, false)
	case tableObject(n.RenameType) && n.Relation != nil:
		return w.moveRelation("rename", n.RenameType, from, inSchema(from, n.Newname))
	case tableMember(n.RenameType) && n.Relation != nil:
		return w.tableChange("rename", objectKind(n.RenameType), relation{name: n.Subname}, from)
	}
	return w.namedChange("rename", n.RenameType, n.Object)
}

func (w *writeReader) setSchema(n *pg.AlterObjectSchemaStmt) error {
	from := relationOf(n.Relation)
	if typeObject(n.ObjectType) {
		from = nameTarget(n.Object)
	}
	to := from
	to.schema = n.Newschema
	switch {
	case typeObject(n.ObjectType):
		return w.moveListed("set schema of", n.ObjectType, from, to)
	case n.ObjectType == sequenceObject:
		return w.moveIndexOrSequence("set schema of", sequenceObject, from, to)
	case tableObject(n.ObjectType):
		return w.moveRelation("set schema of", n.ObjectType, from, to)
	}
	return w.alterObject("set schema of", n.ObjectType, n.Relation, n.Object)
}

// moveRelation checks a rename or a schema change of the relation from, which the statement names as
// kind. A view or a free sequence moves in its owner list; a table is checked against the records on
// each side.
func (w *writeReader) moveRelation(action string, kind pg.ObjectType, from, to relation) error {
	owner := w.relationOwner(from, w.baseSet.Records)
	listed := owner.kind
	if listed == 0 && viewObject(kind) {
		listed = kind // The refusal names the view that the statement names.
	}
	if !viewObject(listed) && listed != sequenceObject {
		if err := w.check(from, w.baseSet.Records, false); err != nil {
			return err
		}
		return w.check(to, w.headSet.Records, true)
	}
	if err := w.checkRelation(action, objectKind(listed), from, from, owner); err != nil {
		return err
	}
	return w.finishListedMove(action, listed, from, to)
}

// moveIndexOrSequence checks a rename or a schema change of an index or sequence. A free sequence's
// owner list follows it to the new name.
func (w *writeReader) moveIndexOrSequence(action string, kind pg.ObjectType, from, to relation) error {
	if err := w.objectChange(action, kind, from); err != nil {
		return err
	}
	if kind == sequenceObject && w.isFreeSequence(from) {
		return w.finishListedMove(action, sequenceObject, from, to)
	}
	return nil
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
			err = w.changeListed("drop", n.RemoveType, objectRelation(target, false), false)
		case tableObject(n.RemoveType):
			table := objectRelation(target, false)
			err = w.check(table, w.baseSet.Records, false)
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
	return nil
}

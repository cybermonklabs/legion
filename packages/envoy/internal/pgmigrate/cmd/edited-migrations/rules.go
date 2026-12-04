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
	case viewObject(n.Objtype):
		return w.changeListed(action, n.Objtype, table, false)
	case tableObject(n.Objtype):
		var err error
		if w.isView(table) {
			return w.changeListed(action, pg.ObjectType_OBJECT_VIEW, table, false)
		}
		if rowSecurity {
			err = w.tableChange(action, "table", table, table)
		} else {
			err = w.write(n.Relation)
		}
		if err == nil && recurse && n.Relation.GetInh() {
			err = w.checkChildren("alter", "table", table, table, false)
		}
		return err
	default:
		return noObjectRule(action, n.Objtype)
	}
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

func typeName(kind pg.ObjectType) string {
	if kind == pg.ObjectType_OBJECT_DOMAIN {
		return "domain"
	}
	return "type"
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
}

func (w *writeReader) createTrigger(n *pg.CreateTrigStmt) error {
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
	return w.triggerChange(action, trigger, table, qualifiedName(n.Funcname), w.headSet.Records)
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
	if n.RenameType == indexObject || n.RenameType == sequenceObject {
		from := relationOf(n.Relation)
		if err := w.objectChange("rename", n.RenameType, from); err != nil {
			return err
		}
		if n.RenameType == sequenceObject && w.isFreeSequence(from) {
			return w.finishListedMove("rename", sequenceObject, from, inSchema(from, n.Newname))
		}
		return nil
	}
	if n.RenameType == pg.ObjectType_OBJECT_SCHEMA {
		return w.platformChange("rename", "schema", n.Subname)
	}
	if typeObject(n.RenameType) {
		from := nameTarget(n.Object)
		return w.moveListed("rename", n.RenameType, from, inSchema(from, n.Newname))
	}
	if n.RelationType == pg.ObjectType_OBJECT_TYPE {
		return w.changeListed("rename attribute of", pg.ObjectType_OBJECT_TYPE, relationOf(n.Relation), false)
	}
	if functionObject(n.RenameType) {
		return w.namedChange("rename", n.RenameType, n.Object)
	}
	if n.RenameType == pg.ObjectType_OBJECT_POLICY {
		return w.tableChange("rename", "policy", relation{name: n.Subname}, relationOf(n.Relation))
	}
	if viewObject(n.RenameType) {
		from := relationOf(n.Relation)
		return w.moveListed("rename", n.RenameType, from, inSchema(from, n.Newname))
	}
	if tableObject(n.RenameType) && n.Relation != nil {
		from := relationOf(n.Relation)
		if w.isView(from) {
			return w.moveListed("rename", pg.ObjectType_OBJECT_VIEW, from, inSchema(from, n.Newname))
		}
	}
	if viewObject(n.RelationType) || n.Relation != nil && w.isView(relationOf(n.Relation)) {
		return w.changeListed("rename member of", pg.ObjectType_OBJECT_VIEW, relationOf(n.Relation), false)
	}
	if n.Relation != nil && n.RelationType != pg.ObjectType_OBJECT_TYPE {
		if tableObject(n.RenameType) {
			rel := relationOf(n.Relation)
			if err := w.check(rel, w.baseSet.Records, false); err != nil {
				return err
			}
			rel.name = n.Newname
			return w.check(rel, w.headSet.Records, true)
		}
		return w.write(n.Relation)
	}
	return w.namedChange("rename", n.RenameType, n.Object)
}

func (w *writeReader) setSchema(n *pg.AlterObjectSchemaStmt) error {
	if typeObject(n.ObjectType) {
		from := nameTarget(n.Object)
		to := from
		to.schema = n.Newschema
		return w.moveListed("set schema of", n.ObjectType, from, to)
	}
	if viewObject(n.ObjectType) {
		from := relationOf(n.Relation)
		to := from
		to.schema = n.Newschema
		return w.moveListed("set schema of", n.ObjectType, from, to)
	}
	if n.ObjectType == sequenceObject {
		from := relationOf(n.Relation)
		if w.isFreeSequence(from) {
			to := from
			to.schema = n.Newschema
			return w.moveListed("set schema of", n.ObjectType, from, to)
		}
	}
	if tableObject(n.ObjectType) {
		rel := relationOf(n.Relation)
		if w.isView(rel) {
			to := rel
			to.schema = n.Newschema
			return w.moveListed("set schema of", pg.ObjectType_OBJECT_VIEW, rel, to)
		}
		if err := w.check(rel, w.baseSet.Records, false); err != nil {
			return err
		}
		rel.schema = n.Newschema
		return w.check(rel, w.headSet.Records, true)
	}
	return w.alterObject("set schema of", n.ObjectType, n.Relation, n.Object)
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

package main

import (
	"fmt"

	pg "github.com/pganalyze/pg_query_go/v6"
)

func (w *writeReader) createTable(n *pg.CreateStmt) error {
	for _, parent := range n.InhRelations {
		if err := w.write(parent.GetRangeVar()); err != nil {
			return err
		}
	}
	return w.check(relationOf(n.Relation), w.head, true)
}

func (w *writeReader) alterTable(n *pg.AlterTableStmt) error {
	table := relationOf(n.Relation)
	action := "alter"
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
			action = "alter row-level security on"
		default:
			return fmt.Errorf("ALTER TABLE subtype %s has no rule", cmd.GetSubtype())
		}
	}
	switch {
	case n.Objtype == indexObject:
		return w.objectChange(action, indexObject, table)
	case typeObject(n.Objtype):
		return w.typeChange(action, typeName(n.Objtype), table, false)
	case tableObject(n.Objtype):
		var err error
		if action != "alter" {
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

func (w *writeReader) typeChange(action, kind string, name relation, create bool) error {
	if create && name.name != "" {
		if w.createdTypes == nil {
			w.createdTypes = make(map[relation]bool)
		}
		w.createdTypes[name] = true
	}
	var owner string
	if w.createdTypes[name] {
		owner = w.owner
	}
	return w.checkOwner(action, kind, name, owner)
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

func (w *writeReader) moveType(action string, kind pg.ObjectType, from, to relation) error {
	if err := w.typeChange(action, typeName(kind), from, false); err != nil {
		return err
	}
	if w.createdTypes[from] {
		delete(w.createdTypes, from)
		w.createdTypes[to] = true
	}
	return nil
}

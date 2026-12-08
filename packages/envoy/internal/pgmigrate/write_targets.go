package pgmigrate

import (
	"slices"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// statementWriteTargets supplements the text reader once a table is already being judged.
// direct makes parsed identities authoritative for a top-level write's named targets; other
// statements keep the text reader's structural touches. unread may reach any judged table.
type statementWriteTargets struct {
	oids           []uint32
	direct, unread bool
}

type writeRelationReading struct {
	oid   uint32
	known bool
}

// readWriteTargets resolves every parsed write target once for this migration, including the
// writes in data-modifying CTEs. Function definitions and other deferred bodies are not walked:
// their creation is not a write of the body's targets, and existing structural checks still apply.
func (w *writeReading) readWriteTargets() error {
	if w.writeTargets != nil {
		return nil
	}
	readings := make([]statementWriteTargets, len(w.statements))
	for i, statement := range w.statements {
		var relations []*pg_query.RangeVar
		switch statement.node {
		case "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt", "TruncateStmt":
			readings[i].direct = true
		case "CopyStmt":
			readings[i].direct = statement.tree.GetCopyStmt().GetIsFrom()
		case "SelectStmt":
		default:
			continue
		}
		walk(statement.tree.ProtoReflect(), func(message protoreflect.Message) {
			switch node := message.Interface().(type) {
			case *pg_query.InsertStmt:
				relations = append(relations, node.GetRelation())
			case *pg_query.UpdateStmt:
				relations = append(relations, node.GetRelation())
			case *pg_query.DeleteStmt:
				relations = append(relations, node.GetRelation())
			case *pg_query.MergeStmt:
				relations = append(relations, node.GetRelation())
			case *pg_query.CopyStmt:
				if node.GetIsFrom() {
					relations = append(relations, node.GetRelation())
				}
			case *pg_query.TruncateStmt:
				for _, relation := range node.GetRelations() {
					relations = append(relations, relation.GetRangeVar())
				}
			}
		})
		if readings[i].direct && len(relations) == 0 {
			readings[i].unread = true
		}
		for _, relation := range relations {
			reading, err := w.writeRelationOID(relation)
			if err != nil {
				return err
			}
			if !reading.known {
				readings[i].unread = true
			} else if !slices.Contains(readings[i].oids, reading.oid) {
				readings[i].oids = append(readings[i].oids, reading.oid)
			}
		}
	}
	w.writeTargets = readings
	return nil
}

// writeRelationOID preserves each parsed identifier's case, quoting and schema through the
// existing rangeVar sanitizer. Aliases do not change identity. Only the migration's trusted
// catalog can resolve a target; absence, an unsupported RangeVar or an unreadable catalog is
// unknown, never evidence that a write targets some other table.
func (w *writeReading) writeRelationOID(relation *pg_query.RangeVar) (writeRelationReading, error) {
	if !writtenTableFields.admits(relation.ProtoReflect()) || relation.GetCatalogname() != "" || relation.GetRelname() == "" || w.c.catalog == nil {
		return writeRelationReading{}, nil
	}
	name := rangeVarOf(relation)
	if reading, read := w.writeRelations[name]; read {
		return reading, nil
	}
	var reading writeRelationReading
	found, err := w.c.read(w.c.catalog, writeRelationOIDQuery, name.sanitized(), &reading.oid)
	if err != nil {
		return writeRelationReading{}, err
	}
	reading.known = found && reading.oid != 0
	if w.writeRelations == nil {
		w.writeRelations = make(map[rangeVar]writeRelationReading)
	}
	w.writeRelations[name] = reading
	return reading, nil
}

const writeRelationOIDQuery = `select coalesce(pg_catalog.to_regclass($1)::pg_catalog.oid, 0::pg_catalog.oid)`

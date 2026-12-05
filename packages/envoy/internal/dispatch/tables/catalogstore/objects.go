package catalogstore

import (
	"context"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
)

type relationMutation struct {
	kind pg.ObjectType
	name string
}

// catalogObject is an index or a sequence with the table it belongs to. A free sequence has none.
type catalogObject struct {
	Schema, Name, TableSchema, TableName string
}

func (o catalogObject) name() string {
	return sqltree.RelationName(&pg.RangeVar{Schemaname: o.Schema, Relname: o.Name})
}

func (o catalogObject) table() string {
	return sqltree.RelationName(&pg.RangeVar{Schemaname: o.TableSchema, Relname: o.TableName})
}

// A mutation belongs either to a table or to a free sequence listed in an owner file.
type objectTarget struct{ table, sequence string }

func readObjectTargets(ctx context.Context, db DB) (map[relationMutation]objectTarget, error) {
	rows, err := db.Query(ctx, `
		select n.nspname, obj.relname, tn.nspname, t.relname
		from pg_catalog.pg_index i
		join pg_catalog.pg_class obj on obj.oid = i.indexrelid
		join pg_catalog.pg_namespace n on n.oid = obj.relnamespace
		join pg_catalog.pg_class t on t.oid = i.indrelid
		join pg_catalog.pg_namespace tn on tn.oid = t.relnamespace`)
	indexes, err := collect[catalogObject](rows, err, "index owners")
	if err != nil {
		return nil, err
	}
	sequences, err := readSequences(ctx, db)
	if err != nil {
		return nil, err
	}
	targets := make(map[relationMutation]objectTarget, len(indexes)+len(sequences))
	for _, index := range indexes {
		targets[relationMutation{pg.ObjectType_OBJECT_INDEX, index.name()}] = objectTarget{table: index.table()}
	}
	for _, sequence := range sequences {
		target := objectTarget{table: sequence.table()}
		if sequence.TableName == "" {
			target.sequence = sequence.Name
		}
		targets[relationMutation{pg.ObjectType_OBJECT_SEQUENCE, sequence.name()}] = target
	}
	return targets, nil
}

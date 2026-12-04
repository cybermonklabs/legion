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

type objectTargetRow struct {
	Kind, Schema, Name, TableSchema, TableName string
}

func readObjectTargets(ctx context.Context, db DB) (map[relationMutation]string, error) {
	rows, err := db.Query(ctx, `
		select 'index', n.nspname, obj.relname, tn.nspname, t.relname
		from pg_catalog.pg_index i
		join pg_catalog.pg_class obj on obj.oid = i.indexrelid
		join pg_catalog.pg_namespace n on n.oid = obj.relnamespace
		join pg_catalog.pg_class t on t.oid = i.indrelid
		join pg_catalog.pg_namespace tn on tn.oid = t.relnamespace
		union all
		select 'sequence', n.nspname, obj.relname, tn.nspname, t.relname
		from pg_catalog.pg_depend d
		join pg_catalog.pg_class obj on obj.oid = d.objid and obj.relkind = 'S'
		join pg_catalog.pg_namespace n on n.oid = obj.relnamespace
		join pg_catalog.pg_class t on t.oid = d.refobjid
		join pg_catalog.pg_namespace tn on tn.oid = t.relnamespace
		where d.classid = 'pg_catalog.pg_class'::regclass
		  and d.refclassid = 'pg_catalog.pg_class'::regclass
		  and d.refobjsubid > 0 and d.deptype in ('a', 'i')`)
	entries, err := collect[objectTargetRow](rows, err, "index and sequence owners")
	if err != nil {
		return nil, err
	}
	targets := make(map[relationMutation]string, len(entries))
	for _, entry := range entries {
		kind := pg.ObjectType_OBJECT_INDEX
		if entry.Kind == "sequence" {
			kind = pg.ObjectType_OBJECT_SEQUENCE
		}
		name := sqltree.RelationName(&pg.RangeVar{Schemaname: entry.Schema, Relname: entry.Name})
		table := sqltree.RelationName(&pg.RangeVar{Schemaname: entry.TableSchema, Relname: entry.TableName})
		targets[relationMutation{kind, name}] = table
	}
	return targets, nil
}

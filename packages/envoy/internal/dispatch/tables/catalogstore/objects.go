package catalogstore

import (
	"context"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
)

type relationMutation struct {
	kind pg.ObjectType
	name string
}

type objectTargetRow struct {
	Kind, Schema, Name, TableSchema, TableName string
}

// A mutation belongs either to a table or to a free sequence listed in an owner file.
type objectTarget struct{ table, sequence string }

func readObjectTargets(ctx context.Context, db DB) (map[relationMutation]objectTarget, error) {
	rows, err := db.Query(ctx, `
		select 'index', n.nspname, obj.relname, tn.nspname, t.relname
		from pg_catalog.pg_index i
		join pg_catalog.pg_class obj on obj.oid = i.indexrelid
		join pg_catalog.pg_namespace n on n.oid = obj.relnamespace
		join pg_catalog.pg_class t on t.oid = i.indrelid
		join pg_catalog.pg_namespace tn on tn.oid = t.relnamespace
		union all
		select 'sequence', n.nspname, obj.relname, coalesce(tn.nspname, ''), coalesce(t.relname, '')
		from pg_catalog.pg_class obj
		join pg_catalog.pg_namespace n on n.oid = obj.relnamespace
		left join pg_catalog.pg_depend d on d.objid = obj.oid
		  and d.classid = 'pg_catalog.pg_class'::regclass and d.objsubid = 0
		  and d.refclassid = 'pg_catalog.pg_class'::regclass and d.refobjsubid > 0 and d.deptype in ('a', 'i')
		left join pg_catalog.pg_class t on t.oid = d.refobjid
		left join pg_catalog.pg_namespace tn on tn.oid = t.relnamespace
		where obj.relkind = 'S' and (t.oid is not null or n.nspname = 'public')`)
	entries, err := collect[objectTargetRow](rows, err, "index and sequence owners")
	if err != nil {
		return nil, err
	}
	targets := make(map[relationMutation]objectTarget, len(entries))
	for _, entry := range entries {
		kind := pg.ObjectType_OBJECT_INDEX
		if entry.Kind == "sequence" {
			kind = pg.ObjectType_OBJECT_SEQUENCE
		}
		name := sqltree.RelationName(&pg.RangeVar{Schemaname: entry.Schema, Relname: entry.Name})
		target := objectTarget{table: sqltree.RelationName(&pg.RangeVar{Schemaname: entry.TableSchema, Relname: entry.TableName})}
		if kind == pg.ObjectType_OBJECT_SEQUENCE && entry.TableName == "" {
			target.sequence = entry.Name
		}
		targets[relationMutation{kind, name}] = target
	}
	return targets, nil
}

// RelationArgument reads a static regclass name, not a computed string or OID.
func RelationArgument(fn *pg.FuncCall) *pg.RangeVar {
	if len(fn.Args) == 0 {
		return nil
	}
	arg := fn.Args[0]
	if cast := arg.GetTypeCast(); cast != nil {
		arg = cast.Arg
	}
	value := arg.GetAConst().GetSval()
	if value == nil {
		return nil
	}
	// Both indexes and sequences use this qualified relation-name grammar.
	parsed, err := pgquery.Parse("ALTER SEQUENCE " + value.Sval + " RESTART")
	if err != nil || len(parsed.Stmts) != 1 {
		return nil
	}
	seq := parsed.Stmts[0].Stmt.GetAlterSeqStmt()
	if seq == nil || len(seq.Options) != 1 || seq.Options[0].GetDefElem().GetDefname() != "restart" {
		return nil
	}
	return seq.Sequence
}

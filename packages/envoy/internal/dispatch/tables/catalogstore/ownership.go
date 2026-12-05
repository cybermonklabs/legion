package catalogstore

import "context"

// View pairs a public view or materialized view with the tables it reads.
// A table outside public is represented by an empty name because it has no record.
type View struct {
	Name   string
	Tables []string
}

// Sequence distinguishes sequences listed in owner files from those owned by a column.
type Sequence struct {
	Name       string
	TableOwned bool
}

// Type is a public type or domain listed in an owner file.
type Type struct{ Name string }

const extensionMember = `exists (
	select 1 from pg_catalog.pg_depend d
	where d.classid = obj.tableoid and d.objid = obj.oid and d.objsubid = 0
	  and d.refclassid = 'pg_catalog.pg_extension'::regclass and d.deptype = 'e'
)`

const ownedSequenceColumn = `d.classid = 'pg_catalog.pg_class'::regclass and d.objid = obj.oid
	and d.objsubid = 0 and d.refclassid = 'pg_catalog.pg_class'::regclass
	and d.refobjsubid > 0 and d.deptype in ('a', 'i')`

func ReadViews(ctx context.Context, db DB) ([]View, error) {
	rows, err := db.Query(ctx, `
		with recursive views as (
			select obj.oid, obj.relname
			from pg_catalog.pg_class obj
			join pg_catalog.pg_namespace n on n.oid = obj.relnamespace
			where n.nspname = 'public' and obj.relkind in ('v', 'm')
			  and not `+extensionMember+`
		), reads(view_oid, relation_oid) as (
			select oid, oid from views
			union
			select reads.view_oid, d.refobjid
			from reads
			join pg_catalog.pg_rewrite r on r.ev_class = reads.relation_oid and r.rulename = '_RETURN'
			join pg_catalog.pg_depend d on d.objid = r.oid
			where d.classid = 'pg_catalog.pg_rewrite'::regclass
			  and d.refclassid = 'pg_catalog.pg_class'::regclass and d.refobjid <> r.ev_class
		)
		select v.relname, array(
			select distinct case when n.nspname = 'public' then t.relname::text else '' end
			from reads
			join pg_catalog.pg_class t on t.oid = reads.relation_oid
			join pg_catalog.pg_namespace n on n.oid = t.relnamespace
			where reads.view_oid = v.oid and t.relkind in ('r', 'p', 'f')
			order by 1
		)
		from views v
		order by v.relname`)
	return collect[View](rows, err, "views")
}

// ReadSequences lists the public sequences.
func ReadSequences(ctx context.Context, db DB) ([]Sequence, error) {
	rows, err := readSequences(ctx, db)
	if err != nil {
		return nil, err
	}
	sequences := make([]Sequence, 0, len(rows))
	for _, row := range rows {
		if row.Schema == "public" {
			sequences = append(sequences, Sequence{Name: row.Name, TableOwned: row.TableName != ""})
		}
	}
	return sequences, nil
}

// readSequences is the one catalog read of sequences. It lists each sequence no extension owns,
// with the table whose column owns it: every public sequence, and each sequence of another schema
// that a column owns. A free sequence outside public has no owner file to belong to.
func readSequences(ctx context.Context, db DB) ([]catalogObject, error) {
	rows, err := db.Query(ctx, `
		select n.nspname, obj.relname, coalesce(tn.nspname, ''), coalesce(t.relname, '')
		from pg_catalog.pg_class obj
		join pg_catalog.pg_namespace n on n.oid = obj.relnamespace
		left join pg_catalog.pg_depend d on `+ownedSequenceColumn+`
		left join pg_catalog.pg_class t on t.oid = d.refobjid
		left join pg_catalog.pg_namespace tn on tn.oid = t.relnamespace
		where obj.relkind = 'S' and (t.oid is not null or n.nspname = 'public')
		  and not `+extensionMember+`
		order by n.nspname, obj.relname`)
	return collect[catalogObject](rows, err, "sequences")
}

func ReadTypes(ctx context.Context, db DB) ([]Type, error) {
	// A named composite type has its own pg_class row too, but is not a table or view row type.
	rows, err := db.Query(ctx, `
		select obj.typname
		from pg_catalog.pg_type obj
		join pg_catalog.pg_namespace n on n.oid = obj.typnamespace
		left join pg_catalog.pg_class c on c.oid = obj.typrelid
		where n.nspname = 'public'
		  and (obj.typrelid = 0 or c.relkind = 'c')
		  and not (obj.typelem <> 0 and obj.typlen = -1)
		  and not `+extensionMember+`
		order by obj.typname`)
	return collect[Type](rows, err, "types and domains")
}

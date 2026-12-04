package catalogstore

import "context"

// View pairs a public view or materialized view with the query it reads.
type View struct {
	Name  string
	Query string
}

// Sequence distinguishes sequences listed in owner files from those owned by a column.
type Sequence struct {
	Name       string
	TableOwned bool
}

// Type is a public type or domain listed in an owner file.
type Type struct{ Name string }

func ReadViews(ctx context.Context, db DB) ([]View, error) {
	rows, err := db.Query(ctx, `
		select c.relname, pg_catalog.pg_get_viewdef(c.oid)
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('v', 'm')
		  and not exists (
			select 1 from pg_catalog.pg_depend d
			where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid
			  and d.objsubid = 0 and d.refclassid = 'pg_catalog.pg_extension'::regclass and d.deptype = 'e'
		  )
		order by c.relname`)
	return collect[View](rows, err, "views")
}

func ReadSequences(ctx context.Context, db DB) ([]Sequence, error) {
	rows, err := db.Query(ctx, `
		select c.relname, exists (
			select 1 from pg_catalog.pg_depend d
			where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid
			  and d.objsubid = 0 and d.refclassid = 'pg_catalog.pg_class'::regclass
			  and d.refobjsubid > 0 and d.deptype in ('a', 'i')
		)
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind = 'S'
		  and not exists (
			select 1 from pg_catalog.pg_depend d
			where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid
			  and d.objsubid = 0 and d.refclassid = 'pg_catalog.pg_extension'::regclass and d.deptype = 'e'
		  )
		order by c.relname`)
	return collect[Sequence](rows, err, "sequences")
}

func ReadTypes(ctx context.Context, db DB) ([]Type, error) {
	// A named composite type has its own pg_class row too, but is not a table or view row type.
	rows, err := db.Query(ctx, `
		select t.typname
		from pg_catalog.pg_type t
		join pg_catalog.pg_namespace n on n.oid = t.typnamespace
		left join pg_catalog.pg_class c on c.oid = t.typrelid
		where n.nspname = 'public'
		  and (t.typrelid = 0 or c.relkind = 'c')
		  and t.typcategory <> 'A' and not (t.typelem <> 0 and t.typlen = -1)
		  and not exists (
			select 1 from pg_catalog.pg_depend d
			where d.classid = 'pg_catalog.pg_type'::regclass and d.objid = t.oid
			  and d.objsubid = 0 and d.refclassid = 'pg_catalog.pg_extension'::regclass and d.deptype = 'e'
		  )
		order by t.typname`)
	return collect[Type](rows, err, "types and domains")
}

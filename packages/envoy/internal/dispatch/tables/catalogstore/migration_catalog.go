package catalogstore

import (
	"context"
	"fmt"
)

// MigrationObject is a user object whose ownership a migration can change.
type MigrationObject struct {
	Class                                        string
	OID                                          uint32
	Kind, Name, Root, Role, Identity, Definition string
}

func (o MigrationObject) Key() string { return fmt.Sprintf("%s/%d", o.Class, o.OID) }

// ReadMigrationObjects includes partitions and column-owned sequences with their root table.
func ReadMigrationObjects(ctx context.Context, db DB) ([]MigrationObject, error) {
	rows, err := db.Query(ctx, `with recursive roots(oid, root) as (
		select c.oid, c.oid from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r','p') and not c.relispartition
		union all select i.inhrelid, roots.root from roots join pg_inherits i on i.inhparent = roots.oid join pg_class c on c.oid = i.inhrelid and c.relispartition
	), relations as (
		select c.oid, c.relkind, c.relname, c.relowner,
			case when c.relkind in ('i','I') then (select indrelid from pg_index where indexrelid = c.oid)
			when c.relkind = 'S' then (select d.refobjid from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.refclassid = 'pg_class'::regclass and d.refobjsubid > 0 and d.deptype in ('a','i') limit 1)
			else c.oid end as table_oid
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r','p','v','m','S','i','I')
		and not exists (select from pg_depend d where d.classid = c.tableoid and d.objid = c.oid and d.deptype = 'e')
	)
	select 'pg_class', c.oid, case c.relkind when 'r' then 'table' when 'p' then 'table' when 'v' then 'view' when 'm' then 'materialized view' when 'S' then 'sequence' else 'index' end,
		c.relname, coalesce(t.relname, ''), pg_get_userbyid(c.relowner), format('%I.%I', 'public', c.relname), ''
	from relations c left join roots r on r.oid = c.table_oid left join pg_class t on t.oid = r.root
	union all
	select 'pg_proc', p.oid, 'function', p.proname, '', pg_get_userbyid(p.proowner), format('%I.%I(%s)', 'public', p.proname, pg_get_function_identity_arguments(p.oid)), pg_get_functiondef(p.oid)
	from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind = 'f'
	and not exists (select from pg_depend d where d.classid = p.tableoid and d.objid = p.oid and d.deptype = 'e')
	union all
	select 'pg_type', t.oid, case t.typtype when 'd' then 'domain' else 'type' end, t.typname, '', pg_get_userbyid(t.typowner), format('%I.%I', 'public', t.typname), ''
	from pg_type t left join pg_class c on c.oid = t.typrelid
	where t.typnamespace = 'public'::regnamespace and (t.typrelid = 0 or c.relkind = 'c') and not (t.typelem <> 0 and t.typlen = -1)
	and not exists (select from pg_depend d where d.classid = t.tableoid and d.objid = t.oid and d.deptype = 'e') order by 1,2`)
	return collect[MigrationObject](rows, err, "migration objects")
}

// MigrationUse is one stored use of a public function or sequence: a default, a constraint, an index,
// a policy, a view, a trigger, an argument default or any other object that PostgreSQL ties to it.
type MigrationUse struct {
	Key, User string
	Function  uint32
	Sequence  string
}

// ReadMigrationUses reads the uses that PostgreSQL records, so a kind of object that this package
// does not know is read too.
func ReadMigrationUses(ctx context.Context, db DB) ([]MigrationUse, error) {
	rows, err := db.Query(ctx, `select distinct format('%s/%s/%s/%s', d.classid, d.objid, d.objsubid, d.refobjid),
			pg_describe_object(d.classid, d.objid, d.objsubid), coalesce(p.oid, 0::oid), coalesce(c.relname, '')::text
		from pg_depend d
		left join pg_proc p on d.refclassid = 'pg_proc'::regclass and p.oid = d.refobjid and p.pronamespace = 'public'::regnamespace
		left join pg_class c on d.refclassid = 'pg_class'::regclass and c.oid = d.refobjid and c.relnamespace = 'public'::regnamespace and c.relkind = 'S'
		where d.deptype = 'n' and (p.oid is not null or c.oid is not null)
		order by 2, 1`)
	return collect[MigrationUse](rows, err, "stored uses")
}

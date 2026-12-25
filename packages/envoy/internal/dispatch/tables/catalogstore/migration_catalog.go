package catalogstore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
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

// MigrationExpression identifies an installed expression and its executable dependencies.
type MigrationExpression struct {
	Key, Label, Definition string
	Functions              []uint32
	Sequences              []string
}

// ReadMigrationExpressions reads stored expressions, not the text of migration files.
func ReadMigrationExpressions(ctx context.Context, db DB) ([]MigrationExpression, error) {
	rows, err := db.Query(ctx, `with expressions(class, oid, label, definition) as (
		select a.tableoid, a.oid, format('default/generated column %s.%I', a.adrelid::regclass, att.attname), pg_get_expr(a.adbin, a.adrelid)
		from pg_attrdef a join pg_attribute att on att.attrelid = a.adrelid and att.attnum = a.adnum join pg_class c on c.oid = a.adrelid where c.relnamespace = 'public'::regnamespace
		union all select k.tableoid, k.oid, format('check %s.%I', k.conrelid::regclass, k.conname), pg_get_constraintdef(k.oid)
		from pg_constraint k join pg_class c on c.oid = k.conrelid where k.contype = 'c' and c.relnamespace = 'public'::regnamespace
		union all select c.tableoid, c.oid, format('index %I', c.relname), pg_get_indexdef(c.oid)
		from pg_class c join pg_index i on i.indexrelid = c.oid where c.relnamespace = 'public'::regnamespace and (i.indexprs is not null or i.indpred is not null)
		union all select p.tableoid, p.oid, format('policy %s.%I', p.polrelid::regclass, p.polname), coalesce(pg_get_expr(p.polqual,p.polrelid),'') || '/' || coalesce(pg_get_expr(p.polwithcheck,p.polrelid),'')
		from pg_policy p join pg_class c on c.oid = p.polrelid where c.relnamespace = 'public'::regnamespace
		union all select r.tableoid, r.oid, format('view %I', c.relname), pg_get_viewdef(c.oid)
		from pg_rewrite r join pg_class c on c.oid = r.ev_class where c.relnamespace = 'public'::regnamespace and c.relkind in ('v','m') and r.rulename = '_RETURN'
		union all select t.tableoid, t.oid, format('trigger when %s.%I', t.tgrelid::regclass,t.tgname), pg_get_triggerdef(t.oid)
		from pg_trigger t join pg_class c on c.oid = t.tgrelid where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and t.tgqual is not null
	)
	select format('%s/%s', e.class,e.oid), e.label, e.definition,
		array(select distinct d.refobjid from pg_depend d where d.classid=e.class and d.objid=e.oid and d.refclassid='pg_proc'::regclass order by d.refobjid),
		array(select distinct c.relname::text from pg_depend d join pg_class c on c.oid=d.refobjid and c.relkind='S' where d.classid=e.class and d.objid=e.oid and d.refclassid='pg_class'::regclass order by c.relname::text)
	from expressions e order by e.class,e.oid`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[MigrationExpression])
}

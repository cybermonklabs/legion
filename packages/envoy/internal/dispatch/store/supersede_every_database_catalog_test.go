package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type supersedeCatalogFact struct {
	definition string
	kind       string
	tables     []string
	references []string
}

type supersedeCatalog map[string]supersedeCatalogFact

func readSupersedeCatalog(ctx context.Context, q pgmigrate.Querier) (supersedeCatalog, error) {
	rows, err := q.Query(ctx, `with rel as (
		select c.*, format('%I.%I', n.nspname, c.relname) as qualified
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname <> 'information_schema' and n.nspname !~ '^pg_'
			and not (n.nspname = 'public' and c.relname = 'schema_migrations')
	), cols as (
		select a.*, row_number() over (partition by a.attrelid order by a.attnum) as position
		from pg_attribute a join rel r on r.oid = a.attrelid
		where a.attnum > 0 and not a.attisdropped
	), function_tables as (
		select t.tgfoid as fn, r.qualified,
			'trigger ' || r.qualified || '.' || quote_ident(t.tgname) as reference
		from pg_trigger t join rel r on r.oid = t.tgrelid
		union
		select d.refobjid, r.qualified, 'view ' || r.qualified
		from pg_depend d join pg_rewrite w on w.oid = d.objid join rel r on r.oid = w.ev_class
			where d.classid = 'pg_rewrite'::regclass and d.refclassid = 'pg_proc'::regclass
		union
		select d.refobjid, r.qualified, 'default ' || r.qualified || '.' || quote_ident(column_name.attname)
		from pg_depend d join pg_attrdef a on a.oid = d.objid join rel r on r.oid = a.adrelid
		join pg_attribute column_name on column_name.attrelid = a.adrelid and column_name.attnum = a.adnum
			where d.classid = 'pg_attrdef'::regclass and d.refclassid = 'pg_proc'::regclass
	), referenced_functions as (
		select fn, array_agg(distinct qualified order by qualified) as tables,
			array_agg(distinct reference order by reference) as reference_edges
		from function_tables group by fn
	), facts as (
		select 'relation ' || r.qualified as object, 'relation'::text as kind,
			jsonb_build_array(r.relkind, r.relpersistence, r.relreplident, r.relrowsecurity, r.relforcerowsecurity,
				case when r.relispartition then pg_get_expr(r.relpartbound, r.oid) end,
				case when r.relkind = 'p' then pg_get_partkeydef(r.oid) end)::text as definition,
			array[r.qualified]::text[] as tables
		from rel r where r.relkind in ('r', 'p', 'v', 'm', 'f', 'S')
		union all
		select 'column ' || r.qualified || '.' || quote_ident(a.attname), 'column',
			jsonb_build_array(a.position, format_type(a.atttypid, a.atttypmod), a.atttypmod, a.attnotnull,
				a.attidentity, a.attgenerated, pg_get_expr(d.adbin, d.adrelid),
				case when a.attcollation <> 0 then a.attcollation::regcollation::text end)::text,
			array[r.qualified]::text[]
		from cols a join rel r on r.oid = a.attrelid
		left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where r.relkind in ('r', 'p', 'v', 'm', 'f')
		union all
		select 'constraint ' || r.qualified || '.' || quote_ident(c.conname), 'constraint',
			jsonb_build_array(c.contype, pg_get_constraintdef(c.oid, true), c.convalidated, c.condeferrable, c.condeferred)::text,
			array_remove(array[r.qualified, referenced.qualified], null)::text[]
		from pg_constraint c join rel r on r.oid = c.conrelid left join rel referenced on referenced.oid = c.confrelid
		union all
		select 'index ' || idx.qualified, 'index',
			jsonb_build_array(pg_get_indexdef(i.indexrelid), i.indisunique, i.indisprimary, i.indisexclusion,
				i.indisvalid, i.indisready, i.indislive, i.indisreplident, i.indnullsnotdistinct)::text,
			array[r.qualified]::text[]
		from pg_index i join rel r on r.oid = i.indrelid join rel idx on idx.oid = i.indexrelid
		union all
		select 'view ' || r.qualified, 'view', pg_get_viewdef(r.oid, true), array[r.qualified]::text[]
		from rel r where r.relkind in ('v', 'm')
		union all
		select 'trigger ' || r.qualified || '.' || quote_ident(t.tgname), 'trigger',
			jsonb_build_array(pg_get_triggerdef(t.oid, true), t.tgenabled)::text, array[r.qualified]::text[]
		from pg_trigger t join rel r on r.oid = t.tgrelid where not t.tgisinternal
		union all
		select 'function ' || format('%I.%I(%s)', n.nspname, p.proname, pg_get_function_identity_arguments(p.oid)), 'function',
			pg_get_functiondef(p.oid), coalesce(f.tables, '{}'::text[])
		from pg_proc p
		join pg_namespace n on n.oid = p.pronamespace
		join pg_language l on l.oid = p.prolang
		left join referenced_functions f on f.fn = p.oid
		where n.nspname <> 'information_schema' and n.nspname !~ '^pg_'
			and p.prokind in ('f', 'p')
			and l.lanname not in ('c', 'internal')
			and not exists (
				select from pg_depend d
				where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e'
			)
	)
	select facts.object, facts.kind, facts.definition, facts.tables, coalesce(function_refs.reference_edges, '{}'::text[])
	from facts left join (
		select 'function ' || format('%I.%I(%s)', n.nspname, p.proname, pg_get_function_identity_arguments(p.oid)) as object,
			f.reference_edges
		from referenced_functions f join pg_proc p on p.oid = f.fn
		join pg_namespace n on n.oid = p.pronamespace
	) function_refs on function_refs.object = facts.object
	order by facts.object`)
	if err != nil {
		return nil, fmt.Errorf("read stable reader-facing catalog: %w", err)
	}
	catalog := supersedeCatalog{}
	var name string
	var fact supersedeCatalogFact
	_, err = pgx.ForEachRow(rows, []any{&name, &fact.kind, &fact.definition, &fact.tables, &fact.references}, func() error {
		catalog[name] = fact
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read stable reader-facing catalog: %w", err)
	}
	return catalog, nil
}

func supersedeRetentionChanges(beforeL, afterL, preN, postN supersedeCatalog) []string {
	protected := map[string]bool{}
	touched := map[string]bool{}
	for name, fact := range afterL {
		before, present := beforeL[name]
		newReference := fact.kind == "function" && slices.ContainsFunc(fact.references, func(reference string) bool {
			return !slices.Contains(before.references, reference)
		})
		if !present || before.definition != fact.definition || newReference {
			protected[name] = true
			for _, table := range fact.tables {
				touched[table] = true
			}
		}
	}
	for name, fact := range beforeL {
		if _, present := afterL[name]; !present {
			for _, table := range fact.tables {
				touched[table] = true
			}
		}
	}
	changed := map[string]bool{}
	for name := range protected {
		previous, existed := preN[name]
		fact, present := postN[name]
		if existed && (!present || fact.definition != previous.definition) {
			changed[name] = true
		}
	}
	for name, fact := range postN {
		if fact.kind != "constraint" && fact.kind != "index" && fact.kind != "trigger" {
			continue
		}
		if previous, present := preN[name]; present && previous.definition == fact.definition {
			continue
		}
		if slices.ContainsFunc(fact.tables, func(table string) bool { return touched[table] }) {
			changed[name] = true
		}
	}
	return slices.Sorted(maps.Keys(changed))
}

func checkSupersedeRetention(pair supersedePairCase, changes []string) error {
	allowed := map[string]bool{}
	for _, exception := range pair.entry.Exceptions {
		if !slices.Contains(changes, exception.Object) {
			return fmt.Errorf("retention for L %s N %s: exception names %s, not an exact changed protected object; changed objects: %s", pair.old.Name, pair.next.Name, exception.Object, strings.Join(changes, ", "))
		}
		if allowed[exception.Object] {
			return fmt.Errorf("retention for L %s N %s: duplicate exception for %s", pair.old.Name, pair.next.Name, exception.Object)
		}
		allowed[exception.Object] = true
	}
	for _, name := range changes {
		if !allowed[name] {
			return fmt.Errorf("retention for L %s N %s: protected object %s was removed or changed without an evidenced exact-object exception", pair.old.Name, pair.next.Name, name)
		}
	}
	return nil
}

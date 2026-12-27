package store

import (
	"context"
	"encoding/json"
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
}

type supersedeCatalog map[string]supersedeCatalogFact

const supersedeCatalogFactsCTE = `with rel as (
		select c.*, format('%I.%I', n.nspname, c.relname) as qualified
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname <> 'information_schema' and n.nspname !~ '^pg_'
			and not (n.nspname = 'public' and c.relname = 'schema_migrations')
	), cols as (
		select a.*, row_number() over (partition by a.attrelid order by a.attnum) as position
		from pg_attribute a join rel r on r.oid = a.attrelid
		where a.attnum > 0 and not a.attisdropped
	), function_tables as (
		select t.tgfoid as fn, r.qualified
		from pg_trigger t join rel r on r.oid = t.tgrelid
		union
		select d.refobjid, r.qualified
		from pg_depend d join pg_rewrite w on w.oid = d.objid join rel r on r.oid = w.ev_class
		where d.classid = 'pg_rewrite'::regclass and d.refclassid = 'pg_proc'::regclass
		union
		select d.refobjid, r.qualified
		from pg_depend d join pg_attrdef a on a.oid = d.objid join rel r on r.oid = a.adrelid
		where d.classid = 'pg_attrdef'::regclass and d.refclassid = 'pg_proc'::regclass
	), referenced_functions as (
		select fn, array_agg(distinct qualified order by qualified) as tables
		from function_tables group by fn
	), facts as materialized (
		select 'relation ' || r.qualified as object, 'relation'::text as kind,
			jsonb_build_array(r.relkind, r.relpersistence, r.relreplident, r.relrowsecurity, r.relforcerowsecurity,
				case when r.relispartition then pg_get_expr(r.relpartbound, r.oid) end,
				case when r.relkind = 'p' then pg_get_partkeydef(r.oid) end,
				(select jsonb_build_array(s.seqtypid::regtype::text, s.seqstart, s.seqincrement, s.seqmax, s.seqmin, s.seqcache, s.seqcycle)
					from pg_sequence s where s.seqrelid = r.oid))::text as definition,
			array[r.qualified]::text[] as tables,
			'pg_class'::regclass::oid as classid, r.oid as objid, 0 as objsubid
		from rel r where r.relkind in ('r', 'p', 'v', 'm', 'f', 'S')
		union all
		select 'column ' || r.qualified || '.' || quote_ident(a.attname), 'column',
			jsonb_build_array(a.position, format_type(a.atttypid, a.atttypmod), a.atttypmod, a.attnotnull,
				a.attidentity, a.attgenerated, pg_get_expr(d.adbin, d.adrelid),
				case when a.attcollation <> 0 then a.attcollation::regcollation::text end)::text,
			array[r.qualified]::text[], 'pg_class'::regclass::oid, r.oid, a.attnum::int
		from cols a join rel r on r.oid = a.attrelid
		left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where r.relkind in ('r', 'p', 'v', 'm', 'f')
		union all
		select 'constraint ' || r.qualified || '.' || quote_ident(c.conname), 'constraint',
			jsonb_build_array(c.contype, pg_get_constraintdef(c.oid, true), c.convalidated, c.condeferrable, c.condeferred)::text,
			array_remove(array[r.qualified, referenced.qualified], null)::text[], 'pg_constraint'::regclass::oid, c.oid, 0
		from pg_constraint c join rel r on r.oid = c.conrelid left join rel referenced on referenced.oid = c.confrelid
		union all
		select 'index ' || idx.qualified, 'index',
			jsonb_build_array(pg_get_indexdef(i.indexrelid), i.indisunique, i.indisprimary, i.indisexclusion,
				i.indisvalid, i.indisready, i.indislive, i.indisreplident, i.indnullsnotdistinct)::text,
			array[r.qualified]::text[], 'pg_class'::regclass::oid, i.indexrelid, 0
		from pg_index i join rel r on r.oid = i.indrelid join rel idx on idx.oid = i.indexrelid
		union all
		select 'view ' || r.qualified, 'view', pg_get_viewdef(r.oid, true), array[r.qualified]::text[], 'pg_class'::regclass::oid, r.oid, 0
		from rel r where r.relkind in ('v', 'm')
		union all
		select 'trigger ' || r.qualified || '.' || quote_ident(t.tgname), 'trigger',
			jsonb_build_array(pg_get_triggerdef(t.oid, true), t.tgenabled)::text, array[r.qualified]::text[], 'pg_trigger'::regclass::oid, t.oid, 0
		from pg_trigger t join rel r on r.oid = t.tgrelid where not t.tgisinternal
		union all
		select 'function ' || format('%I.%I(%s)', n.nspname, p.proname, pg_get_function_identity_arguments(p.oid)), 'function',
			pg_get_functiondef(p.oid), coalesce(f.tables, '{}'::text[]), 'pg_proc'::regclass::oid, p.oid, 0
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
	)`

func readSupersedeCatalog(ctx context.Context, q pgmigrate.Querier) (supersedeCatalog, error) {
	rows, err := q.Query(ctx, supersedeCatalogFactsCTE+`
	select object, kind, definition, tables from facts order by object`)
	if err != nil {
		return nil, fmt.Errorf("read stable reader-facing catalog: %w", err)
	}
	catalog := supersedeCatalog{}
	var name string
	var fact supersedeCatalogFact
	_, err = pgx.ForEachRow(rows, []any{&name, &fact.kind, &fact.definition, &fact.tables}, func() error {
		catalog[name] = fact
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read stable reader-facing catalog: %w", err)
	}
	return catalog, nil
}

type supersedeOwnership struct {
	owners      map[string][]string
	inseparable map[string][]string
}

func (o supersedeOwnership) isPartOf(owner, object string) bool {
	if owner == object {
		return true
	}
	visited := map[string]bool{object: true}
	queue := []string{object}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, parent := range o.owners[current] {
			if parent == owner {
				return true
			}
			if !visited[parent] {
				visited[parent] = true
				queue = append(queue, parent)
			}
		}
	}
	return false
}

func readSupersedeOwnership(ctx context.Context, q pgmigrate.Querier) (supersedeOwnership, error) {
	rows, err := q.Query(ctx, supersedeCatalogFactsCTE+`, edges as (
		select f.object, owner.object as owner, (d.deptype = 'i') as inseparable
		from facts f join pg_depend d on d.classid = f.classid and d.objid = f.objid and d.objsubid = f.objsubid
		join facts owner on owner.classid = d.refclassid and owner.objid = d.refobjid and owner.objsubid = d.refobjsubid
		where d.deptype in ('a', 'i', 'P', 'S') and f.object <> owner.object
		union
		select f.object, owner.object, false
		from facts f join facts owner on owner.classid = f.classid and owner.objid = f.objid
			and owner.objsubid = 0 and owner.kind = 'relation'
		where f.kind = 'column'
		union
		select f.object, owner.object, false
		from facts f join facts owner on owner.classid = f.classid and owner.objid = f.objid
			and owner.objsubid = 0 and f.object <> owner.object
		where f.kind in ('relation', 'view') and owner.kind in ('relation', 'view')
	)
	select object, owner, bool_or(inseparable) from edges group by object, owner order by object, owner`)
	if err != nil {
		return supersedeOwnership{}, fmt.Errorf("read catalog ownership: %w", err)
	}
	result := supersedeOwnership{owners: map[string][]string{}, inseparable: map[string][]string{}}
	var object, owner string
	var inseparable bool
	_, err = pgx.ForEachRow(rows, []any{&object, &owner, &inseparable}, func() error {
		result.owners[object] = append(result.owners[object], owner)
		if inseparable {
			result.inseparable[object] = append(result.inseparable[object], owner)
		}
		return nil
	})
	if err != nil {
		return supersedeOwnership{}, fmt.Errorf("read catalog ownership: %w", err)
	}
	return result, nil
}

func supersedeRetentionChanges(beforeL, afterL, preN, postN supersedeCatalog) []string {
	touched := map[string]bool{}
	for name, fact := range afterL {
		before, present := beforeL[name]
		if !present || before.definition != fact.definition {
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
	removedColumns := map[string][]int{}
	for name, fact := range preN {
		if _, present := postN[name]; present || fact.kind != "column" || len(fact.tables) == 0 {
			continue
		}
		var definition []json.RawMessage
		var position int
		if json.Unmarshal([]byte(fact.definition), &definition) == nil && len(definition) > 0 &&
			json.Unmarshal(definition[0], &position) == nil {
			removedColumns[fact.tables[0]] = append(removedColumns[fact.tables[0]], position)
		}
	}
	changed := map[string]bool{}
	for name, previous := range preN {
		fact, present := postN[name]
		if !present || fact.definition != previous.definition {
			if present && previous.kind == "column" && fact.kind == "column" && len(previous.tables) > 0 &&
				supersedeColumnShift(previous.definition, fact.definition, removedColumns[previous.tables[0]]) {
				continue
			}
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
	listed := map[string]bool{}
	for _, change := range pair.entry.Changes {
		if change.Name == "" || strings.TrimSpace(change.Reason) == "" {
			return fmt.Errorf("retention for L %s N %s: each changed object needs a name and reason", pair.old.Name, pair.next.Name)
		}
		if listed[change.Name] {
			return fmt.Errorf("retention for L %s N %s: duplicate change %s", pair.old.Name, pair.next.Name, change.Name)
		}
		listed[change.Name] = true
		if pair.proof.changes[change.Name] == nil {
			return fmt.Errorf("retention for L %s N %s: changed object %s has no older-release statement assertion", pair.old.Name, pair.next.Name, change.Name)
		}
	}
	var unlisted []string
	for _, name := range changes {
		if !listed[name] {
			unlisted = append(unlisted, name)
		}
	}
	if len(unlisted) > 0 {
		return fmt.Errorf("retention for L %s N %s: objects removed, changed or added without listing the change: %s", pair.old.Name, pair.next.Name, strings.Join(unlisted, ", "))
	}
	return nil
}

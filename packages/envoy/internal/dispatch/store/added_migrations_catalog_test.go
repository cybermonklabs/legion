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

// This file holds addedRule's reads of the catalog and of the transaction: each relation of public
// with its file and rows (readRelations), each stored expression tied to a counted function
// (readTied), and what the transaction did to each table and its pinned settings (readActivity).

// resolve is the oid of the relation of public that n names now, or 0 where it names none, names
// another schema's or is a placeholder.
func resolve(ctx context.Context, q pgmigrate.Querier, n pgmigrate.RelationName) (int64, error) {
	if !n.Known() || n.Schema != "" {
		return 0, nil
	}
	var oid *int64
	if err := q.QueryRow(ctx, "select to_regclass($1)::oid::int8", pgx.Identifier{"public", n.Name}.Sanitize()).Scan(&oid); err != nil {
		return 0, fmt.Errorf("resolve %s: %w", n.Name, err)
	}
	if oid == nil {
		return 0, nil
	}
	return *oid, nil
}

// readRelations reads each table and index of public, with whether each table holds a row.
func readRelations(ctx context.Context, q pgmigrate.Querier) (ruleSnapshot, error) {
	snapshot := ruleSnapshot{rels: map[int64]*ruleRelation{}, children: map[int64][]int64{}}
	rows, err := q.Query(ctx, `select c.oid::int8, c.relname::text, c.relkind::text, c.relfilenode::int8, coalesce(x.indrelid::int8, 0),
			array(select h.inhparent::int8 from pg_inherits h where h.inhrelid = c.oid order by h.inhseqno),
			case when x.indisprimary then 'primary key' when x.indisexclusion then 'exclusion' when x.indisunique then 'unique' else '' end
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		left join pg_index x on x.indexrelid = c.oid
		where n.nspname = 'public' and c.relkind in ('r', 'p', 'i', 'I')`)
	if err != nil {
		return snapshot, fmt.Errorf("read the relations of public: %w", err)
	}
	var oid int64
	rel := ruleRelation{}
	if _, err := pgx.ForEachRow(rows, []any{&oid, &rel.name, &rel.kind, &rel.filenode, &rel.table, &rel.parents, &rel.key}, func() error {
		read := rel
		read.parents = slices.Clone(rel.parents)
		snapshot.rels[oid] = &read
		for _, parent := range read.parents {
			snapshot.children[parent] = append(snapshot.children[parent], oid)
		}
		return nil
	}); err != nil {
		return snapshot, fmt.Errorf("read the relations of public: %w", err)
	}
	var probes []string
	for _, oid := range slices.Sorted(maps.Keys(snapshot.rels)) {
		if rel := snapshot.rels[oid]; rel.kind == "r" || rel.kind == "p" {
			name := pgx.Identifier{"public", rel.name}.Sanitize()
			probes = append(probes, fmt.Sprintf("select %d::int8, exists (select from only %s), exists (select from %s)", oid, name, name))
		}
	}
	if len(probes) == 0 {
		return snapshot, nil
	}
	return snapshot, probeRows(ctx, q, strings.Join(probes, " union all "), snapshot)
}

// probeRows runs probes, which answer for each table whether it holds a row of its own and whether
// a member of its tree does, into snapshot.
func probeRows(ctx context.Context, q pgmigrate.Querier, probes string, snapshot ruleSnapshot) error {
	rows, err := q.Query(ctx, probes)
	if err != nil {
		return fmt.Errorf("read which tables hold a row: %w", err)
	}
	var oid int64
	var own, tree bool
	if _, err := pgx.ForEachRow(rows, []any{&oid, &own, &tree}, func() error {
		snapshot.rels[oid].own, snapshot.rels[oid].tree = own, tree
		return nil
	}); err != nil {
		return fmt.Errorf("read which tables hold a row: %w", err)
	}
	return nil
}

// viewTables is the tables of public that writing into the relation oid writes: a view's, through
// each view below it, or oid itself; none for 0.
func viewTables(ctx context.Context, q pgmigrate.Querier, oid int64) ([]int64, error) {
	if oid == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `with recursive below(oid) as (
			select $1::oid
			union
			select d.refobjid from below b
			join pg_class v on v.oid = b.oid and v.relkind = 'v'
			join pg_rewrite w on w.ev_class = v.oid
			join pg_depend d on d.classid = 'pg_rewrite'::regclass and d.objid = w.oid and d.refclassid = 'pg_class'::regclass and d.refobjid <> v.oid
		)
		select b.oid::int8 from below b join pg_class c on c.oid = b.oid where c.relkind in ('r', 'p')`, oid)
	if err != nil {
		return nil, fmt.Errorf("read the tables below the relation %d: %w", oid, err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read the tables below the relation %d: %w", oid, err)
	}
	return tables, nil
}

// readSnapshot reads the relations of public (readRelations) and each stored expression or column
// that depends on a counted function (readTied).
func readSnapshot(ctx context.Context, q pgmigrate.Querier) (ruleSnapshot, error) {
	snapshot, err := readRelations(ctx, q)
	if err != nil {
		return snapshot, err
	}
	snapshot.tied, err = readTied(ctx, q)
	return snapshot, err
}

// readTied reads each stored expression or column that depends on a counted function
// (tiedObjects), by its key, to what it is and what it depends on.
func readTied(ctx context.Context, q pgmigrate.Querier) (map[string]string, error) {
	tied := map[string]string{}
	rows, err := q.Query(ctx, tiedObjects, pgmigrate.QueryFunctions())
	if err != nil {
		return nil, fmt.Errorf("read what the stored expressions depend on: %w", err)
	}
	var key, what, on string
	if _, err := pgx.ForEachRow(rows, []any{&key, &what, &on}, func() error {
		if _, ok := tied[key]; !ok {
			tied[key] = what + " depends on " + on
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read what the stored expressions depend on: %w", err)
	}
	return tied, nil
}

// tiedObjects reads, for each default, constraint (an exclusion constraint's operators among its
// dependencies), index (its expressions, predicate and exclusion elements), partition key and
// column of a table of public, each counted object it depends on (pg_depend): a function outside
// pg_catalog, or one of pgmigrate.QueryFunctions ($1), other than nextval, currval and setval; a
// function whose parameter default depends on a counted object; an operator or a cast whose
// function is counted; and a domain whose default or a constraint depends on a counted object, or
// whose base type is such a domain. Its key changes with the object: a default's, constraint's or
// index's oid, a partitioned table's, and a column's table, number and type.
const tiedObjects = `with recursive edge(from_class, from_obj, to_class, to_obj) as (
		select d.refclassid, d.refobjid, d.classid, d.objid
		from pg_depend d join pg_type t on d.classid = 'pg_type'::regclass and t.oid = d.objid and t.typtype = 'd'
		where d.refclassid in ('pg_proc'::regclass, 'pg_operator'::regclass, 'pg_type'::regclass, 'pg_cast'::regclass)
		union all
		select d.refclassid, d.refobjid, d.classid, d.objid
		from pg_depend d
		where d.classid = 'pg_proc'::regclass
			and d.refclassid in ('pg_proc'::regclass, 'pg_operator'::regclass, 'pg_type'::regclass, 'pg_cast'::regclass)
		union all
		select d.refclassid, d.refobjid, 'pg_type'::regclass, c.contypid
		from pg_constraint c join pg_depend d on d.classid = 'pg_constraint'::regclass and d.objid = c.oid
		where c.contypid <> 0
		union all
		select 'pg_proc'::regclass, o.oprcode, 'pg_operator'::regclass, o.oid
		from pg_operator o where o.oprcode <> 0
		union all
		select 'pg_proc'::regclass, c.castfunc, 'pg_cast'::regclass, c.oid
		from pg_cast c where c.castfunc <> 0
	), counted(cls, obj) as (
		select 'pg_proc'::regclass, p.oid
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where case when n.nspname = 'pg_catalog' then p.proname = any($1::text[]) else true end
			and not (n.nspname = 'pg_catalog' and p.proname in ('nextval', 'currval', 'setval'))
		union
		select e.to_class, e.to_obj from edge e join counted c on c.cls = e.from_class and c.obj = e.from_obj
	), stored(key, what, ref_class, ref_obj) as (
		select 'default ' || ad.oid, pg_describe_object('pg_attrdef'::regclass, ad.oid, 0), d.refclassid, d.refobjid
		from pg_attrdef ad
		join pg_class c on c.oid = ad.adrelid join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
		join pg_depend d on d.classid = 'pg_attrdef'::regclass and d.objid = ad.oid
		union all
		select 'constraint ' || co.oid, pg_describe_object('pg_constraint'::regclass, co.oid, 0), d.refclassid, d.refobjid
		from pg_constraint co
		join pg_class c on c.oid = co.conrelid join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
		join pg_depend d on d.classid = 'pg_constraint'::regclass and d.objid = co.oid
		union all
		select 'index ' || x.indexrelid, pg_describe_object('pg_class'::regclass, x.indexrelid, 0), d.refclassid, d.refobjid
		from pg_index x
		join pg_class c on c.oid = x.indexrelid join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
		join pg_depend d on d.classid = 'pg_class'::regclass and d.objid = x.indexrelid
		union all
		select 'partition key ' || pt.partrelid, 'the partition key of ' || pg_describe_object('pg_class'::regclass, pt.partrelid, 0), d.refclassid, d.refobjid
		from pg_partitioned_table pt
		join pg_class c on c.oid = pt.partrelid join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
		join pg_depend d on d.classid = 'pg_class'::regclass and d.objid = pt.partrelid and d.objsubid = 0
		union all
		select 'column ' || a.attrelid || '.' || a.attnum || ' ' || a.atttypid, pg_describe_object('pg_class'::regclass, a.attrelid, a.attnum), 'pg_type'::regclass, a.atttypid
		from pg_attribute a
		join pg_class c on c.oid = a.attrelid and c.relkind in ('r', 'p') join pg_namespace n on n.oid = c.relnamespace and n.nspname = 'public'
		where a.attnum > 0 and not a.attisdropped
	)
	select s.key, s.what, pg_describe_object(s.ref_class, s.ref_obj, 0)
	from stored s join counted c on c.cls = s.ref_class and c.obj = s.ref_obj
	order by s.key`

// readActivity reads what the transaction q runs in has done to each table, each table's count of
// sequential and index scans and of rows written, and the value of each pinned setting. It reads no
// relation of public.
func readActivity(ctx context.Context, q pgmigrate.Querier) (activity, error) {
	read := activity{scans: map[int64]int64{}, writes: map[int64]int64{}, settings: map[string]string{}}
	names := make([]string, len(pinnedSettings))
	for i, pinned := range pinnedSettings {
		names[i] = pinned.name
	}
	rows, err := q.Query(ctx, "select name::text, setting::text from pg_settings where name = any($1::text[])", names)
	if err != nil {
		return read, fmt.Errorf("read the pinned settings: %w", err)
	}
	var name, setting string
	if _, err := pgx.ForEachRow(rows, []any{&name, &setting}, func() error {
		read.settings[name] = setting
		return nil
	}); err != nil {
		return read, fmt.Errorf("read the pinned settings: %w", err)
	}
	rows, err = q.Query(ctx, `select relid::int8, coalesce(seq_scan, 0) + coalesce(idx_scan, 0), n_tup_ins + n_tup_upd + n_tup_del
		from pg_stat_xact_user_tables`)
	if err != nil {
		return read, fmt.Errorf("read the scans of the transaction: %w", err)
	}
	var oid, scans, writes int64
	if _, err := pgx.ForEachRow(rows, []any{&oid, &scans, &writes}, func() error {
		read.scans[oid], read.writes[oid] = scans, writes
		return nil
	}); err != nil {
		return read, fmt.Errorf("read the scans of the transaction: %w", err)
	}
	return read, nil
}

// movedSetting says which pinned setting after holds at another value than its pin and than before
// held, as a refusal says it, or "" where none does: the zero before asks whether any setting
// differs from its pin.
func movedSetting(before, after activity) string {
	for _, pinned := range pinnedSettings {
		if value := after.settings[pinned.name]; value != pinned.value && value != before.settings[pinned.name] {
			return fmt.Sprintf("%s is %q where CI pins it to %s", pinned.name, value, pinned.value)
		}
	}
	return ""
}

package store

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const depthCondition = `case
			when (select dispatch_measure_p.relispartition from pg_catalog.pg_class dispatch_measure_p
				where dispatch_measure_p.oid = pg_catalog.to_regclass(%[1]s)) then %[2]s
			when %[3]t and dispatch_measure_s.dispatch_measure_kind = 'p' then %[4]s
		end`

type sizeCheck struct{ why, fix, condition string }

const rebuildWhy = "it builds or rebuilds an index of the table, or rewrites the table, in the release path"

func allowListEntry(m pgmigrate.Migration, st pgmigrate.Statement, ref tableRef) (sizeCheck, bool) {
	if why := pgmigrate.ReadInPart(st); why != "" {
		return sizeCheck{why: "the reader read it only in part (" + why + "), and on a table above the bound the guard admits only a statement the reader consumed whole", fix: fixReadWhole}, true
	}
	switch s := st.(type) {
	case pgmigrate.TableStatement, pgmigrate.RenameColumn, pgmigrate.DropConstraint, pgmigrate.Truncate, pgmigrate.RenameRelation:
		return sizeCheck{}, false
	case pgmigrate.IndexBuildStatement:
		switch {
		case s.Concurrent && m.NonTransactional:
			return sizeCheck{}, false
		case s.Only:
			return sizeCheck{why: rebuildWhy, fix: fixMarkedBuild, condition: onlyCondition}, true
		}
	case pgmigrate.AddColumn:
		return addColumnCheck(s.Column)
	case pgmigrate.AlterColumnType:
		return alterColumnTypeCheck(s), true
	case pgmigrate.AttachPartition:
		return sizeCheck{why: rebuildWhy, fix: fixAttach, condition: attachCondition(s)}, true
	}
	return sizeCheck{why: rebuildWhy, fix: fixFor(st, ref)}, true
}

const onlyCondition = `case when dispatch_measure_s.dispatch_measure_kind <> 'p' then 'it builds on only a relation that is not partitioned at the statement, which builds its index as a plain build does' end`

func addColumnCheck(column pgmigrate.AddedColumn) (sizeCheck, bool) {
	switch {
	case column.Unique:
		return sizeCheck{why: "its inline unique builds an index of the table", fix: fixUniqueBuild}, true
	case column.PrimaryKey:
		return sizeCheck{why: "its inline primary key builds an index of the table", fix: fixKeyConstraint}, true
	case column.StoredGenerated:
		return sizeCheck{why: "a stored generated column rewrites the table", fix: fixAddedColumn}, true
	case column.Identity:
		return sizeCheck{why: "an identity column rewrites the table", fix: fixAddedColumn}, true
	case column.TypeArrayDimensions == 0 && pgmigrate.IsSerialType(column.Type):
		return sizeCheck{why: "a serial column's default calls nextval, which is volatile, so it rewrites the table", fix: fixAddedColumn}, true
	}
	condition := addColumnCondition(column)
	if condition == "" {
		return sizeCheck{}, false
	}
	return sizeCheck{why: "it rewrites the table", fix: fixAddedColumn, condition: condition}, true
}

func addColumnCondition(column pgmigrate.AddedColumn) string {
	var conditions []string
	for _, call := range column.DefaultCalls {
		conditions = append(conditions, fmt.Sprintf(defaultCallCondition, sqlText(call.Name), queryFunctions(), searchedSchemas(call.Schema), sqlText(call.String())))
	}
	if !column.Catalog {
		written := typeSpelling(column.TypeSchema, column.Type, column.TypeArrayDimensions, column.TypeModifiers)
		conditions = append(conditions, domainCondition(sqlText(column.Type), column.TypeArrayDimensions != 0, queryFunctions(), searchedSchemas(column.TypeSchema), sqlText(written)))
	}
	if len(conditions) == 0 {
		return ""
	}
	return "coalesce(" + strings.Join(conditions, ", ") + ")"
}

func searchPath(schema string) []string {
	if schema == "" {
		return []string{"pg_catalog", "public"}
	}
	return []string{schema}
}

func searchedSchemas(schema string) string {
	names := searchPath(schema)
	for i, name := range names {
		names[i] = sqlText(name)
	}
	return "array[" + strings.Join(names, ", ") + "]::pg_catalog.text[]"
}

func queryFunctions() string {
	names := pgmigrate.QueryFunctions()
	for i, name := range names {
		names[i] = sqlText(name)
	}
	return "array[" + strings.Join(names, ", ") + "]::pg_catalog.text[]"
}

const defaultCallCondition = `(select case
			when pg_catalog.count(*) = 0 then 'its default calls ' || %[4]s || ', of which no schema of ' || pg_catalog.array_to_string(%[3]s, ', ')
				|| ' holds a function, so the guard counts it as volatile and the column as rewriting the table'
			when pg_catalog.bool_or(dispatch_measure_f.pronamespace <> 'pg_catalog'::pg_catalog.regnamespace) then 'its default calls ' || %[4]s || ', of which a schema other than pg_catalog holds an overload, a function outside pg_catalog that the guard counts as volatile whatever the catalog marks it, so the column rewrites the table'
			when %[1]s = any(%[2]s) then 'its default calls ' || %[4]s || ', a pg_catalog function that runs a query or reads a relation it is given, which the guard counts as volatile, so the column rewrites the table'
			when pg_catalog.bool_or(dispatch_measure_f.provolatile = 'v') then 'its default calls ' || %[4]s || ', of which pg_catalog holds a volatile overload, so it rewrites the table'
		end
		from pg_catalog.pg_proc dispatch_measure_f
		where dispatch_measure_f.proname::pg_catalog.text = %[1]s
			and dispatch_measure_f.pronamespace in (select dispatch_measure_n.oid from pg_catalog.pg_namespace dispatch_measure_n
				where dispatch_measure_n.nspname::pg_catalog.text = any(%[3]s)))`

const domainChain = `dispatch_measure_d(dispatch_measure_oid) as (
			select dispatch_measure_y.oid from pg_catalog.pg_type dispatch_measure_y
			where dispatch_measure_y.typname::pg_catalog.text = %[1]s and dispatch_measure_y.typtype = 'd'
				and dispatch_measure_y.typnamespace in (select dispatch_measure_n.oid from pg_catalog.pg_namespace dispatch_measure_n
					where dispatch_measure_n.nspname::pg_catalog.text = any(%[2]s))
			union
			select dispatch_measure_b.oid from dispatch_measure_d
				join pg_catalog.pg_type dispatch_measure_y on dispatch_measure_y.oid = dispatch_measure_d.dispatch_measure_oid
				join pg_catalog.pg_type dispatch_measure_b on dispatch_measure_b.oid = dispatch_measure_y.typbasetype
			where dispatch_measure_b.typtype = 'd'
		)`

const storedCallsPattern = `':(funcid|opfuncid) ([0-9]+)'`

func domainCondition(name string, array bool, functions, schemas, written string) string {
	return `(with recursive ` + fmt.Sprintf(domainChain, name, schemas) + fmt.Sprintf(`, dispatch_measure_k(dispatch_measure_name) as (
			select dispatch_measure_y.typname::pg_catalog.text from dispatch_measure_d
				join pg_catalog.pg_type dispatch_measure_y on dispatch_measure_y.oid = dispatch_measure_d.dispatch_measure_oid
			where dispatch_measure_y.typnotnull
				or exists (select from pg_catalog.pg_constraint dispatch_measure_c where dispatch_measure_c.contypid = dispatch_measure_y.oid)
		), dispatch_measure_v(dispatch_measure_name) as (
			select dispatch_measure_p.proname::pg_catalog.text from dispatch_measure_d
				join pg_catalog.pg_type dispatch_measure_y on dispatch_measure_y.oid = dispatch_measure_d.dispatch_measure_oid
				cross join lateral pg_catalog.regexp_matches(coalesce(dispatch_measure_y.typdefaultbin::pg_catalog.text, ''), `+storedCallsPattern+`, 'g')
					dispatch_measure_m(dispatch_measure_match)
				join pg_catalog.pg_proc dispatch_measure_p on dispatch_measure_p.oid = (dispatch_measure_m.dispatch_measure_match)[2]::pg_catalog.oid
			where dispatch_measure_p.provolatile = 'v' or dispatch_measure_p.pronamespace <> 'pg_catalog'::pg_catalog.regnamespace
				or dispatch_measure_p.proname::pg_catalog.text = any(%[3]s)
		)
		select case
			when not exists (select from pg_catalog.pg_type dispatch_measure_y where dispatch_measure_y.typname::pg_catalog.text = %[1]s
					and dispatch_measure_y.typnamespace in (select dispatch_measure_n.oid from pg_catalog.pg_namespace dispatch_measure_n
						where dispatch_measure_n.nspname::pg_catalog.text = any(%[4]s)))
				then 'its type ' || %[5]s || ' is one no schema of ' || pg_catalog.array_to_string(%[4]s, ', ') || ' holds, so the guard cannot tell it from a constrained domain'
			when %[2]t then null
			when exists (select from dispatch_measure_k) then 'its type ' || %[5]s || ' is a domain whose chain holds a constraint, of '
				|| (select pg_catalog.string_agg(distinct dispatch_measure_k.dispatch_measure_name, ', ') from dispatch_measure_k) || ', so it rewrites the table'
			when exists (select from dispatch_measure_v) then 'its type ' || %[5]s || ' is a domain whose default calls '
				|| (select pg_catalog.string_agg(distinct dispatch_measure_v.dispatch_measure_name, ', ') from dispatch_measure_v)
				|| ', a volatile function, a function outside pg_catalog or one that runs a query, so it rewrites the table'
		end)`, name, array, functions, schemas, written)
}

func alterColumnTypeCheck(s pgmigrate.AlterColumnType) sizeCheck {
	target := s.Type
	switch {
	case s.Using:
		return sizeCheck{why: "its using clause rewrites the table", fix: fixNewColumn}
	case s.TypeSchema != "" && s.TypeSchema != "pg_catalog":
		return sizeCheck{why: "its target type " + s.TypeSchema + "." + s.Type + " is written with schema " + s.TypeSchema + ", which the binary-coercible exception cannot judge", fix: fixNewColumn}
	case len(s.TypeModifiers) != 0 || s.TypeArrayDimensions != 0 || target == "bpchar" || target == "bit":
		return sizeCheck{why: "its target is written with a modifier, or is one the grammar reads with one (bpchar(1), bit(1)), so PostgreSQL coerces each value", fix: fixNewColumn}
	}
	collation := fmt.Sprintf(targetCollation, sqlText(target))
	if s.Collate != "" {
		collation = sqlText(s.Collate)
	}
	return sizeCheck{why: "it rebuilds the column's indexes or rewrites the table", fix: fixNewColumn,
		condition: fmt.Sprintf(alterColumnTypeCondition, sqlText(s.Column), sqlText(target), collation)}
}

const targetCollation = `coalesce((select dispatch_measure_n.collname::pg_catalog.text from pg_catalog.pg_type dispatch_measure_t
			join pg_catalog.pg_collation dispatch_measure_n on dispatch_measure_n.oid = dispatch_measure_t.typcollation
			where dispatch_measure_t.typname::pg_catalog.text = %[1]s and dispatch_measure_t.typnamespace = 'pg_catalog'::pg_catalog.regnamespace), '')`

const alterColumnTypeCondition = `(select case
			when dispatch_measure_a.attnum is null then 'the catalog holds no column ' || %[1]s || ' of the table'
			when %[3]s <> coalesce(dispatch_measure_l.collname::pg_catalog.text, '') then 'its collation ' || %[3]s || ' is not the column''s '
				|| coalesce(dispatch_measure_l.collname::pg_catalog.text, '') || ', so PostgreSQL rebuilds each index of the column'
			when dispatch_measure_y.typname::pg_catalog.text = %[2]s
				then 'the column is of the target type already, so the change is one of its modifier, which coerces each value'
			when not exists (select from pg_catalog.pg_type dispatch_measure_t where dispatch_measure_t.typname::pg_catalog.text = %[2]s
					and dispatch_measure_t.typnamespace = 'pg_catalog'::pg_catalog.regnamespace)
				or exists (select from pg_catalog.pg_type dispatch_measure_t where dispatch_measure_t.typname::pg_catalog.text = %[2]s
					and dispatch_measure_t.typnamespace = 'public'::pg_catalog.regnamespace)
				then 'pg_catalog holds no type of the target''s name ' || %[2]s || ', or public holds one too, so the guard cannot tell which PostgreSQL resolves'
			when not exists (select from pg_catalog.pg_cast dispatch_measure_k
					join pg_catalog.pg_type dispatch_measure_t on dispatch_measure_t.oid = dispatch_measure_k.casttarget
				where dispatch_measure_k.castsource = dispatch_measure_a.atttypid and dispatch_measure_t.typname::pg_catalog.text = %[2]s
					and dispatch_measure_t.typnamespace = 'pg_catalog'::pg_catalog.regnamespace and dispatch_measure_k.castmethod = 'b')
				then 'the column''s type ' || dispatch_measure_y.typname::pg_catalog.text || ' casts to ' || %[2]s
					|| ' through a function or its text, not binary-coercibly, so PostgreSQL rewrites the table'
			when exists (select from dispatch_measure_tree dispatch_measure_e
					join pg_catalog.pg_attribute dispatch_measure_q on dispatch_measure_q.attrelid = dispatch_measure_e.dispatch_measure_oid
						and dispatch_measure_q.attname::pg_catalog.text = %[1]s and dispatch_measure_q.attnum > 0 and not dispatch_measure_q.attisdropped
					join pg_catalog.pg_index dispatch_measure_x on dispatch_measure_x.indrelid = dispatch_measure_e.dispatch_measure_oid
				where dispatch_measure_q.attnum = any(dispatch_measure_x.indkey::pg_catalog.int2[])
					or exists (select from pg_catalog.pg_depend dispatch_measure_p
						where dispatch_measure_p.classid = 'pg_catalog.pg_class'::pg_catalog.regclass and dispatch_measure_p.objid = dispatch_measure_x.indexrelid
							and dispatch_measure_p.refclassid = 'pg_catalog.pg_class'::pg_catalog.regclass
							and dispatch_measure_p.refobjid = dispatch_measure_e.dispatch_measure_oid and dispatch_measure_p.refobjsubid = dispatch_measure_q.attnum))
				then 'an index of the table, of a partition or of an inheritance child names the column, so PostgreSQL rebuilds it'
		end
		from (select) dispatch_measure_o
		left join pg_catalog.pg_attribute dispatch_measure_a on dispatch_measure_a.attrelid = dispatch_measure_s.dispatch_measure_oid
			and dispatch_measure_a.attname::pg_catalog.text = %[1]s and dispatch_measure_a.attnum > 0 and not dispatch_measure_a.attisdropped
		left join pg_catalog.pg_type dispatch_measure_y on dispatch_measure_y.oid = dispatch_measure_a.atttypid
		left join pg_catalog.pg_collation dispatch_measure_l on dispatch_measure_l.oid = dispatch_measure_a.attcollation)`

func attachCondition(s pgmigrate.AttachPartition) string {
	return fmt.Sprintf(attachTemplate, sqlText(pgx.Identifier{"public", s.Table.Name}.Sanitize()))
}

const attachTemplate = `(with dispatch_measure_pi(dispatch_measure_name, dispatch_measure_def, dispatch_measure_con) as (
			select dispatch_measure_c.relname::pg_catalog.text, ` + indexDefinitionSQL + `, ` + indexConstraintSQL + `
			from pg_catalog.pg_index dispatch_measure_x join pg_catalog.pg_class dispatch_measure_c on dispatch_measure_c.oid = dispatch_measure_x.indexrelid
				join pg_catalog.pg_class dispatch_measure_t on dispatch_measure_t.oid = dispatch_measure_x.indrelid
				join pg_catalog.pg_namespace dispatch_measure_n on dispatch_measure_n.oid = dispatch_measure_t.relnamespace
			where dispatch_measure_x.indrelid = pg_catalog.to_regclass(%[1]s)
		), dispatch_measure_qi(dispatch_measure_def, dispatch_measure_con) as (
			select ` + indexDefinitionSQL + `, ` + indexConstraintSQL + `
			from pg_catalog.pg_index dispatch_measure_x join pg_catalog.pg_class dispatch_measure_c on dispatch_measure_c.oid = dispatch_measure_x.indexrelid
				join pg_catalog.pg_class dispatch_measure_t on dispatch_measure_t.oid = dispatch_measure_x.indrelid
				join pg_catalog.pg_namespace dispatch_measure_n on dispatch_measure_n.oid = dispatch_measure_t.relnamespace
			where dispatch_measure_x.indrelid = dispatch_measure_s.dispatch_measure_oid and dispatch_measure_x.indisvalid and not dispatch_measure_c.relispartition
		)
		select coalesce(
			(select 'the parent''s indexes ' || dispatch_measure_a.dispatch_measure_name || ' and ' || dispatch_measure_b.dispatch_measure_name
					|| ' have one definition, so the guard cannot tell which a partition''s index attaches to'
				from dispatch_measure_pi dispatch_measure_a join dispatch_measure_pi dispatch_measure_b
					on dispatch_measure_a.dispatch_measure_def = dispatch_measure_b.dispatch_measure_def
						and dispatch_measure_a.dispatch_measure_name < dispatch_measure_b.dispatch_measure_name
				order by dispatch_measure_a.dispatch_measure_name, dispatch_measure_b.dispatch_measure_name limit 1),
			(select 'the partition holds no valid index of the definition of the parent''s ' || dispatch_measure_a.dispatch_measure_name
					|| ' that is not attached already and backs a constraint of the kind it backs, so PostgreSQL would build one'
				from dispatch_measure_pi dispatch_measure_a
				where not exists (select from dispatch_measure_qi dispatch_measure_b
					where dispatch_measure_b.dispatch_measure_def = dispatch_measure_a.dispatch_measure_def
						and (dispatch_measure_a.dispatch_measure_con = '' or dispatch_measure_b.dispatch_measure_con = dispatch_measure_a.dispatch_measure_con))
				order by dispatch_measure_a.dispatch_measure_name limit 1)))`

const (
	indexDefinitionSQL = `case when dispatch_measure_x.indisunique then 'CREATE UNIQUE INDEX ' else 'CREATE INDEX ' end
				|| pg_catalog.substr(pg_catalog.pg_get_indexdef(dispatch_measure_x.indexrelid),
					pg_catalog.length('CREATE ' || case when dispatch_measure_x.indisunique then 'UNIQUE ' else '' end
						|| 'INDEX ' || pg_catalog.quote_ident(dispatch_measure_c.relname::pg_catalog.text) || ' ON '
						|| case when dispatch_measure_c.relkind = 'I' then 'ONLY ' else '' end
						|| pg_catalog.quote_ident(dispatch_measure_n.nspname::pg_catalog.text) || '.'
						|| pg_catalog.quote_ident(dispatch_measure_t.relname::pg_catalog.text) || ' ') + 1)`
	indexConstraintSQL = `coalesce((select dispatch_measure_k.contype::pg_catalog.text from pg_catalog.pg_constraint dispatch_measure_k
				where dispatch_measure_k.conindid = dispatch_measure_x.indexrelid and dispatch_measure_k.conrelid = dispatch_measure_x.indrelid
					and dispatch_measure_k.contype in ('p', 'u', 'x') limit 1), '')`
)

package store

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// depthCondition is depthCheck's condition, for the parent's name, why its being a partition refuses
// the statement, whether the measure's relation is an attach's partition, and why that partition's
// being partitioned refuses it.
const depthCondition = `case
			when (select dispatch_measure_p.relispartition from pg_catalog.pg_class dispatch_measure_p
				where dispatch_measure_p.oid = pg_catalog.to_regclass(%[1]s)) then %[2]s
			when %[3]t and dispatch_measure_s.dispatch_measure_kind = 'p' then %[4]s
		end`

// sizeCheck is what decides a statement on a table above the bound (the large-table allow-list,
// store/README.md, "Migration guardrails"): why the guard refuses it there and its fix, and, for a
// conditional entry, the SQL of the condition the measure reads from the catalog (measure), ""
// where the statement is refused above the bound whatever else.
type sizeCheck struct{ why, fix, condition string }

// rebuildWhy is why the guard refuses, on a table above the bound, a kind it refuses there whatever
// else.
const rebuildWhy = "it builds or rebuilds an index of the table, or rewrites the table, in the release path"

// allowListEntry is st's entry of the allow-list on ref, for a kind tableOf gives a table: false
// where the list admits st's kind whatever its table's size; its default refuses. A statement the
// reader read only in part is refused above the bound whatever its kind.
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

// onlyCondition is the condition of a build on only a relation: PostgreSQL builds no index of a
// partitioned table's partitions there, and on any other relation it builds the index as a plain
// build does.
const onlyCondition = `case when dispatch_measure_s.dispatch_measure_kind <> 'p' then 'it builds on only a relation that is not partitioned at the statement, which builds its index as a plain build does' end`

// addColumnCheck is AddColumn's entry: an inline unique or primary key builds an index, and a stored
// generated, an identity or a serial column rewrites the table, as the statement's text says; else
// the measure reads addColumnCondition, and a column of a keyword type or a pg_catalog-qualified one
// with no default call, which has none, is admitted whatever the table's size.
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

// addColumnCondition is the SQL of an added column's condition, "" where it has none to read: for
// each function its default names, where the call reaches it (searchedSchemas), a name the catalog
// holds no function of there, one of which a schema other than pg_catalog holds an overload, one
// that runs a query or reads a relation it is given (pgmigrate.QueryFunctions), or one of which
// pg_catalog holds a volatile overload; and, for a type other than a keyword type or a
// pg_catalog-qualified one, where its written schema reaches it, a name no type bears there, or,
// but for an array, a chain of domains of the types of that name there that holds a constraint, or
// whose default calls a volatile function, a function outside pg_catalog or one that runs a query.
// A function outside pg_catalog counts as volatile whatever the catalog marks it, since it can call
// one that writes rows before the statement builds.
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

// searchPath is the schemas where PostgreSQL finds an object a statement names with schema
// written, "" for none (a RelationName reads a written public as none): that schema alone, else
// pg_catalog and public, the schemas besides a session's temporary one that the runner's
// search_path reaches.
func searchPath(schema string) []string {
	if schema == "" {
		return []string{"pg_catalog", "public"}
	}
	return []string{schema}
}

// searchedSchemas is searchPath(schema) as a SQL array.
func searchedSchemas(schema string) string {
	names := searchPath(schema)
	for i, name := range names {
		names[i] = sqlText(name)
	}
	return "array[" + strings.Join(names, ", ") + "]::pg_catalog.text[]"
}

// queryFunctions is the SQL array of pgmigrate.QueryFunctions, the pg_catalog functions that run a
// query or read a relation they are given.
func queryFunctions() string {
	names := pgmigrate.QueryFunctions()
	for i, name := range names {
		names[i] = sqlText(name)
	}
	return "array[" + strings.Join(names, ", ") + "]::pg_catalog.text[]"
}

// defaultCallCondition is a default call's condition: the function's name, queryFunctions, the
// schemas the call reaches (searchedSchemas) and the call as written.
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

// domainChain is the recursive CTE dispatch_measure_d of the oid of each domain of each chain of
// the types of the name %[1]s, a SQL text expression, that a schema of %[2]s, a SQL text array
// (searchPath), holds: the guard's read before the run (guardFactsQuery) and the measure
// (domainCondition) read one chain.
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

// storedCallsPattern is the regexp_matches pattern, a SQL literal, of each function a stored node
// tree (typdefaultbin, adbin) calls, its oid in the second group: PostgreSQL records no pg_depend
// row for a built-in function, so the tree's text is read.
const storedCallsPattern = `':(funcid|opfuncid) ([0-9]+)'`

// domainCondition is an added column's type's condition, of SQL expressions: the type's decoded
// name, the query functions (queryFunctions), the schemas its written schema reaches
// (searchedSchemas) and the type as a refusal writes it. array says the column is an array of the
// type, which a nullable column with no default rewrites nothing for, whatever its element.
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

// alterColumnTypeCheck is AlterColumnType's entry: a using clause rewrites the table; a target
// written with a schema other than pg_catalog is one whose casts alterColumnTypeCondition, which
// reads pg_catalog's and public's types, cannot judge; and a target written with a modifier or as
// an array, or one the grammar reads with a modifier (bpchar(1), bit(1)), coerces each value, as
// the statement's text says; else the measure reads alterColumnTypeCondition.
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

// targetCollation is the collation of pg_catalog's type of the target's name, "" for none.
const targetCollation = `coalesce((select dispatch_measure_n.collname::pg_catalog.text from pg_catalog.pg_type dispatch_measure_t
			join pg_catalog.pg_collation dispatch_measure_n on dispatch_measure_n.oid = dispatch_measure_t.typcollation
			where dispatch_measure_t.typname::pg_catalog.text = %[1]s and dispatch_measure_t.typnamespace = 'pg_catalog'::pg_catalog.regnamespace), '')`

// alterColumnTypeCondition is a type change's condition, for the column, the target and the
// change's collation, its collate or else the target's: it refuses where the table holds no column
// of that name, where the collation is not the column's, where the column is of the target type
// already, where pg_catalog holds no type of the target's name or public holds one too, where
// pg_cast casts the column's type to it otherwise than binary-coercibly, and where an index of the
// table, of a partition or of an inheritance child names the column (pg_index.indkey, or a pg_depend
// row from the index to it for an expression or a predicate).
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

// attachCondition is the SQL of an attach's condition on the partition, for its parent.
func attachCondition(s pgmigrate.AttachPartition) string {
	return fmt.Sprintf(attachTemplate, sqlText(pgx.Identifier{"public", s.Table.Name}.Sanitize()))
}

// attachTemplate is an attach's condition, for the parent's name: each index of the parent
// (pg_index) with the kind of constraint it backs (pg_constraint), and each valid index of the
// partition that is not attached already with the kind of its, whether or not the run created
// either; it refuses where two indexes of the parent share a definition, and where an index of the
// parent has no index of its definition on the partition that backs a constraint of the kind it
// backs, so PostgreSQL would build one. A definition is PostgreSQL's writing of the index
// (pg_get_indexdef) with its name, its table and the only it writes for a partitioned index left
// out.
const attachTemplate = `(with dispatch_measure_pi(dispatch_measure_name, dispatch_measure_def, dispatch_measure_con) as (
			select dispatch_measure_c.relname::pg_catalog.text, ` + indexDefinitionSQL + `, ` + indexConstraintSQL + `
			from pg_catalog.pg_index dispatch_measure_x join pg_catalog.pg_class dispatch_measure_c on dispatch_measure_c.oid = dispatch_measure_x.indexrelid
			where dispatch_measure_x.indrelid = pg_catalog.to_regclass(%[1]s)
		), dispatch_measure_qi(dispatch_measure_def, dispatch_measure_con) as (
			select ` + indexDefinitionSQL + `, ` + indexConstraintSQL + `
			from pg_catalog.pg_index dispatch_measure_x join pg_catalog.pg_class dispatch_measure_c on dispatch_measure_c.oid = dispatch_measure_x.indexrelid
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

// indexDefinitionSQL and indexConstraintSQL are attachTemplate's definition of the index
// dispatch_measure_x and the kind of constraint it backs, "" for none.
const (
	indexDefinitionSQL = `pg_catalog.regexp_replace(pg_catalog.pg_get_indexdef(dispatch_measure_x.indexrelid), '^(CREATE (UNIQUE )?INDEX) \S+ ON (ONLY )?\S+ ', '\1 ')`
	indexConstraintSQL = `coalesce((select dispatch_measure_k.contype::pg_catalog.text from pg_catalog.pg_constraint dispatch_measure_k
				where dispatch_measure_k.conindid = dispatch_measure_x.indexrelid and dispatch_measure_k.conrelid = dispatch_measure_x.indrelid
					and dispatch_measure_k.contype in ('p', 'u', 'x') limit 1), '')`
)

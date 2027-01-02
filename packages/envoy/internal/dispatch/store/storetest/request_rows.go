package storetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	seededRows          = 100
	mostSeedCombination = 250000

	seedColumns = `
		with recursive needed(oid) as (
			select coalesce(pg_partition_root(c.oid)::oid, c.oid)
			from pg_class c where c.relnamespace = 'public'::regnamespace and c.relrowsecurity
			union
			select coalesce(pg_partition_root(k.confrelid)::oid, k.confrelid)
			from needed n join pg_constraint k
				on k.contype = 'f' and coalesce(pg_partition_root(k.conrelid)::oid, k.conrelid) = n.oid
		)
		select c.relname::text, a.attname::text, a.attnotnull, a.attgenerated <> '', t.typname::text, t.typcategory::text,
			format_type(a.atttypid, a.atttypmod), a.atttypmod, coalesce(pg_get_expr(d.adbin, d.adrelid), ''),
			exists (select from pg_index i where i.indrelid = c.oid and i.indisunique and a.attnum = any(i.indkey))
		from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
			join pg_type t on t.oid = a.atttypid
			left join pg_attrdef d on d.adrelid = c.oid and d.adnum = a.attnum
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
			and coalesce(pg_partition_root(c.oid)::oid, c.oid) in (select n.oid from needed n)
		order by c.relname, a.attnum`

	seedKeys = `
		select k.conname::text, c.relname::text, p.relname::text,
			array(select a.attname::text from unnest(k.conkey) with ordinality x(n, at)
				join pg_attribute a on a.attrelid = k.conrelid and a.attnum = x.n order by x.at),
			array(select a.attname::text from unnest(k.confkey) with ordinality x(n, at)
				join pg_attribute a on a.attrelid = k.confrelid and a.attnum = x.n order by x.at)
		from pg_constraint k join pg_class c on c.oid = k.conrelid join pg_class p on p.oid = k.confrelid
		where k.contype = 'f' and c.relnamespace = 'public'::regnamespace
		order by c.relname, k.conname`

	seedChecks = `
		select k.conname::text, c.relname::text, pg_get_expr(k.conbin, k.conrelid),
			array(select a.attname::text from pg_attribute a where a.attrelid = k.conrelid and a.attnum = any(k.conkey) order by a.attnum),
			false
		from pg_constraint k join pg_class c on c.oid = k.conrelid
		where k.contype = 'c' and c.relnamespace = 'public'::regnamespace
		union all
		select 'its partition bounds', c.relname::text, pg_get_partition_constraintdef(c.oid),
			array(select a.attname::text from pg_attribute a where a.attrelid = c.oid and exists (
				select from pg_partition_ancestors(c.oid) up join pg_partitioned_table p on p.partrelid = up.relid
					join pg_attribute r on r.attrelid = p.partrelid and r.attnum = any(p.partattrs)
				where r.attname = a.attname) order by a.attnum),
			true
		from pg_class c
		where c.relispartition and c.relkind = 'r' and c.relnamespace = 'public'::regnamespace
			and pg_get_partition_constraintdef(c.oid) is not null
		order by 2, 1`

	protectedRelations = `
		select c.relname::text from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and (c.relrowsecurity
			or (select root.relrowsecurity from pg_class root where root.oid = pg_partition_root(c.oid)))
		order by c.relname`

	oneColumnKeyChecks = `
		select c.relname::text, quote_ident(a.attname), pg_get_expr(k.conbin, k.conrelid)
		from pg_index x join pg_class c on c.oid = x.indrelid
			join pg_attribute a on a.attrelid = c.oid and a.attnum = x.indkey[0]
			join pg_constraint k on k.conrelid = c.oid and k.contype = 'c' and k.convalidated and k.conkey = array[a.attnum]
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
			and x.indisprimary and x.indisvalid and x.indnkeyatts = 1
		order by c.relname, k.conname`
)

type keyCheck struct{ Table, Column, Expression string }

func (k keyCheck) allowsOneValue() bool {
	return k.Expression == k.Column ||
		regexp.MustCompile(`\A\(`+regexp.QuoteMeta(k.Column)+` = (?:-?\d+|true|false|'(?:[^']|'')*'(?:::[a-z ]+)?)\)\z`).MatchString(k.Expression)
}

func oneRowTables(ctx context.Context, tx pgx.Tx) (map[string]string, error) {
	checks, err := collected[keyCheck](ctx, tx, oneColumnKeyChecks)
	if err != nil {
		return nil, fmt.Errorf("read the checks of the one-column primary keys: %w", err)
	}
	oneRow := map[string]string{}
	for _, check := range checks {
		if check.allowsOneValue() {
			oneRow[check.Table] = fmt.Sprintf("primary key (%s), check (%s)", check.Column, check.Expression)
		}
	}
	return oneRow, nil
}

type seedColumn struct {
	Table, Name        string
	NotNull, Generated bool
	Kind, Category     string
	Type               string
	Modifier           int
	Default            string
	Unique             bool
}

type seedKey struct {
	Name, Table, Parent    string
	Columns, ParentColumns []string
}

type seedCheck struct {
	Name, Table, Expression string
	Columns                 []string
	PartitionBounds         bool
}

type seedTable struct {
	name    string
	columns []seedColumn
	keys    []seedKey
	checks  []seedCheck
}

func seedTables(ctx context.Context, tx pgx.Tx) (map[string]*seedTable, error) {
	columns, err := collected[seedColumn](ctx, tx, seedColumns)
	if err != nil {
		return nil, fmt.Errorf("read the columns to seed: %w", err)
	}
	keys, err := collected[seedKey](ctx, tx, seedKeys)
	if err != nil {
		return nil, fmt.Errorf("read the foreign keys to seed: %w", err)
	}
	checks, err := collected[seedCheck](ctx, tx, seedChecks)
	if err != nil {
		return nil, fmt.Errorf("read the check constraints to seed: %w", err)
	}
	tables := map[string]*seedTable{}
	for _, column := range columns {
		if tables[column.Table] == nil {
			tables[column.Table] = &seedTable{name: column.Table}
		}
		tables[column.Table].columns = append(tables[column.Table].columns, column)
	}
	for _, key := range keys {
		if table := tables[key.Table]; table != nil {
			table.keys = append(table.keys, key)
		}
	}
	for _, check := range checks {
		if table := tables[check.Table]; table != nil {
			table.checks = append(table.checks, check)
		}
	}
	return tables, nil
}

func collected[T any](ctx context.Context, tx pgx.Tx, sql string) ([]T, error) {
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[T])
}

func publicTable(name string) string { return pgx.Identifier{"public", name}.Sanitize() }

func seedProtectedTables(ctx context.Context, tx pgx.Tx, oneRow map[string]string) (map[string]tableRows, error) {
	tables, err := seedTables(ctx, tx)
	if err != nil {
		return nil, err
	}
	pending := slices.Sorted(maps.Keys(tables))
	for _, name := range pending {
		if _, err := tx.Exec(ctx, "alter table "+publicTable(name)+" disable trigger user"); err != nil {
			return nil, fmt.Errorf("turn the triggers of %s off: %w", name, err)
		}
	}
	refused := map[string]error{}
	for seeded := true; seeded; {
		seeded = false
		var waiting []string
		for _, name := range pending {
			rows := seededRows
			if oneRow[name] != "" {
				rows = 1
			}
			err := pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error { return seedRows(ctx, savepoint, tables[name], rows) })
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			refused[name] = err
			switch parent := (*missingParent)(nil); {
			case err == nil:
				seeded = true
			case errors.As(err, &parent) || store.ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation):
				waiting = append(waiting, name)
			}
		}
		pending = waiting
	}
	rows, err := tx.Query(ctx, protectedRelations)
	if err != nil {
		return nil, fmt.Errorf("read the protected tables: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the protected tables: %w", err)
	}
	protected := map[string]tableRows{}
	for _, name := range names {
		held, needed := tableRows{oneRow: oneRow[name]}, int64(seededRows)
		if held.oneRow != "" {
			needed = 1
		}
		if err := tx.QueryRow(ctx, "select count(*) from "+publicTable(name)).Scan(&held.held); err != nil {
			return nil, fmt.Errorf("count the rows of %s: %w", name, err)
		}
		if held.held < needed {
			why := refused[name]
			if why == nil {
				why = errors.New("its unique keys take no more of the seed's rows")
			}
			held.refused = fmt.Errorf("it holds %d rows in the check's database, fewer than %d: %w", held.held, needed, why)
		}
		protected[name] = held
	}
	return protected, nil
}

type missingParent struct{ keys, parents []string }

func (m *missingParent) Error() string {
	return fmt.Sprintf("no row of %s meets %s", strings.Join(m.parents, " and "), strings.Join(m.keys, " and "))
}

func seedRows(ctx context.Context, tx pgx.Tx, table *seedTable, rows int) error {
	var held int
	if err := tx.QueryRow(ctx, "select count(*) from "+publicTable(table.name)).Scan(&held); err != nil || held >= rows {
		return err
	}
	choices := map[string][]string{}
	for _, column := range table.columns {
		if column.Generated {
			continue
		}
		if choices[column.Name] = column.choices(table.checks); len(choices[column.Name]) == 0 {
			return fmt.Errorf("the seed has no value for %s, which is of the type %s", column.Name, column.Type)
		}
	}
	empty, err := referToParents(ctx, tx, table, choices)
	if err != nil {
		return err
	}
	chosen, err := meetChecks(ctx, tx, table, choices)
	if errors.Is(err, pgx.ErrNoRows) && empty != nil {
		return empty
	}
	if err != nil {
		return err
	}
	var columns, values []string
	for _, column := range table.columns {
		if !column.Generated {
			columns = append(columns, pgx.Identifier{column.Name}.Sanitize())
			values = append(values, chosen[column.Name])
		}
	}
	_, err = tx.Exec(ctx, fmt.Sprintf("insert into %s (%s) overriding system value select %s from generate_series(1, %d) as seed(n) on conflict do nothing",
		publicTable(table.name), strings.Join(columns, ", "), strings.Join(values, ", "), rows))
	return err
}

var wholeNumber = regexp.MustCompile(`\b\d+\b`)

var seedColumnValues = map[string]string{
	"github_repository_observations.action":              "''",
	"github_repository_observations.previous_repository": "''",
	"github_repository_observations.queried_repository":  "'s' || seed.n",
	"github_repository_observations.repository":          "''",
	"github_repository_observations.source":              "'repository_authority_rest'",
	"near_copy_checks.kind":                              "'issue'",
	"route_roster.sessions":                              "'[]'",
	"text_editions.answered_by":                          "null",
	"text_editions.ask_id":                               "case when seed.n % 2 = 1 then md5('seed ' || seed.n) end",
	"text_editions.comment_id":                           "case when seed.n % 2 = 0 then md5('seed ' || seed.n) end",
	"text_editions.correction_id":                        "null",
	"text_editions.next_part":                            "1",
	"text_editions.number":                               "1",
	"text_editions.part_changed":                         "'{}'",
	"text_editions.part_from":                            "case when seed.n % 2 = 0 then '{}' end",
	"text_editions.part_ids":                             "'{}'",
	"text_editions.part_made":                            "'{}'",
	"text_editions.part_to":                              "case when seed.n % 2 = 0 then '{}' end",
	"text_editions.part_types":                           "'{}'",
	"text_editions.part_words":                           "null",
	"text_editions.place":                                "1",
	"text_editions.replaced_at":                          "null",
	"text_editions.replaced_by":                          "null",
	"text_editions.words":                                "null",
	"text_editions.words_event":                          "null",
	"text_editions.words_in":                             "'item'",
}

func (c seedColumn) choices(checks []seedCheck) []string {
	if fixed, ok := seedColumnValues[c.Table+"."+c.Name]; ok {
		return []string{"(" + fixed + ")::" + c.Type}
	}
	var values []string
	switch c.Kind {
	case "text", "varchar", "bpchar", "name":
		values = []string{"'S' || seed.n", "'s' || seed.n", "lpad(seed.n::text, 40, '0')"}
		for _, check := range checks {
			if slices.Contains(check.Columns, c.Name) {
				values = append(values, sqlString.FindAllString(check.Expression, -1)...)
			}
		}
	case "int2", "int4", "int8", "numeric", "float4", "float8":
		values = []string{"seed.n", "0", "1"}
		for _, check := range checks {
			if check.PartitionBounds && slices.Contains(check.Columns, c.Name) {
				values = append(values, wholeNumber.FindAllString(check.Expression, -1)...)
			}
		}
	case "bool":
		values = []string{"true", "false"}
	case "uuid":
		values = []string{"md5('seed ' || seed.n)"}
	case "bytea":
		values = []string{"sha256(convert_to(seed.n::text, 'UTF8'))"}
	case "tsvector":
		values = []string{"''"}
	case "timestamptz", "timestamp", "date":
		values = []string{"timestamptz '2026-01-01 00:00:00+00' + seed.n * interval '1 day'", "timestamptz '2026-01-02 00:00:00+00' + seed.n * interval '1 day'"}
	case "jsonb", "json":
		values = []string{"'{}'", "'[]'"}
	case "xid8":
		values = []string{"seed.n::text"}
	case "pg_snapshot":
		values = []string{"pg_current_snapshot()"}
	case "vector", "halfvec":
		if c.Modifier > 0 {
			values = []string{"'[" + strings.TrimSuffix(strings.Repeat("1,", c.Modifier), ",") + "]'"}
		}
	default:
		if c.Category == "A" {
			values = []string{"'{}'"}
		}
	}
	varies := strings.Contains(c.Default, "nextval(") || strings.Contains(c.Default, "gen_random_uuid(")
	switch {
	case c.Default != "" && (!c.Unique || varies):
		values = append([]string{c.Default}, values...)
	case c.Default != "":
		values = append(values, c.Default)
	}
	if !c.NotNull {
		at := 0
		if c.Default != "" {
			at = 1
		}
		values = slices.Insert(values, min(at, len(values)), "null")
	}
	for index, value := range values {
		values[index] = "(" + value + ")::" + c.Type
	}
	return values
}

func referToParents(ctx context.Context, tx pgx.Tx, table *seedTable, choices map[string][]string) (empty *missingParent, err error) {
	for shift, keys := range sharingColumns(table.keys, func(key seedKey) []string { return key.Columns }) {
		var names, from, texts, conditions []string
		read, missing := map[string]string{}, &missingParent{}
		for index, key := range keys {
			parent := "seed_parent_" + strconv.Itoa(index)
			from = append(from, publicTable(key.Parent)+" as "+parent)
			missing.keys, missing.parents = append(missing.keys, key.Name), append(missing.parents, key.Parent)
			for position, name := range key.Columns {
				value := parent + "." + pgx.Identifier{key.ParentColumns[position]}.Sanitize()
				if read[name] != "" {
					conditions = append(conditions, value+" = "+read[name])
					continue
				}
				read[name] = value
				names = append(names, name)
				texts = append(texts, value+"::text")
				conditions = append(conditions, value+" is not null")
			}
		}
		rows, err := tx.Query(ctx, fmt.Sprintf("select array[%s] from %s where %s order by 1 limit %d",
			strings.Join(texts, ", "), strings.Join(from, ", "), strings.Join(conditions, " and "), seededRows))
		if err != nil {
			return nil, fmt.Errorf("read the parents that %s name: %w", strings.Join(missing.keys, " and "), err)
		}
		parents, err := pgx.CollectRows(rows, pgx.RowTo[[]string])
		if err != nil {
			return nil, fmt.Errorf("read the parents that %s name: %w", strings.Join(missing.keys, " and "), err)
		}
		for index, name := range names {
			column := table.columns[slices.IndexFunc(table.columns, func(c seedColumn) bool { return c.Name == name })]
			if column.Generated {
				continue
			}
			choices[name] = nil
			if !column.NotNull {
				choices[name] = []string{"null::" + column.Type}
			}
			if len(parents) == 0 {
				empty = missing
				if column.NotNull {
					return nil, empty
				}
				continue
			}
			values := make([]string, len(parents))
			for row, parent := range parents {
				values[row] = "'" + strings.ReplaceAll(parent[index], "'", "''") + "'"
			}
			choices[name] = append(choices[name], fmt.Sprintf("((array[%s]::text[])[1 + (seed.n - 1 + %d) %% %d])::%s",
				strings.Join(values, ", "), shift, len(parents), column.Type))
		}
	}
	return empty, nil
}

func sharingColumns[T any](constraints []T, columnsOf func(T) []string) [][]T {
	var groups [][]T
	for _, constraint := range constraints {
		group, columns := []T{constraint}, columnsOf(constraint)
		groups = slices.DeleteFunc(groups, func(held []T) bool {
			if !slices.ContainsFunc(held, func(other T) bool {
				return slices.ContainsFunc(columnsOf(other), func(column string) bool { return slices.Contains(columns, column) })
			}) {
				return false
			}
			group = append(group, held...)
			return true
		})
		groups = append(groups, group)
	}
	return groups
}

func meetChecks(ctx context.Context, tx pgx.Tx, table *seedTable, choices map[string][]string) (map[string]string, error) {
	chosen := map[string]string{}
	for name, values := range choices {
		chosen[name] = values[0]
	}
	for _, checks := range sharingColumns(table.checks, func(check seedCheck) []string { return check.Columns }) {
		var constraints, columns, tests []string
		for _, check := range checks {
			constraints = append(constraints, check.Name)
			columns = append(columns, check.Columns...)
			tests = append(tests, "("+check.Expression+") is not false")
		}
		slices.Sort(columns)
		columns = slices.Compact(columns)
		names := strings.Join(constraints, ", ")
		combinations := 1
		var sources, candidate, picks []string
		for index, column := range columns {
			if len(choices[column]) == 0 {
				return nil, fmt.Errorf("%s reads %s, which the seed does not write", names, column)
			}
			if combinations *= len(choices[column]); combinations > mostSeedCombination {
				return nil, fmt.Errorf("%s leaves the seed more than %d combinations to try", names, mostSeedCombination)
			}
			var rows []string
			for pick, value := range choices[column] {
				rows = append(rows, fmt.Sprintf("(%d, %s)", pick, value))
			}
			source := "seed_choice_" + strconv.Itoa(index)
			sources = append(sources, fmt.Sprintf("cross join lateral (values %s) as %s(seed_pick, seed_value)", strings.Join(rows, ", "), source))
			candidate = append(candidate, source+".seed_value as "+pgx.Identifier{column}.Sanitize())
			picks = append(picks, source+".seed_pick")
		}
		if len(picks) == 0 {
			continue
		}
		var picked []int
		if err := tx.QueryRow(ctx, fmt.Sprintf(`select array[%[1]s] from (values (1), (%[2]d)) as seed(n) %[3]s
			cross join lateral (select %[4]s) as candidate where %[5]s
			group by %[1]s having count(*) = 2 order by %[6]s, %[1]s limit 1`,
			strings.Join(picks, ", "), seededRows, strings.Join(sources, " "), strings.Join(candidate, ", "),
			strings.Join(tests, " and "), strings.Join(picks, " + "))).Scan(&picked); err != nil {
			return nil, fmt.Errorf("find values that meet %s: %w", names, err)
		}
		for index, column := range columns {
			chosen[column] = choices[column][picked[index]]
		}
	}
	return chosen, nil
}

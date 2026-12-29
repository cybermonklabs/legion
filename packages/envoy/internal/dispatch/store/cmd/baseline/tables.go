package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type column struct {
	Schema, Table, Column string
}

func (c column) String() string {
	if c.Schema == "public" {
		return c.Table + "." + c.Column
	}
	return c.Schema + "." + c.Table + "." + c.Column
}

func sortedColumns(varying map[column][]key) []column {
	return slices.SortedFunc(maps.Keys(varying), func(a, b column) int { return cmp.Compare(a.String(), b.String()) })
}

// key is a row's primary key: its columns' values as text, in the key's column order, as a JSON
// array, so that it is comparable and prints as itself.
type key string

func keyOf(values ...string) key {
	encoded, _ := json.Marshal(values)
	return key(encoded)
}

func (k key) values() []string {
	var values []string
	_ = json.Unmarshal([]byte(k), &values)
	return values
}

type tableInfo struct {
	schema, name string
	sql          string
	columns      []columnInfo
	// key holds the index in columns of each column of the primary key, in the key's order; it is
	// empty where the table has none.
	key []int
}

type columnInfo struct {
	name, sql, typ string
}

func (t tableInfo) column(name string) (columnInfo, bool) {
	i := slices.IndexFunc(t.columns, func(c columnInfo) bool { return c.name == name })
	if i < 0 {
		return columnInfo{}, false
	}
	return t.columns[i], true
}

func (t tableInfo) keyText() string {
	parts := make([]string, len(t.key))
	for i, at := range t.key {
		parts[i] = t.columns[at].sql + "::text"
	}
	return "array[" + strings.Join(parts, ", ") + "]"
}

func (t tableInfo) keyClause(keys []key) (string, error) {
	if len(t.key) == 0 {
		return "", fmt.Errorf("the table %s has no primary key, so no row of it can be named", t.sql)
	}
	names := make([]string, len(t.key))
	for i, at := range t.key {
		names[i] = t.columns[at].sql
	}
	rows := make([]string, len(keys))
	for i, k := range keys {
		values := k.values()
		if len(values) != len(t.key) {
			return "", fmt.Errorf("the key %s of %s has %d values, and its primary key %d columns", k, t.sql, len(values), len(t.key))
		}
		literals := make([]string, len(values))
		for j, value := range values {
			literals[j] = "'" + strings.ReplaceAll(value, "'", "''") + "'::" + t.columns[t.key[j]].typ
		}
		rows[i] = strings.Join(literals, ", ")
		if len(t.key) > 1 {
			rows[i] = "(" + rows[i] + ")"
		}
	}
	left := names[0]
	if len(names) > 1 {
		left = "(" + strings.Join(names, ", ") + ")"
	}
	return left + " IN (" + strings.Join(rows, ", ") + ")", nil
}

func describeTable(ctx context.Context, q pgmigrate.Querier, schema, name string) (tableInfo, error) {
	var oid uint32
	table := tableInfo{schema: schema, name: name}
	if err := q.QueryRow(ctx, `select c.oid, quote_ident(n.nspname) || '.' || quote_ident(c.relname)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relname = $2 and c.relkind in ('r', 'p')`, schema, name).Scan(&oid, &table.sql); err != nil {
		return tableInfo{}, fmt.Errorf("read the table %s.%s: %w", schema, name, err)
	}
	rows, err := q.Query(ctx, `select a.attname, quote_ident(a.attname), format_type(a.atttypid, a.atttypmod),
			coalesce((select k.place from unnest(i.indkey) with ordinality k(attnum, place) where k.attnum = a.attnum), 0)
		from pg_attribute a
		left join pg_index i on i.indrelid = a.attrelid and i.indisprimary
		where a.attrelid = $1 and a.attnum > 0 and not a.attisdropped
		order by a.attnum`, oid)
	if err != nil {
		return tableInfo{}, fmt.Errorf("read the columns of %s: %w", table.sql, err)
	}
	keyPositions := map[int]int{}
	for rows.Next() {
		var c columnInfo
		var position int
		if err := rows.Scan(&c.name, &c.sql, &c.typ, &position); err != nil {
			rows.Close()
			return tableInfo{}, fmt.Errorf("read the columns of %s: %w", table.sql, err)
		}
		if position > 0 {
			keyPositions[position] = len(table.columns)
		}
		table.columns = append(table.columns, c)
	}
	if err := rows.Err(); err != nil {
		return tableInfo{}, fmt.Errorf("read the columns of %s: %w", table.sql, err)
	}
	for _, position := range slices.Sorted(maps.Keys(keyPositions)) {
		table.key = append(table.key, keyPositions[position])
	}
	return table, nil
}

// tableRows is a table read whole: its description and its rows, each cell as text, nil for a
// null, in its key's order, or in the order of their text where it has no key.
type tableRows struct {
	info tableInfo
	rows []row
	at   map[key]int
}

type row struct {
	key   key
	place key
	cells []*string
}

// readTables reads every table a comparison reads of the database databaseURL names: each table of
// every schema dbcompare.UserSchema admits, the version table aside, whose columns are each
// runner's own and whose rows the proof compares on their own. A partitioned table is read through
// its root, which holds every partition's rows, so each row is read once and named by the table a
// statement names.
func readTables(ctx context.Context, databaseURL string) (map[string]*tableRows, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	listed, err := conn.Query(ctx, `select n.nspname, c.relname
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and not c.relispartition and `+dbcompare.UserSchema("n.nspname")+`
			and not (n.nspname = 'public' and c.relname = any($1))
		order by 1, 2`, runnerTables)
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	names, err := pgx.CollectRows(listed, func(r pgx.CollectableRow) ([2]string, error) {
		var name [2]string
		err := r.Scan(&name[0], &name[1])
		return name, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	tables := make(map[string]*tableRows, len(names))
	for _, name := range names {
		info, err := describeTable(ctx, conn, name[0], name[1])
		if err != nil {
			return nil, err
		}
		read, err := readRows(ctx, conn, info)
		if err != nil {
			return nil, err
		}
		tables[column{Schema: name[0], Table: name[1]}.tableName()] = read
	}
	return tables, nil
}

func (c column) tableName() string {
	if c.Schema == "public" {
		return c.Table
	}
	return c.Schema + "." + c.Table
}

func readRows(ctx context.Context, conn *pgx.Conn, info tableInfo) (*tableRows, error) {
	selected := make([]string, len(info.columns))
	for i, c := range info.columns {
		selected[i] = c.sql + "::text"
	}
	if len(info.key) > 0 {
		selected = append(selected, info.keyText())
	}
	query := "select " + strings.Join(selected, ", ") + " from " + info.sql
	if len(info.key) > 0 {
		order := make([]string, len(info.key))
		for i, at := range info.key {
			order[i] = info.columns[at].sql
		}
		query += " order by " + strings.Join(order, ", ")
	}
	rows, err := conn.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read the rows of %s: %w", info.sql, err)
	}
	read := &tableRows{info: info, at: map[key]int{}}
	for rows.Next() {
		cells := make([]*string, len(info.columns))
		targets := make([]any, len(cells), len(cells)+1)
		for i := range cells {
			targets[i] = &cells[i]
		}
		var values []string
		if len(info.key) > 0 {
			targets = append(targets, &values)
		}
		if err := rows.Scan(targets...); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the rows of %s: %w", info.sql, err)
		}
		r := row{cells: cells}
		if len(info.key) > 0 {
			r.key = keyOf(values...)
			r.place = r.key
			read.at[r.place] = len(read.rows)
		}
		read.rows = append(read.rows, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rows of %s: %w", info.sql, err)
	}
	if len(info.key) == 0 {
		slices.SortFunc(read.rows, func(a, b row) int { return cmp.Compare(rowText(a.cells), rowText(b.cells)) })
	}
	return read, nil
}

func readPlacedTables(ctx context.Context, databaseURL string) (map[string]*tableRows, error) {
	tables, err := readTables(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	facts, ok := tables["graph_tuples"]
	if !ok {
		return tables, nil
	}
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	return tables, placeFacts(ctx, conn, facts)
}

func placeFacts(ctx context.Context, conn *pgx.Conn, facts *tableRows) error {
	number := slices.IndexFunc(facts.info.columns, func(c columnInfo) bool { return c.name == "seq" })
	placed, err := conn.Query(ctx, `select seq::text, position::text, array[from_kind, from_id, kind, position::text]
		from (select *, `+dbcompare.GraphFactPosition+` as position from public.graph_tuples `+dbcompare.GraphHistoryWindow+`) fact
		where position is not null`)
	if err != nil {
		return fmt.Errorf("read the histories of graph_tuples: %w", err)
	}
	var seq, position string
	var place []string
	if _, err := pgx.ForEachRow(placed, []any{&seq, &position, &place}, func() error {
		at, ok := facts.at[keyOf(seq)]
		if !ok {
			return fmt.Errorf("no row has the seq %s", seq)
		}
		fact, held := &facts.rows[at], position
		delete(facts.at, fact.place)
		fact.place, fact.cells[number] = keyOf(place...), &held
		facts.at[fact.place] = at
		return nil
	}); err != nil {
		return fmt.Errorf("read the histories of graph_tuples: %w", err)
	}
	return nil
}

// rowText is a row's cells as one text, which tells a null from every string.
func rowText(cells []*string) string {
	encoded, _ := json.Marshal(cells)
	return string(encoded)
}

func cellText(cell *string) string {
	if cell == nil {
		return "null"
	}
	return strconv.Quote(*cell)
}

type cellDifference struct {
	column column
	key    key
	a, b   *string
}

func diffTables(a, b map[string]*tableRows, aLabel, bLabel string, skip func(column, key) bool) ([]cellDifference, []string) {
	var cells []cellDifference
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(a)) {
		if _, ok := b[name]; !ok {
			problems = append(problems, fmt.Sprintf("%s holds the table %s and %s does not", aLabel, name, bLabel))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(b)) {
		ta, ok := a[name]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s holds the table %s and %s does not", bLabel, name, aLabel))
			continue
		}
		tb := b[name]
		if !slices.Equal(ta.info.columns, tb.info.columns) || !slices.Equal(ta.info.key, tb.info.key) {
			problems = append(problems, fmt.Sprintf("%s: the columns or the primary key differ between %s and %s", name, aLabel, bLabel))
			continue
		}
		if len(ta.info.key) == 0 {
			if !slices.EqualFunc(ta.rows, tb.rows, func(x, y row) bool { return rowText(x.cells) == rowText(y.cells) }) {
				problems = append(problems, fmt.Sprintf("%s has no primary key, and its rows differ between %s (%d rows) and %s (%d rows)", name, aLabel, len(ta.rows), bLabel, len(tb.rows)))
			}
			continue
		}
		var alone []string
		for _, ra := range ta.rows {
			at, ok := tb.at[ra.place]
			if !ok {
				alone = append(alone, fmt.Sprintf("row %s is in %s and not in %s", ra.place, aLabel, bLabel))
				continue
			}
			rb := tb.rows[at]
			for i, c := range ta.info.columns {
				if cellText(ra.cells[i]) == cellText(rb.cells[i]) {
					continue
				}
				col := column{Schema: ta.info.schema, Table: ta.info.name, Column: c.name}
				if skip != nil && skip(col, ra.place) {
					continue
				}
				cells = append(cells, cellDifference{column: col, key: ra.place, a: ra.cells[i], b: rb.cells[i]})
			}
		}
		for _, rb := range tb.rows {
			if _, ok := ta.at[rb.place]; !ok {
				alone = append(alone, fmt.Sprintf("row %s is in %s and not in %s", rb.place, bLabel, aLabel))
			}
		}
		alone = append(alone, numbersAlone(ta, tb, aLabel, bLabel)...)
		alone = append(alone, numbersAlone(tb, ta, bLabel, aLabel)...)
		problems = append(problems, capped(name, alone)...)
	}
	return cells, problems
}

func numbersAlone(in, other *tableRows, inLabel, otherLabel string) []string {
	numbers := map[key]bool{}
	for _, r := range other.rows {
		numbers[r.key] = true
	}
	var alone []string
	for _, r := range in.rows {
		if r.place != r.key && !numbers[r.key] {
			alone = append(alone, fmt.Sprintf("the number %s of row %s is in %s and not in %s", r.key, r.place, inLabel, otherLabel))
		}
	}
	return alone
}

const shownPerTable = 10

func capped(table string, problems []string) []string {
	var shown []string
	for i, problem := range problems {
		if i == shownPerTable {
			shown = append(shown, fmt.Sprintf("%s: and %d more", table, len(problems)-shownPerTable))
			break
		}
		shown = append(shown, table+": "+problem)
	}
	return shown
}

func varyingColumns(ctx context.Context, first, second string, read func(context.Context, string) (map[string]*tableRows, error)) (varying map[column][]key, problem string, err error) {
	a, err := read(ctx, first)
	if err != nil {
		return nil, "", err
	}
	b, err := read(ctx, second)
	if err != nil {
		return nil, "", err
	}
	cells, problems := diffTables(a, b, "the first", "the second", nil)
	if len(problems) > 0 {
		return nil, "two databases migrated from empty by one runner differ in more than cells: " + strings.Join(problems, "; "), nil
	}
	varying = map[column][]key{}
	for _, cell := range cells {
		varying[cell.column] = append(varying[cell.column], cell.key)
	}
	return varying, "", nil
}

func skipVarying(varying map[column][]key) func(column, key) bool {
	return func(c column, k key) bool { return slices.Contains(varying[c], k) }
}

// compareRows compares every cell of every table of the databases a and b name, but varying's
// cells, which the kinds' assertions hold instead.
func compareRows(ctx context.Context, aLabel, a, bLabel, b string, varying map[column][]key) ([]finding, error) {
	ta, err := readPlacedTables(ctx, a)
	if err != nil {
		return nil, fmt.Errorf("read the rows of %s: %w", aLabel, err)
	}
	tb, err := readPlacedTables(ctx, b)
	if err != nil {
		return nil, fmt.Errorf("read the rows of %s: %w", bLabel, err)
	}
	cells, problems := diffTables(ta, tb, aLabel, bLabel, skipVarying(varying))
	var findings []finding
	for _, problem := range problems {
		findings = append(findings, finding{"rows", problem})
	}
	byTable := map[string][]string{}
	for _, cell := range cells {
		table := cell.column.tableName()
		byTable[table] = append(byTable[table], fmt.Sprintf("%s of row %s is %s in %s and %s in %s", cell.column.Column, cell.key, cellText(cell.a), aLabel, cellText(cell.b), bLabel))
	}
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		for _, text := range capped(table, byTable[table]) {
			findings = append(findings, finding{"rows", text})
		}
	}
	return findings, nil
}

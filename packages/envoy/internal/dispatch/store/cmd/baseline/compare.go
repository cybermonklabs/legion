package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pmezard/go-difflib/difflib"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type finding struct {
	check, text string
}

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
	info  tableInfo
	rows  []row
	byKey map[key]int
}

type row struct {
	key   key
	cells []*string
}

// declarationsTable is the table in which the runner's step declares each marked build it records,
// built or owed (store/README.md, "The declarations outlive a roll back").
const declarationsTable = "index_build_declarations"

// runnerTables are the tables of schema public the runner creates in its preparation, before it
// applies any migration (store.Store's prepareVersionTable): schema_migrations, which records each
// version, and declarationsTable. The runner writes their rows and no file does, and an empty
// database's preparation has made each of them before its baseline runs, so no baseline holds one:
// one that created it would fail there (SQLSTATE 42P07). The proof compares their rows on their own
// (compareHistoryVersions, compareUpgradeVersions, compareDeclarations).
var runnerTables = []string{"schema_migrations", declarationsTable}

// readTables reads every table a comparison reads of the database databaseURL names: each table of
// every schema but information_schema and those named pg_*, the runner's own tables (runnerTables)
// aside. A partitioned table is read through its root, which holds every partition's rows, so each
// row is read once and named by the table a statement names.
func readTables(ctx context.Context, databaseURL string) (map[string]*tableRows, error) {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	listed, err := conn.Query(ctx, `select n.nspname, c.relname
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and not c.relispartition
			and n.nspname <> 'information_schema' and n.nspname !~ '^pg_'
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
	read := &tableRows{info: info, byKey: map[key]int{}}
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
			read.byKey[r.key] = len(read.rows)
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
			at, ok := tb.byKey[ra.key]
			if !ok {
				alone = append(alone, fmt.Sprintf("row %s is in %s and not in %s", ra.key, aLabel, bLabel))
				continue
			}
			rb := tb.rows[at]
			for i, c := range ta.info.columns {
				if cellText(ra.cells[i]) == cellText(rb.cells[i]) {
					continue
				}
				col := column{Schema: ta.info.schema, Table: ta.info.name, Column: c.name}
				if skip != nil && skip(col, ra.key) {
					continue
				}
				cells = append(cells, cellDifference{column: col, key: ra.key, a: ra.cells[i], b: rb.cells[i]})
			}
		}
		for _, rb := range tb.rows {
			if _, ok := ta.byKey[rb.key]; !ok {
				alone = append(alone, fmt.Sprintf("row %s is in %s and not in %s", rb.key, bLabel, aLabel))
			}
		}
		problems = append(problems, capped(name, alone)...)
	}
	return cells, problems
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

func varyingColumns(ctx context.Context, first, second string) (map[column][]key, error) {
	a, err := readTables(ctx, first)
	if err != nil {
		return nil, err
	}
	b, err := readTables(ctx, second)
	if err != nil {
		return nil, err
	}
	cells, problems := diffTables(a, b, "the first", "the second", nil)
	if len(problems) > 0 {
		return nil, fmt.Errorf("two databases migrated from empty by one runner differ in more than cells: %s", strings.Join(problems, "; "))
	}
	varying := map[column][]key{}
	for _, cell := range cells {
		varying[cell.column] = append(varying[cell.column], cell.key)
	}
	return varying, nil
}

func skipVarying(varying map[column][]key) func(column, key) bool {
	return func(c column, k key) bool { return slices.Contains(varying[c], k) }
}

// compareRows compares every cell of every table of the databases a and b name, but varying's
// cells, which the kinds' assertions hold instead.
func compareRows(ctx context.Context, aLabel, a, bLabel, b string, varying map[column][]key) []finding {
	ta, err := readTables(ctx, a)
	if err != nil {
		return []finding{{"rows", fmt.Sprintf("read the rows of %s: %v", aLabel, err)}}
	}
	tb, err := readTables(ctx, b)
	if err != nil {
		return []finding{{"rows", fmt.Sprintf("read the rows of %s: %v", bLabel, err)}}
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
	return findings
}

// checkCoverage holds baseline's manifest to the pinned input prefix: source, the set of the
// commit it was cut from, with the applied texts its pinned driver reports, through
// the manifest's highest version. Each ordinary file there is named once, with what the runner
// records of it (pgmigrate.CoveredRecord), or with an older baseline's pinned record for a file
// that one names, and nothing else is; and the baseline's version is above every version of source.
func checkCoverage(source []pgmigrate.Migration, baseline pgmigrate.Migration) []finding {
	covers := baseline.Baseline.Covers
	if len(covers) == 0 {
		return []finding{{"coverage", fmt.Sprintf("the baseline %s names no file", baseline.Name)}}
	}
	highest := covers[len(covers)-1].Version
	older := map[int]pgmigrate.Covered{}
	for _, m := range source {
		if m.Baseline != nil {
			for _, c := range m.Baseline.Covers {
				older[c.Version] = c
			}
		}
	}
	named := map[int]pgmigrate.Covered{}
	for _, c := range covers {
		named[c.Version] = c
	}
	var findings []finding
	want := map[int]bool{}
	for _, m := range source {
		if m.Version >= baseline.Version {
			findings = append(findings, finding{"coverage", fmt.Sprintf("version %d of the source commit's set (%s) is not below the baseline's version %d", m.Version, m.Name, baseline.Version)})
		}
		if m.Baseline != nil || m.Version > highest {
			continue
		}
		want[m.Version] = true
		pinned, ok := older[m.Version]
		if !ok {
			pinned = pgmigrate.CoveredRecord(m)
		}
		got, ok := named[m.Version]
		switch {
		case !ok:
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest names no %s, a file of the source commit's set through the cut; want %s", m.Name, pinned.Line())})
		case got != pinned:
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest pins %s; the source commit's runner records %s", got.Line(), pinned.Line())})
		}
	}
	for _, c := range covers {
		if !want[c.Version] {
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest names %s, which is no ordinary file of the source commit's set", c.Line())})
		}
	}
	return findings
}

// checkReleaseCoverage holds baseline's manifest to release, the set of the release its header
// pins, a release production runs: each file it names is an ordinary file of that set. A later
// migration may rely on what a covered file made, such as a key, which only a file every deployed
// database has run holds for sure; the source commit can hold a file no release has shipped.
func checkReleaseCoverage(release []pgmigrate.Migration, baseline pgmigrate.Migration) []finding {
	held := make(map[int]bool, len(release))
	for _, m := range release {
		if m.Baseline == nil {
			held[m.Version] = true
		}
	}
	var findings []finding
	for _, c := range baseline.Baseline.Covers {
		if !held[c.Version] {
			findings = append(findings, finding{"coverage", fmt.Sprintf("the manifest names %s, which is no file of the set of its release %s; a baseline covers only files its release holds", c.Line(), baseline.Baseline.Release)})
		}
	}
	return findings
}

type versionRows struct {
	columns  []string
	rows     map[string][]*string
	versions []string
}

func (v versionRows) cell(version, column string) (*string, bool) {
	i := slices.Index(v.columns, column)
	row, ok := v.rows[version]
	if i < 0 || !ok {
		return nil, false
	}
	return row[i], true
}

func recordCells(identity pgmigrate.Identity, applied string) [][2]string {
	return [][2]string{{"name", identity.Name}, {"checksum", identity.Checksum}, {"applied_checksum", applied}}
}

func versionColumns(ctx context.Context, conn *pgx.Conn) ([]string, error) {
	rows, err := conn.Query(ctx, `select a.attname from pg_attribute a
		where a.attrelid = 'public.schema_migrations'::regclass and a.attnum > 0 and not a.attisdropped
		order by a.attnum`)
	if err != nil {
		return nil, fmt.Errorf("read the columns of schema_migrations: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func readVersionRows(ctx context.Context, databaseURL string, columns []string) (versionRows, error) {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return versionRows{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	has, err := versionColumns(ctx, conn)
	if err != nil {
		return versionRows{}, err
	}
	if columns == nil {
		columns = has
	}
	selected := []string{"version::text"}
	for _, c := range columns {
		if !slices.Contains(has, c) {
			return versionRows{}, fmt.Errorf("schema_migrations has no column %s", c)
		}
		selected = append(selected, pgx.Identifier{c}.Sanitize()+"::text")
	}
	rows, err := conn.Query(ctx, "select "+strings.Join(selected, ", ")+" from public.schema_migrations order by version")
	if err != nil {
		return versionRows{}, fmt.Errorf("read schema_migrations: %w", err)
	}
	read := versionRows{columns: columns, rows: map[string][]*string{}}
	for rows.Next() {
		var version string
		cells := make([]*string, len(columns))
		targets := []any{&version}
		for i := range cells {
			targets = append(targets, &cells[i])
		}
		if err := rows.Scan(targets...); err != nil {
			rows.Close()
			return versionRows{}, fmt.Errorf("read schema_migrations: %w", err)
		}
		read.rows[version] = cells
		read.versions = append(read.versions, version)
	}
	return read, rows.Err()
}

// newColumns logs each column of the version table of the database databaseURL names, labelled
// label, that olderColumns lacks: a later runner's, which its own tests hold, and no comparison's.
func newColumns(ctx context.Context, log io.Writer, label, databaseURL string, olderColumns []string) error {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	has, err := versionColumns(ctx, conn)
	if err != nil {
		return err
	}
	for _, c := range has {
		if !slices.Contains(olderColumns, c) {
			_, _ = fmt.Fprintf(log, "versions: %s's schema_migrations has the column %s, which the older side lacks; it is logged, not compared\n", label, c)
		}
	}
	return nil
}

// compareHistoryVersions holds B's version table to A1's: the baseline's own row is
// pgmigrate.Record's row of the baseline file, each covered row is its pinned record, and every
// other row equals A1's on each of A1's columns but applied_at.
func compareHistoryVersions(ctx context.Context, log io.Writer, a1, b string, baseline pgmigrate.Migration) []finding {
	aRows, err := readVersionRows(ctx, a1, nil)
	if err != nil {
		return []finding{{"versions", fmt.Sprintf("read A1's schema_migrations: %v", err)}}
	}
	if err := newColumns(ctx, log, "B", b, aRows.columns); err != nil {
		return []finding{{"versions", fmt.Sprintf("read B's schema_migrations: %v", err)}}
	}
	compared := slices.DeleteFunc(slices.Clone(aRows.columns), func(c string) bool { return c == "applied_at" })
	bRows, err := readVersionRows(ctx, b, compared)
	if err != nil {
		return []finding{{"versions", fmt.Sprintf("read B's schema_migrations on A1's columns: %v", err)}}
	}
	var findings []finding
	own := strconv.Itoa(baseline.Version)
	if _, ok := bRows.rows[own]; !ok {
		findings = append(findings, finding{"versions", fmt.Sprintf("B records no row of the baseline's version %s", own)})
	}
	for _, cell := range recordCells(baseline.RecordedIdentity(), baseline.AppliedChecksum()) {
		if got, ok := bRows.cell(own, cell[0]); ok && cellText(got) != cellText(&cell[1]) {
			findings = append(findings, finding{"versions", fmt.Sprintf("version %s, the baseline's own row: %s is %s in B; Record writes %s", own, cell[0], cellText(got), cellText(&cell[1]))})
		}
	}
	for _, c := range baseline.Baseline.Covers {
		version := strconv.Itoa(c.Version)
		for _, cell := range recordCells(c.Identity, c.Applied) {
			if got, ok := bRows.cell(version, cell[0]); ok && cellText(got) != cellText(&cell[1]) {
				findings = append(findings, finding{"versions", fmt.Sprintf("version %s, which the baseline covers: %s is %s in B; the manifest pins %s", version, cell[0], cellText(got), cellText(&cell[1]))})
			}
		}
	}
	for _, version := range aRows.versions {
		got, ok := bRows.rows[version]
		if !ok {
			findings = append(findings, finding{"versions", fmt.Sprintf("version %s: A1 records it and B does not", version)})
			continue
		}
		for i, column := range compared {
			if want, _ := aRows.cell(version, column); cellText(got[i]) != cellText(want) {
				findings = append(findings, finding{"versions", fmt.Sprintf("version %s: %s is %s in A1 and %s in B", version, column, cellText(want), cellText(got[i]))})
			}
		}
	}
	for _, version := range bRows.versions {
		if _, ok := aRows.rows[version]; !ok && version != own {
			findings = append(findings, finding{"versions", fmt.Sprintf("version %s: B records it and A1 does not", version)})
		}
	}
	return findings
}

// compareUpgradeVersions holds C's version table to C0's, the rows the release recorded: each C0
// row stays on C0's columns, applied_at among them, but for the identity Reconcile fills into a
// row that records no name; and C's new rows are exactly the versions of head C0 lacked.
func compareUpgradeVersions(ctx context.Context, log io.Writer, c string, c0 versionRows, head []pgmigrate.Migration) []finding {
	if err := newColumns(ctx, log, "C", c, c0.columns); err != nil {
		return []finding{{"versions", fmt.Sprintf("read C's schema_migrations: %v", err)}}
	}
	cRows, err := readVersionRows(ctx, c, c0.columns)
	if err != nil {
		return []finding{{"versions", fmt.Sprintf("read C's schema_migrations on C0's columns: %v", err)}}
	}
	byVersion := map[string]pgmigrate.Migration{}
	for _, m := range head {
		byVersion[strconv.Itoa(m.Version)] = m
	}
	var findings []finding
	for _, version := range c0.versions {
		got, ok := cRows.rows[version]
		if !ok {
			findings = append(findings, finding{"versions", fmt.Sprintf("version %s: C0 records it and C does not", version)})
			continue
		}
		want := slices.Clone(c0.rows[version])
		if name, ok := c0.cell(version, "name"); ok && name == nil {
			if m, ok := byVersion[version]; ok {
				filled := m.RecordedIdentity()
				want[slices.Index(c0.columns, "name")] = &filled.Name
				if i := slices.Index(c0.columns, "checksum"); i >= 0 {
					want[i] = &filled.Checksum
				}
			}
		}
		for i, column := range c0.columns {
			if cellText(got[i]) != cellText(want[i]) {
				findings = append(findings, finding{"versions", fmt.Sprintf("version %s: %s is %s in C0 and %s in C", version, column, cellText(want[i]), cellText(got[i]))})
			}
		}
	}
	for _, m := range head {
		version := strconv.Itoa(m.Version)
		if _, recorded := c0.rows[version]; !recorded {
			if _, ok := cRows.rows[version]; !ok {
				findings = append(findings, finding{"versions", fmt.Sprintf("version %s (%s): C0 lacked it, and C records no row of it", version, m.Name)})
			}
		}
	}
	for _, version := range cRows.versions {
		_, recorded := c0.rows[version]
		_, inHead := byVersion[version]
		if !recorded && !inHead {
			findings = append(findings, finding{"versions", fmt.Sprintf("version %s: C records it, and it is neither C0's nor a file of this set", version)})
		}
	}
	return findings
}

// declaration is a row of declarationsTable on every column but owed_since: the time of the
// transaction that recorded its build, which each database writes at its own run, as
// schema_migrations' applied_at, and which no file writes.
type declaration struct {
	version     int
	table       string
	uniqueBuild bool
}

func (d declaration) String() string {
	return fmt.Sprintf("version %d, table %s, unique_build %t", d.version, d.table, d.uniqueBuild)
}

func declaredText(d declaration, ok bool) string {
	if !ok {
		return "no row"
	}
	return d.String()
}

// declaredIndex is the key of declarationsTable: an index's schema and name.
type declaredIndex struct {
	schema, name string
}

func (i declaredIndex) String() string {
	return i.schema + "." + i.name
}

// readDeclarations reads the rows of declarationsTable of the database databaseURL names, and logs,
// labelled label, a database that holds no such table: a runner from before the table migrated it,
// and declared nothing.
func readDeclarations(ctx context.Context, log io.Writer, label, databaseURL string) (map[declaredIndex]declaration, error) {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	declared := map[declaredIndex]declaration{}
	var held bool
	if err := conn.QueryRow(ctx, "select to_regclass($1) is not null", "public."+declarationsTable).Scan(&held); err != nil {
		return nil, fmt.Errorf("find %s: %w", declarationsTable, err)
	}
	if !held {
		_, _ = fmt.Fprintf(log, "declarations: %s holds no %s: a runner from before the table migrated it\n", label, declarationsTable)
		return declared, nil
	}
	rows, err := conn.Query(ctx, "select schema, index_name, version, table_name, unique_build from public."+declarationsTable)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", declarationsTable, err)
	}
	var index declaredIndex
	var d declaration
	if _, err := pgx.ForEachRow(rows, []any{&index.schema, &index.name, &d.version, &d.table, &d.uniqueBuild}, func() error {
		declared[index] = d
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read %s: %w", declarationsTable, err)
	}
	return declared, nil
}

// declarationRunners says which runners applied, on the two sides compareDeclarations compares,
// the steps whose rows it compares.
type declarationRunners bool

const (
	// oneRunner: this binary's runner, over one set, on both sides, so both declared the same
	// builds, and a row only one side holds is a finding.
	oneRunner declarationRunners = true
	// twoRunners: the source commit's runner on one side and this binary's on the other. Each
	// leaves out the indexes its own lists retire or no longer owe, and one from before
	// declarationsTable declares none, so a row only one side holds is logged, not compared.
	twoRunners declarationRunners = false
)

// compareDeclarations holds the declarations (declarationsTable) of built, a database whose run
// started from the baseline and then applied the steps builtSteps, to those of other, whose run
// applied otherSteps. A baseline runs no marked build, so built holds no row of a version outside
// builtSteps. Of the versions both runs applied as steps, each row equals the other side's row of
// its index on every column but owed_since, and a row only one side holds is a finding or logged,
// as runners says. Every other row is logged: it is of a file the baseline covers, which built's
// run did not apply, or of one that an earlier runner applied in other before its run.
func compareDeclarations(ctx context.Context, log io.Writer, otherLabel, other, builtLabel, built string, otherSteps, builtSteps map[int]bool, runners declarationRunners) []finding {
	otherRows, err := readDeclarations(ctx, log, otherLabel, other)
	if err != nil {
		return []finding{{"declarations", fmt.Sprintf("read the declarations of %s: %v", otherLabel, err)}}
	}
	builtRows, err := readDeclarations(ctx, log, builtLabel, built)
	if err != nil {
		return []finding{{"declarations", fmt.Sprintf("read the declarations of %s: %v", builtLabel, err)}}
	}
	indexes := slices.Collect(maps.Keys(otherRows))
	for index := range builtRows {
		if _, ok := otherRows[index]; !ok {
			indexes = append(indexes, index)
		}
	}
	slices.SortFunc(indexes, func(a, b declaredIndex) int { return cmp.Compare(a.String(), b.String()) })
	var findings []finding
	for _, index := range indexes {
		o, inOther := otherRows[index]
		b, inBuilt := builtRows[index]
		otherCompared := inOther && otherSteps[o.version] && builtSteps[o.version]
		builtCompared := inBuilt && otherSteps[b.version] && builtSteps[b.version]
		shown := fmt.Sprintf("the build of %s: %s in %s, %s in %s", index, declaredText(o, inOther), otherLabel, declaredText(b, inBuilt), builtLabel)
		switch {
		case inBuilt && !builtSteps[b.version]:
			findings = append(findings, finding{"declarations", fmt.Sprintf("%s; %s's run applied version %d as no step, and a baseline runs no marked build", shown, builtLabel, b.version)})
		case otherCompared && builtCompared && o == b:
		case otherCompared && builtCompared, runners == oneRunner && (otherCompared || builtCompared):
			findings = append(findings, finding{"declarations", shown})
		default:
			_, _ = fmt.Fprintf(log, "declarations: %s; logged, not compared\n", shown)
		}
	}
	return findings
}

// stepVersions is the version of each step of plan.
func stepVersions(plan pgmigrate.Plan) map[int]bool {
	versions := make(map[int]bool, len(plan.Steps))
	for _, m := range plan.Steps {
		versions[m.Version] = true
	}
	return versions
}

// restrictKey is the key of each dump this command takes: PostgreSQL 18's pg_dump opens a plain
// dump with `\restrict <key>` and draws a random key where none is given, which two dumps of one
// database would then differ on.
const restrictKey = "baseline"

// dumpFlags are the flags of every pg_dump this command takes, so its bytes depend on no default of
// pg_dump's: no owner, privileges, comments or statistics, which the cut refuses a set to need
// (refuseWhatTheDumpDrops), rows as INSERTs with their columns, and none of the runner's own tables
// (runnerTables), which each runner creates itself.
var dumpFlags = func() []string {
	flags := []string{
		"--no-owner", "--no-privileges", "--no-comments", "--no-statistics", "--column-inserts",
		"--restrict-key=" + restrictKey,
	}
	for _, table := range runnerTables {
		flags = append(flags, "--exclude-table=public."+table)
	}
	return flags
}()

func pgDump(ctx context.Context, databaseURL string, args ...string) (string, error) {
	return postgresClient(ctx, "pg_dump", strings.Join(args, " ")+" of the database", append(append(slices.Clone(dumpFlags), args...), "--dbname="+databaseURL)...)
}

// postgresClient runs program, one of PostgreSQL 18's client programs, with args, and answers its
// standard output. Its error names the run by shown, never by args, which can hold a URL with its
// password.
func postgresClient(ctx context.Context, program, shown string, args ...string) (string, error) {
	path, err := exec.LookPath(program)
	if err != nil {
		return "", fmt.Errorf("%w: install PostgreSQL 18's client (postgresql-client-18)", err)
	}
	var stdout, stderr bytes.Buffer
	run := exec.CommandContext(ctx, path, args...)
	run.Stdout, run.Stderr = &stdout, &stderr
	if err := run.Run(); err != nil {
		// The clients' messages name the server and the database, never the password.
		return "", fmt.Errorf("%s %s: %w\n%s", program, shown, err, stderr.String())
	}
	return stdout.String(), nil
}

// roundTrip is the schema of the database databaseURL names, labelled label, after one dump and
// load: pg_dump --schema-only with dumpFlags, its own session lines kept, check_function_bodies
// off among them, loaded whole into a scratch database by psql in one transaction, whose
// dbcompare.SchemaDump it answers. A load parses back some expressions pg_dump prints in another
// form of the same meaning (a row-wise `is distinct from` as flat ORs), and a dump of a database
// loaded from a dump equals that dump, so two databases compare equal after one trip each where
// they hold the same schema. It logs every line of the database's own SchemaDump the trip
// absorbed, and every line it added, the runner's own tables' among them.
func roundTrip(ctx context.Context, log io.Writer, label, databaseURL string) (string, error) {
	dump, err := pgDump(ctx, databaseURL, "--schema-only")
	if err != nil {
		return "", err
	}
	program, err := exec.LookPath("psql")
	if err != nil {
		return "", fmt.Errorf("%w: install PostgreSQL 18's client (postgresql-client-18)", err)
	}
	copied, err := createDatabase(ctx, databaseURL, "baseline_round_trip")
	if err != nil {
		return "", err
	}
	defer func() { _ = copied.drop(ctx, databaseURL) }()
	var stderr bytes.Buffer
	load := exec.CommandContext(ctx, program, "--no-psqlrc", "--quiet", "--single-transaction", "-v", "ON_ERROR_STOP=1", "--dbname="+copied.url)
	load.Stdin, load.Stdout, load.Stderr = strings.NewReader(dump), io.Discard, &stderr
	if err := load.Run(); err != nil {
		return "", fmt.Errorf("load the schema dump of %s into a scratch database: %w\n%s", label, err, stderr.String())
	}
	schema, err := dbcompare.SchemaDump(ctx, copied.url)
	if err != nil {
		return "", err
	}
	own, err := dbcompare.SchemaDump(ctx, databaseURL)
	if err != nil {
		return "", err
	}
	_, _ = fmt.Fprintf(log, "schema: the lines one dump-and-load round trip of %s absorbed (-) and added (+):\n", label)
	writeWholeDiff(log, label, own, label+" after the round trip", schema)
	return schema, nil
}

func writeWholeDiff(w io.Writer, aName, a, bName, b string) {
	if a == b {
		_, _ = fmt.Fprintln(w, "(none)")
		return
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: difflib.SplitLines(strings.TrimSuffix(a, "\n")), B: difflib.SplitLines(strings.TrimSuffix(b, "\n")),
		FromFile: aName, ToFile: bName, Context: 0,
	})
	if err != nil {
		_, _ = fmt.Fprintf(w, "the texts differ, and their diff failed: %v\n", err)
		return
	}
	_, _ = io.WriteString(w, diff)
}

func compareSchemas(ctx context.Context, log io.Writer, aLabel, a, bLabel, b string) []finding {
	aSchema, err := roundTrip(ctx, log, aLabel, a)
	if err != nil {
		return []finding{{"schema", err.Error()}}
	}
	bSchema, err := roundTrip(ctx, log, bLabel, b)
	if err != nil {
		return []finding{{"schema", err.Error()}}
	}
	if diff := dbcompare.SchemaDiff(aSchema, bSchema); diff != "" {
		return []finding{{"schema", fmt.Sprintf("the schemas of %s (-) and %s (+) differ after one round trip of each:\n%s", aLabel, bLabel, diff)}}
	}
	return nil
}

// catalogFacts are what a schema dump does not show: the extensions' versions, the indexes that are
// not valid or not ready, each sequence's state, and the indexes of each table but the runner's own
// (runnerTables) in the order of their OIDs, the order the planner reads them in and breaks a tie
// of two plans' costs by.
type catalogFacts struct {
	extensions map[string]string
	invalid    []string
	sequences  map[string]string
	indexes    map[string][]string
}

// indexOrder is how compareCatalogs compares each table's indexes. Two databases a runner built
// from empty build them in one order, so the history half compares that order (inOIDOrder). A
// database a release migrated and this runner then moved forward builds a late lower-version
// file's index after the indexes of higher files, and holds the right schema all the same, so the
// upgrade half compares only which indexes each table has (asASet); the schema check compares
// their definitions in both halves.
type indexOrder bool

const (
	inOIDOrder indexOrder = true
	asASet     indexOrder = false
)

func readCatalog(ctx context.Context, databaseURL string) (catalogFacts, error) {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return catalogFacts{}, err
	}
	defer func() { _ = conn.Close(ctx) }()
	facts := catalogFacts{extensions: map[string]string{}, sequences: map[string]string{}, indexes: map[string][]string{}}
	pairs := func(query string, into map[string]string) error {
		rows, err := conn.Query(ctx, query)
		if err != nil {
			return err
		}
		read, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
			var pair [2]string
			err := r.Scan(&pair[0], &pair[1])
			return pair, err
		})
		for _, pair := range read {
			into[pair[0]] = pair[1]
		}
		return err
	}
	if err := pairs("select extname, extversion from pg_extension", facts.extensions); err != nil {
		return catalogFacts{}, fmt.Errorf("read the extensions: %w", err)
	}
	rows, err := conn.Query(ctx, "select indexrelid::regclass::text from pg_index where not indisvalid or not indisready order by 1")
	if err != nil {
		return catalogFacts{}, fmt.Errorf("read the indexes: %w", err)
	}
	if facts.invalid, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return catalogFacts{}, fmt.Errorf("read the indexes: %w", err)
	}
	rows, err = conn.Query(ctx, `select i.indrelid::regclass::text, i.indexrelid::regclass::text
		from pg_index i join pg_class c on c.oid = i.indrelid join pg_namespace n on n.oid = c.relnamespace
		where n.nspname <> 'information_schema' and n.nspname !~ '^pg_' and not (n.nspname = 'public' and c.relname = any($1))
		order by i.indrelid, i.indexrelid`, runnerTables)
	if err != nil {
		return catalogFacts{}, fmt.Errorf("read the indexes' order: %w", err)
	}
	indexes, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		err := r.Scan(&pair[0], &pair[1])
		return pair, err
	})
	if err != nil {
		return catalogFacts{}, fmt.Errorf("read the indexes' order: %w", err)
	}
	for _, pair := range indexes {
		facts.indexes[pair[0]] = append(facts.indexes[pair[0]], pair[1])
	}
	sequences := map[string]string{}
	if err := pairs(`select c.oid::regclass::text, quote_ident(n.nspname) || '.' || quote_ident(c.relname)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'S' and n.nspname <> 'information_schema' and n.nspname !~ '^pg_'`, sequences); err != nil {
		return catalogFacts{}, fmt.Errorf("read the sequences: %w", err)
	}
	for name, sql := range sequences {
		var last int64
		var called bool
		if err := conn.QueryRow(ctx, "select last_value, is_called from "+sql).Scan(&last, &called); err != nil {
			return catalogFacts{}, fmt.Errorf("read the sequence %s: %w", name, err)
		}
		facts.sequences[name] = fmt.Sprintf("last_value %d, is_called %t", last, called)
	}
	return facts, nil
}

func compareCatalogs(ctx context.Context, aLabel, a, bLabel, b string, order indexOrder) []finding {
	fa, err := readCatalog(ctx, a)
	if err != nil {
		return []finding{{"extensions", fmt.Sprintf("read the catalog of %s: %v", aLabel, err)}}
	}
	fb, err := readCatalog(ctx, b)
	if err != nil {
		return []finding{{"extensions", fmt.Sprintf("read the catalog of %s: %v", bLabel, err)}}
	}
	var findings []finding
	differ := func(check, what string, x, y map[string]string) {
		names := slices.Collect(maps.Keys(x))
		for name := range y {
			if _, ok := x[name]; !ok {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			vx, okx := x[name]
			vy, oky := y[name]
			if okx != oky || vx != vy {
				findings = append(findings, finding{check, fmt.Sprintf("%s %s: %s in %s, %s in %s", what, name, orAbsent(vx, okx), aLabel, orAbsent(vy, oky), bLabel)})
			}
		}
	}
	differ("extensions", "extension", fa.extensions, fb.extensions)
	differ("sequences", "sequence", fa.sequences, fb.sequences)
	indexesOf, what := func(names []string) string { return strings.Join(names, ", ") }, "the indexes, in the order of their OIDs, of"
	if order == asASet {
		indexesOf, what = func(names []string) string { return strings.Join(slices.Sorted(slices.Values(names)), ", ") }, "the indexes of"
	}
	aIndexes, bIndexes := map[string]string{}, map[string]string{}
	for table, names := range fa.indexes {
		aIndexes[table] = indexesOf(names)
	}
	for table, names := range fb.indexes {
		bIndexes[table] = indexesOf(names)
	}
	differ("indexes", what, aIndexes, bIndexes)
	for _, index := range fa.invalid {
		findings = append(findings, finding{"indexes", fmt.Sprintf("the index %s of %s is not valid or not ready", index, aLabel)})
	}
	for _, index := range fb.invalid {
		findings = append(findings, finding{"indexes", fmt.Sprintf("the index %s of %s is not valid or not ready", index, bLabel)})
	}
	return findings
}

// compareIndexUse finds each index of built, a database the baseline built, that has
// pg_index.indcheckxmin while the same index of other, which the files migrated, has not: the
// planner leaves such an index out of every plan while a transaction that holds a transaction ID
// older than its pg_index row runs in any database of the server, so built would plan otherwise
// than other on a busy server. An index gets it where its build meets a row a HOT update left
// dead, in the build's own transaction or while a running transaction may still see it, as indexes
// of a baseline whose UPDATE statements run before its indexes can.
func compareIndexUse(ctx context.Context, builtLabel, built, otherLabel, other string) []finding {
	builtHeld, err := indexesHoldingXmin(ctx, built)
	if err != nil {
		return []finding{{"indexes", fmt.Sprintf("read which indexes of %s have indcheckxmin: %v", builtLabel, err)}}
	}
	otherHeld, err := indexesHoldingXmin(ctx, other)
	if err != nil {
		return []finding{{"indexes", fmt.Sprintf("read which indexes of %s have indcheckxmin: %v", otherLabel, err)}}
	}
	var findings []finding
	for _, name := range builtHeld {
		if !slices.Contains(otherHeld, name) {
			findings = append(findings, finding{"indexes", fmt.Sprintf("the index %s of %s has indcheckxmin, so a transaction that holds a transaction ID older than its pg_index row keeps it out of plans, and the same index of %s has not", name, builtLabel, otherLabel)})
		}
	}
	return findings
}

// indexesHoldingXmin is the name of each index of the database databaseURL names that has
// pg_index.indcheckxmin, in name order.
func indexesHoldingXmin(ctx context.Context, databaseURL string) ([]string, error) {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, "select indexrelid::regclass::text from pg_index where indcheckxmin order by 1")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func orAbsent(value string, ok bool) string {
	if !ok {
		return "absent"
	}
	return value
}

func checkKinds(ctx context.Context, labelled [][2]string, varying map[column][]key, found map[column]varyingKind) []finding {
	var findings []finding
	for _, database := range labelled {
		for _, c := range sortedColumns(varying) {
			k, ok := found[c]
			if !ok {
				continue
			}
			held, err := checkKind(ctx, database[1], database[0], c, k, varying[c])
			if err != nil {
				findings = append(findings, finding{"assertion", fmt.Sprintf("%s in %s: %v", c, database[0], err)})
				continue
			}
			findings = append(findings, held...)
		}
	}
	return findings
}

func varyingAndKinds(ctx context.Context, log io.Writer, first, second string, migrations []pgmigrate.Migration) (map[column][]key, map[column]varyingKind, []finding) {
	varying, err := varyingColumns(ctx, first, second)
	if err != nil {
		return nil, nil, []finding{{"varying", err.Error()}}
	}
	found, records, problems := kindsOf(migrations, varying)
	for _, record := range records {
		_, _ = fmt.Fprintln(log, record)
	}
	var findings []finding
	for _, problem := range problems {
		findings = append(findings, finding{"kind", problem.Error()})
	}
	return varying, found, findings
}

func compareHistory(ctx context.Context, log io.Writer, a1, a2, b string, bMigrated error, source []pgmigrate.Migration, baseline pgmigrate.Migration) []finding {
	findings := checkCoverage(source, baseline)
	if bMigrated != nil {
		return append(findings, finding{"migration", fmt.Sprintf("this binary's runner did not migrate B over the source commit's files and the baseline: %v", bMigrated)})
	}
	varying, found, kindFindings := varyingAndKinds(ctx, log, a1, a2, source)
	findings = append(findings, kindFindings...)
	if varying == nil {
		return findings
	}
	findings = append(findings, checkKinds(ctx, [][2]string{{"A1", a1}, {"B", b}}, varying, found)...)
	findings = append(findings, compareRows(ctx, "A1", a1, "B", b, varying)...)
	findings = append(findings, compareSchemas(ctx, log, "A1", a1, "B", b)...)
	findings = append(findings, compareCatalogs(ctx, "A1", a1, "B", b, inOIDOrder)...)
	findings = append(findings, compareIndexUse(ctx, "B", b, "A1", a1)...)
	findings = append(findings, compareHistoryVersions(ctx, log, a1, b, baseline)...)
	a1Steps := stepVersions(pgmigrate.PlanRun(source, nil, pgmigrate.Through(math.MaxInt)))
	bSteps := stepVersions(pgmigrate.PlanRun(append(slices.Clone(source), baseline), nil, pgmigrate.Through(math.MaxInt)))
	return append(findings, compareDeclarations(ctx, log, "A1", a1, "B", b, a1Steps, bSteps, twoRunners)...)
}

func compareUpgrade(ctx context.Context, log io.Writer, c string, c0 versionRows, cMigrated error, fresh1, fresh2 string, source []pgmigrate.Migration, baseline pgmigrate.Migration, head []pgmigrate.Migration) []finding {
	findings := checkCoverage(source, baseline)
	recorded := map[int]bool{}
	for _, version := range c0.versions {
		v, err := strconv.Atoi(version)
		if err != nil {
			return append(findings, finding{"plan", fmt.Sprintf("C0 records the version %q, which is no number", version)})
		}
		recorded[v] = true
	}
	plan := pgmigrate.PlanRun(head, recorded, pgmigrate.Through(math.MaxInt))
	if plan.Baseline != nil {
		findings = append(findings, finding{"plan", fmt.Sprintf("the plan of this set over C0's %d versions runs the baseline %s", len(recorded), plan.Baseline.Name)})
	}
	if cMigrated != nil {
		return append(findings, finding{"migration", fmt.Sprintf("this binary's migration of C failed: %v", cMigrated)})
	}
	findings = append(findings, compareUpgradeVersions(ctx, log, c, c0, head)...)
	varying, found, kindFindings := varyingAndKinds(ctx, log, fresh1, fresh2, head)
	findings = append(findings, kindFindings...)
	if varying == nil {
		return findings
	}
	findings = append(findings, checkKinds(ctx, [][2]string{{"C", c}, {"the fresh database", fresh1}}, varying, found)...)
	findings = append(findings, compareRows(ctx, "the fresh database", fresh1, "C", c, varying)...)
	findings = append(findings, compareSchemas(ctx, log, "the fresh database", fresh1, "C", c)...)
	findings = append(findings, compareCatalogs(ctx, "the fresh database", fresh1, "C", c, asASet)...)
	findings = append(findings, compareIndexUse(ctx, "the fresh database", fresh1, "C", c)...)
	freshSteps := stepVersions(pgmigrate.PlanRun(head, nil, pgmigrate.Through(math.MaxInt)))
	findings = append(findings, compareDeclarations(ctx, log, "C", c, "the fresh database", fresh1, stepVersions(plan), freshSteps, oneRunner)...)
	for _, database := range [][2]string{{"C", c}, {"the fresh database", fresh1}} {
		findings = append(findings, checkNothingOwed(ctx, database[0], database[1], head)...)
	}
	return findings
}

func checkNothingOwed(ctx context.Context, label, databaseURL string, head []pgmigrate.Migration) []finding {
	conn, err := connect(ctx, databaseURL)
	if err != nil {
		return []finding{{"pending", fmt.Sprintf("check the versions of %s: %v", label, err)}}
	}
	defer func() { _ = conn.Close(ctx) }()
	check, err := pgmigrate.CheckVersions(ctx, conn, head, "schema_migrations")
	if err != nil {
		return []finding{{"pending", fmt.Sprintf("check the versions of %s: %v", label, err)}}
	}
	var findings []finding
	if len(check.Pending) > 0 {
		findings = append(findings, finding{"pending", fmt.Sprintf("%s owes %s", label, strings.Join(check.Pending, ", "))})
	}
	for _, refusal := range check.Refusals {
		findings = append(findings, finding{"pending", fmt.Sprintf("%s: the runner refuses %v", label, refusal)})
	}
	return findings
}

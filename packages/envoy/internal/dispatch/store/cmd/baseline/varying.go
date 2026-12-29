package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// kind is a kind of value that differs between two replays of a set: the functions whose call in
// a migration's statement writes it, the expression a baseline computes it again with in its
// load's transaction, the fixed literal the cut's dump carries in its place, so that two cuts write
// the same bytes, and the assertion that holds of it on a replay and on a database that computes it
// again. A varying column takes its kind from the functions its sources call (kindOf), never from
// its name, so a later file that writes one of these functions into a new column needs no change
// here, and a column whose sources call none stops the cut and the proof until a kind holds it.
type kind struct {
	name       string
	calls      []string
	expression string
	literal    string
	assertion  string
	// holds is the assertion as an SQL condition over cell, the cell's column of the row named
	// row, where versions are those of the files whose statements write the column. A null cell
	// fails it: the condition is false or null there, and checkKind reads null as false.
	holds func(row, cell string, versions []int) string
	// covers names the kinds whose values also meet this kind's assertion: a column whose sources
	// call the functions of this kind and of a kind it covers takes this kind.
	covers []*kind
}

// transactionTime is a value of the time of the transaction that wrote it. The runner records each
// file in the file's own transaction and a baseline's every row in the baseline's, so on a replay
// and on a database that computes it again it equals the applied_at of a row of that database's
// version table, which a value frozen at another database's time matches none of.
var transactionTime = kind{
	name:       "transaction time",
	calls:      []string{"now", "current_timestamp", "transaction_timestamp"},
	expression: "now()",
	literal:    "'2000-01-01 00:00:00+00'",
	assertion:  "equals the applied_at of a schema_migrations row of the same database",
	holds: func(_, cell string, _ []int) string {
		return "exists (select from public.schema_migrations m where m.applied_at = " + cell + ")"
	},
}

// transactionID is the id of the transaction that wrote the row, which a reader compares with the
// snapshot's horizon to wait for the transactions older than the row: a frozen one can lie in the
// loading server's future, where that wait never ends. On a replay and on a database that computes
// it again, the transaction that wrote the value is the one that wrote the row's version, so its
// low 32 bits are the row's xmin, and it committed. pg_xact_status is read only where the bits
// match, since it raises on a transaction id in the server's future.
var transactionID = kind{
	name:       "transaction id",
	calls:      []string{"pg_current_xact_id"},
	expression: "pg_current_xact_id()",
	literal:    "'0'",
	assertion:  "its low 32 bits equal the row's xmin, and pg_xact_status of it is committed",
	holds: func(row, cell string, _ []int) string {
		return "case when " + cell + "::text::bigint % 4294967296 = " + row + ".xmin::text::bigint then pg_xact_status(" + cell + ") = 'committed' end"
	},
}

// clockTime is a value of a clock read inside a transaction that writes it: the transaction of a
// file whose statement writes it, which starts at the applied_at of the row the runner records of
// that file, or a later one, such as an update a file's trigger stamps. So it lies at or after the
// applied_at of one of those files' rows, and no later than the check. A baseline records each
// file it covers in its load's transaction, where its own statements compute the value again. A
// value frozen before the writing file ran lies before that row's applied_at. A value of now()
// that a writing file stores equals that file's applied_at, so this kind covers transactionTime.
var clockTime = kind{
	name:       "clock time",
	calls:      []string{"clock_timestamp", "statement_timestamp"},
	expression: "clock_timestamp()",
	literal:    "'2000-01-01 00:00:00+00'",
	assertion:  "lies at or after the applied_at of the schema_migrations row of a file that writes it, and no later than the check",
	holds: func(_, cell string, versions []int) string {
		listed := make([]string, len(versions))
		for i, version := range versions {
			listed[i] = strconv.Itoa(version)
		}
		return "exists (select from public.schema_migrations m where m.version = any (array[" + strings.Join(listed, ", ") + "]::bigint[]) and m.applied_at <= " + cell + ") and " + cell + " <= clock_timestamp()"
	},
	covers: []*kind{&transactionTime},
}

var kinds = []*kind{&transactionTime, &transactionID, &clockTime}

// varyingKind is the kind of a varying column and the versions of the files whose statements
// write it, which clockTime's assertion reads.
type varyingKind struct {
	*kind
	versions []int
}

func kindOf(c column, sources []pgmigrate.ColumnSource) (*kind, error) {
	var matched []*kind
	for _, k := range kinds {
		for _, source := range sources {
			if slices.ContainsFunc(source.Calls, func(call string) bool { return slices.Contains(k.calls, call) }) {
				matched = append(matched, k)
				break
			}
		}
	}
	var found []*kind
	for _, k := range matched {
		if !slices.ContainsFunc(matched, func(other *kind) bool { return slices.Contains(other.covers, k) }) {
			found = append(found, k)
		}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	var names []string
	for _, k := range kinds {
		names = append(names, k.name+" ("+strings.Join(k.calls, ", ")+")")
	}
	what := "the functions of no kind"
	if len(found) > 1 {
		what = "the functions of more than one kind"
	}
	return nil, fmt.Errorf("%s differs between two replays, and its sources call %s, so no assertion holds it: %s; the kinds are %s",
		c, what, describeSources(sources), strings.Join(names, "; "))
}

func describeSources(sources []pgmigrate.ColumnSource) string {
	if len(sources) == 0 {
		return "no statement of the set writes it"
	}
	described := make([]string, len(sources))
	for i, source := range sources {
		described[i] = fmt.Sprintf("%s:%d %s (calls: %s)", source.File, source.Line, source.Text, strings.Join(source.Calls, ", "))
	}
	return strings.Join(described, "; ")
}

func kindsOf(migrations []pgmigrate.Migration, varying map[column][]key) (map[column]varyingKind, []string, []error) {
	columns := sortedColumns(varying)
	var listed []pgmigrate.TableColumn
	for _, c := range columns {
		if c.Schema == "public" {
			listed = append(listed, pgmigrate.TableColumn{Table: c.Table, Column: c.Column})
		}
	}
	sources, err := pgmigrate.ColumnSources(migrations, listed)
	if err != nil {
		return nil, nil, []error{fmt.Errorf("read the sources of the varying columns: %w", err)}
	}
	versionOf := make(map[string]int, len(migrations))
	for _, migration := range migrations {
		versionOf[migration.Name] = migration.Version
	}
	found := map[column]varyingKind{}
	var records []string
	var problems []error
	for _, c := range columns {
		var written []pgmigrate.ColumnSource
		if c.Schema == "public" {
			written = sources[pgmigrate.TableColumn{Table: c.Table, Column: c.Column}]
		}
		k, err := kindOf(c, written)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		var versions []int
		for _, source := range written {
			versions = append(versions, versionOf[source.File])
		}
		slices.Sort(versions)
		found[c] = varyingKind{kind: k, versions: slices.Compact(versions)}
		records = append(records, fmt.Sprintf("varying %s: of the kind %s; its assertion: %s; %d cells vary; sources: %s", c, k.name, k.assertion, len(varying[c]), describeSources(written)))
	}
	return found, records, problems
}

func checkKind(ctx context.Context, databaseURL, label string, c column, k varyingKind, keys []key) ([]finding, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	table, err := describeTable(ctx, conn, c.Schema, c.Table)
	if err != nil {
		return nil, err
	}
	cell, ok := table.column(c.Column)
	if !ok {
		return []finding{{"assertion", fmt.Sprintf("%s in %s: the table has no such column", c, label)}}, nil
	}
	read, err := readRows(ctx, conn, table)
	if err != nil {
		return nil, err
	}
	if c.tableName() == "graph_tuples" {
		if err := placeFacts(ctx, conn, read); err != nil {
			return nil, err
		}
	}
	var named []key
	for _, place := range keys {
		if at, ok := read.at[place]; ok {
			named = append(named, read.rows[at].key)
		}
	}
	held := map[key]bool{}
	if len(named) > 0 {
		where, err := table.keyClause(named)
		if err != nil {
			return nil, err
		}
		rows, err := conn.Query(ctx, "select "+table.keyText()+", coalesce("+k.holds("t", "t."+cell.sql, k.versions)+", false) from "+table.sql+" t where "+where)
		if err != nil {
			return nil, fmt.Errorf("read %s in %s: %w", c, label, err)
		}
		var values []string
		var holds bool
		if _, err := pgx.ForEachRow(rows, []any{&values, &holds}, func() error {
			held[keyOf(values...)] = holds
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read %s in %s: %w", c, label, err)
		}
	}
	var findings []finding
	for _, place := range keys {
		at, ok := read.at[place]
		switch {
		case !ok:
			findings = append(findings, finding{"assertion", fmt.Sprintf("%s in %s: %s holds no row %s, whose cell varies", c, label, label, place)})
		case !held[read.rows[at].key]:
			findings = append(findings, finding{"assertion", fmt.Sprintf("%s in %s: the cell of row %s fails the assertion of the kind %s: %s", c, label, place, k.name, k.assertion)})
		}
	}
	return findings, nil
}

// guard is a set of statements of a covered file that test the database itself and leave nothing
// in it, which no dump carries: a baseline repeats them right after its dump's pre-data section,
// copied from the file, so it refuses each database the whole set refuses. statements is the
// leading text of each, as pgmigrate.Statements splits the file, each matching one statement.
type guard struct {
	file       string
	statements []string
}

// guards are the guards of Dispatch's set. 20261130131125's refuses a database that is not UTF8,
// or whose collation folds an ASCII letter in another way than "C" does: it creates
// attribution_database_refuse(), selects it, and drops it, while attribution_database_refusal(),
// which it calls, stays in the schema and so in the dump.
var guards = []guard{{
	file: "20261130131125_pull_request_texts.up.sql",
	statements: []string{
		"create function attribution_database_refuse()",
		"select attribution_database_refuse()",
		"drop function attribution_database_refuse()",
	},
}}

func guardStatements(source []pgmigrate.Migration, cut int, declared []guard) ([]string, error) {
	var statements []string
	for _, g := range declared {
		i := slices.IndexFunc(source, func(m pgmigrate.Migration) bool { return m.Name == g.file })
		if i < 0 || source[i].Version > cut {
			continue
		}
		held := pgmigrate.Statements(source[i].SQL)
		for _, leading := range g.statements {
			var matched []string
			for _, statement := range held {
				if strings.HasPrefix(statement, leading) {
					matched = append(matched, statement)
				}
			}
			if len(matched) != 1 {
				return nil, fmt.Errorf("the guard of %s declares a statement that begins %q, which the file holds %d times; want once", g.file, leading, len(matched))
			}
			statements = append(statements, matched[0])
		}
	}
	return statements, nil
}

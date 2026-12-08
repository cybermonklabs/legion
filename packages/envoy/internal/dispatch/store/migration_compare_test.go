package store

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/pmezard/go-difflib/difflib"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// This file holds what the down-file test and the apply-order test compare two databases with: a
// dump of each schema and its diff, a digest of every table's rows and the first row of a table
// that differs, and the way a down file is applied.

// dumpRestrictKey is the key every schema dump here is taken with. PostgreSQL 18's pg_dump opens a
// plain dump with `\restrict <key>` and closes it with `\unrestrict <key>`, which keep psql from
// running a meta-command a crafted dump could carry, and it draws a random key on each run when
// none is given: two dumps of one schema would then differ on those two lines. A fixed key leaves
// them equal; no dump here is ever restored.
const dumpRestrictKey = "dispatchtest"

// schemaDump is pg_dump's --schema-only dump of the database databaseURL names, taken with the
// fixed restrict key. pg_dump comes from PATH: where it is missing the test skips naming it, and
// on GitHub Actions, whose store legs install PostgreSQL 18's client for these dumps, it fails. A
// pg_dump older than the server refuses to dump it, and the test fails with pg_dump's message.
func schemaDump(t *testing.T, databaseURL string) string {
	t.Helper()
	// The URL can carry a password, so it goes to pg_dump alone and is never printed. pg_dump's
	// error for a malformed percent escape quotes the token around it, the password included; Go's
	// parser refuses such an escape first, so a URL that reaches pg_dump gives it no such error.
	if _, err := url.Parse(databaseURL); err != nil {
		t.Fatal("the URL of the database to dump does not parse")
	}
	program, err := exec.LookPath("pg_dump")
	if err != nil {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH, and the schema comparisons dump each schema with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	var stdout, stderr bytes.Buffer
	dump := exec.Command(program, "--schema-only", "--restrict-key="+dumpRestrictKey, "--dbname="+databaseURL)
	dump.Stdout, dump.Stderr = &stdout, &stderr
	if err := dump.Run(); err != nil {
		// pg_dump's message names the server and the database it could not dump, never the
		// password: a missing database, an unknown role and a refused connection each print so.
		t.Fatalf("pg_dump --schema-only of the test database: %v\n%s", err, stderr.String())
	}
	return stdout.String()
}

// schemaDiffLines is how many lines of a schema diff a failure prints before it counts the rest.
const schemaDiffLines = 40

// schemaDiff is the unified diff of two schema dumps, with three lines of context, cut after
// schemaDiffLines lines with the count of the lines it left out; "" when the dumps are equal. It
// prints each line only one side holds, under that side's sign, so an added column names its own
// line: the first differing line alone would name the column before it, which gains a comma.
func schemaDiff(before, after string) string {
	if before == after {
		return ""
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        dumpLines(before),
		B:        dumpLines(after),
		FromFile: "before",
		ToFile:   "after",
		Context:  3,
	})
	if err != nil {
		return fmt.Sprintf("the dumps differ, and their diff failed: %v", err)
	}
	if diff == "" {
		// dumpLines reads a text with and without its last line end as the same lines.
		return "the dumps differ only in the line end after their last line\n"
	}
	lines := strings.SplitAfter(strings.TrimSuffix(diff, "\n"), "\n")
	if len(lines) <= schemaDiffLines {
		return diff
	}
	return strings.Join(lines[:schemaDiffLines], "") + fmt.Sprintf("… and %d more lines\n", len(lines)-schemaDiffLines)
}

// dumpLines is a dump's lines, each with its line end, as difflib reads them: SplitLines adds a line
// end to the last line, so the dump's own last one is taken off first, as text.UnifiedDiff does.
func dumpLines(dump string) []string {
	if dump == "" {
		return nil
	}
	return difflib.SplitLines(strings.TrimSuffix(dump, "\n"))
}

// rowDigest is one table's rows as a comparison reads them (comparedRows): how many there are, and
// the md5 of their texts sorted and joined by line ends.
type rowDigest struct {
	rows int64
	md5  string
}

// runVaryingColumns names, by table, the columns whose values a migration fills with something
// that changes at each run (now(), gen_random_uuid()): a comparison reads each as whether it is
// null, never as its value. A table is named as its regclass prints it, unqualified where the
// search path finds it (`t`, `issues`), as rowDigests names it.
type runVaryingColumns map[string]map[string]bool

// comparedTables lists every table a comparison reads: each table (relkind r) and each partitioned
// table (p) of every schema but information_schema and those named pg_*, which Postgres reserves
// for its own (pg_catalog, pg_toast and the temporary schemas). A partition counts as a table of
// its own, since the catalog lists it as one and its digest then names the partition that differs.
// Its rows are read through its parent as well, as a select from the parent reads them, so a
// difference in them is named twice and never missed.
const comparedTables = `select c.oid::regclass::text
	from pg_class c join pg_namespace n on n.oid = c.relnamespace
	where ` + comparedRelations

// comparedRelations is comparedTables' filter of pg_class c and pg_namespace n, which the apply
// order's seed (seedTables) reads its tables by too, so the seed fills the tables a comparison
// reads.
const comparedRelations = `c.relkind in ('r', 'p') and n.nspname <> 'information_schema' and n.nspname !~ '^pg_'`

// comparedTableNames is every table comparedTables lists, in name order.
func comparedTableNames(ctx context.Context, q pgmigrate.Querier) ([]string, error) {
	listed, err := q.Query(ctx, comparedTables)
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	tables, err := pgx.CollectRows(listed, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	slices.Sort(tables)
	return tables, nil
}

// rowDigests digests every table comparedTables lists (rowDigest), each read by comparedRows with
// varying's columns of that table read as whether they are null, and returns the tables it read,
// in name order, for requireEveryTable. varying naming a table or a column the database lacks is
// an error, since a misspelt name would leave that column compared by value.
func rowDigests(ctx context.Context, q pgmigrate.Querier, varying runVaryingColumns) (map[string]rowDigest, []string, error) {
	tables, err := comparedTableNames(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	for table := range varying {
		if !slices.Contains(tables, table) {
			return nil, nil, fmt.Errorf("the run-varying columns name the table %s, which the database does not hold", table)
		}
	}
	digests := make(map[string]rowDigest, len(tables))
	for _, table := range tables {
		rows, err := comparedRows(ctx, q, table, varying[table])
		if err != nil {
			return nil, nil, err
		}
		var digest rowDigest
		if err := q.QueryRow(ctx, `select count(*), md5(coalesce(string_agg(t.*::text, E'\n' order by t.*::text collate "C"), '')) from (`+rows+`) t`).
			Scan(&digest.rows, &digest.md5); err != nil {
			return nil, nil, fmt.Errorf("digest the rows of %s: %w", table, err)
		}
		digests[table] = digest
	}
	return digests, tables, nil
}

// comparedRows is the select of table's rows as every comparison reads them: each column in the
// table's order, each column of varying as (<column> is null), and the runner's version table on
// its version and recorded identity (name, checksum) alone, without applied_at, whose default is
// now(), applied_checksum, the checksum of the text each database applied, or superseded_by, the
// version that superseded a migration that database skipped. Two databases may apply different
// texts under one identity, a prose-only edit with its replaces line, or one may skip a migration
// the other applied: the apply-order test holds each database's history to its own files instead
// (appliedChecksumMismatches). The text of each row is then its composite text (t.*::text, which no
// column named t can stand in for).
func comparedRows(ctx context.Context, q pgmigrate.Querier, table string, varying map[string]bool) (string, error) {
	var schema, name string
	var columns []string
	if err := q.QueryRow(ctx, `select n.nspname::text, c.relname::text,
			coalesce(array_agg(a.attname::text order by a.attnum) filter (where a.attnum > 0 and not a.attisdropped), '{}')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace join pg_attribute a on a.attrelid = c.oid
		where c.oid = $1::text::regclass
		group by n.nspname, c.relname`, table).Scan(&schema, &name, &columns); err != nil {
		return "", fmt.Errorf("read the columns of %s: %w", table, err)
	}
	for column := range varying {
		if !slices.Contains(columns, column) {
			return "", fmt.Errorf("the run-varying columns name %s.%s, a column the table does not have", table, column)
		}
	}
	selected := make([]string, 0, len(columns))
	for _, column := range columns {
		quoted := pgx.Identifier{column}.Sanitize()
		switch {
		case table == versionTable && (column == "applied_at" || column == "applied_checksum" || column == "superseded_by"):
			// Left out: the time each migration was recorded differs between any two databases,
			// and each database's applied text or skip is held to its own files.
			continue
		case varying[column]:
			selected = append(selected, "("+quoted+" is null) as "+quoted)
		default:
			selected = append(selected, quoted)
		}
	}
	return "select " + strings.Join(selected, ", ") + " from " + pgx.Identifier{schema, name}.Sanitize(), nil
}

// requireEveryTable fails the test when read, the tables a comparison digested, is not every table
// of the catalog outside the system's schemas, as pg_tables lists them: a comparison that passed
// over a table would otherwise pass for one that compared it. It reads pg_tables rather than the
// query rowDigests lists its tables with, so a fault in that query fails here.
func requireEveryTable(t *testing.T, ctx context.Context, q pgmigrate.Querier, read []string) {
	t.Helper()
	listed, err := q.Query(ctx, `select format('%I.%I', schemaname, tablename)::regclass::text from pg_tables
		where schemaname <> 'information_schema' and schemaname !~ '^pg_'`)
	if err != nil {
		t.Fatalf("list the catalog's tables: %v", err)
	}
	catalog, err := pgx.CollectRows(listed, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the catalog's tables: %v", err)
	}
	slices.Sort(catalog)
	compared := slices.Sorted(slices.Values(read))
	if slices.Equal(compared, catalog) {
		return
	}
	var missed, extra []string
	for _, table := range catalog {
		if !slices.Contains(compared, table) {
			missed = append(missed, table)
		}
	}
	for _, table := range compared {
		if !slices.Contains(catalog, table) {
			extra = append(extra, table)
		}
	}
	t.Fatalf("the comparison read %d tables and the catalog holds %d: it passed over %q, and read %q, which the catalog does not list (pg_tables)",
		len(compared), len(catalog), missed, extra)
}

// firstRowDifference names table's first row that differs between the deployed-order database
// and the fresh-order one: each side's rows, read as rowDigests reads them (comparedRows), sorted
// by their text, and the first place where the two lists differ, with "no row" for the side that
// has fewer. "" when the rows are equal; a read that fails is named in the text, since the text
// goes into a failure.
func firstRowDifference(ctx context.Context, deployed, fresh pgmigrate.Querier, table string, varying runVaryingColumns) string {
	read := func(q pgmigrate.Querier) ([]string, error) {
		rows, err := comparedRows(ctx, q, table, varying[table])
		if err != nil {
			return nil, err
		}
		texts, err := q.Query(ctx, `select t.*::text from (`+rows+`) t order by t.*::text collate "C"`)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(texts, pgx.RowTo[string])
	}
	deployedRows, err := read(deployed)
	if err != nil {
		return fmt.Sprintf("%s: could not read its rows in the deployed order: %v", table, err)
	}
	freshRows, err := read(fresh)
	if err != nil {
		return fmt.Sprintf("%s: could not read its rows in the fresh order: %v", table, err)
	}
	row := func(rows []string, at int) string {
		if at < len(rows) {
			return rows[at]
		}
		return "no row"
	}
	for at := range max(len(deployedRows), len(freshRows)) {
		if deployedRow, freshRow := row(deployedRows, at), row(freshRows, at); deployedRow != freshRow {
			return fmt.Sprintf("%s: row %d of its rows in the order of their text is %s in the deployed order and %s in the fresh order",
				table, at+1, deployedRow, freshRow)
		}
	}
	return ""
}

// applyStatements runs each of statements in an Exec of its own, outside any transaction, as an
// operator's psql runs a down file split at each semicolon outside a literal, a quoted identifier
// and a comment (pgmigrate.Statements): 11 of the set's down files drop an index concurrently,
// which Postgres refuses inside a transaction block. The error names the statement that failed.
func applyStatements(ctx context.Context, conn *pgx.Conn, statements []string) error {
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

// pgdumpFixture is one dump of testdata/pgdump: PostgreSQL 18's pg_dump of a database holding one
// shape (column, default, index or function) before or after one change, taken with
// dumpRestrictKey.
func pgdumpFixture(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("testdata", "pgdump", name))
	if err != nil {
		t.Fatalf("read the dump fixture: %v", err)
	}
	return string(text)
}

// A schema difference prints the lines only one side's dump holds, each under its side's sign, so
// a failure of the down-file or the apply-order test names the column, the default, the index or
// the function body that one database has and the other has not. The dumps are fixtures of
// PostgreSQL 18's pg_dump (pgdumpFixture), so no database is read. An added column is the case the
// whole diff is for: pg_dump writes `    a integer` before `add column b integer` and
// `    a integer,` then `    b integer` after it, so the first differing line names the column a.
// The control is each dump against itself, which prints nothing.
func TestTheSchemaDiffNamesWhatOnlyOneSideHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		shape string
		// lines are lines the diff prints, each with the sign of the side that holds it.
		lines []string
	}{
		{"column", []string{"+    b integer"}},
		{"default", []string{"-    c integer DEFAULT 1", "+    c integer DEFAULT 2"}},
		{"index", []string{"+CREATE INDEX t_a ON public.t USING btree (a);"}},
		{"function", []string{"-    AS $$select 1$$;", "+    AS $$select 2$$;"}},
	} {
		t.Run(row.shape, func(t *testing.T) {
			t.Parallel()
			before, after := pgdumpFixture(t, row.shape+".before.sql"), pgdumpFixture(t, row.shape+".after.sql")
			diff := schemaDiff(before, after)
			t.Logf("the diff of the %s dumps:\n%s", row.shape, diff)
			printed := strings.Split(diff, "\n")
			for _, line := range row.lines {
				if !slices.Contains(printed, line) {
					t.Errorf("the diff of the %s dumps does not print the line %q", row.shape, line)
				}
			}
			for _, dump := range []string{before, after} {
				if same := schemaDiff(dump, dump); same != "" {
					t.Errorf("a %s dump against itself prints\n%s\nwant nothing", row.shape, same)
				}
			}
		})
	}
}

// A schema diff longer than schemaDiffLines prints its first lines and counts the rest, so a
// failure whose schemas differ everywhere is still a message one can read.
func TestTheSchemaDiffStopsAfterFortyLinesSayingHowManyMore(t *testing.T) {
	t.Parallel()
	var before, after strings.Builder
	for line := range 100 {
		fmt.Fprintf(&before, "line %d\n", line)
		fmt.Fprintf(&after, "line %d changed\n", line)
	}
	// The whole diff is 203 lines: its two file lines, one hunk line, and each of the 100 lines
	// removed and added.
	diff := schemaDiff(before.String(), after.String())
	printed := strings.Split(strings.TrimSuffix(diff, "\n"), "\n")
	if len(printed) != schemaDiffLines+1 || printed[0] != "--- before" || printed[schemaDiffLines] != "… and 163 more lines" {
		t.Errorf("the diff of two dumps that differ on all 100 lines prints %d lines:\n%s\nwant its first %d and then `… and 163 more lines`",
			len(printed), diff, schemaDiffLines)
	}
}

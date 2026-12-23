package store

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/testskip"
)

// This file holds what the down-file test and the apply-order test compare two databases with: a
// dump of each schema and its diff, a digest of every table's rows and the first row of a table
// that differs, and the way a down file is applied.

// schemaDump is dbcompare.SchemaDump of the database databaseURL names. Where pg_dump is missing
// from PATH the test skips naming it, and in CI, where store_test's postgresql tool puts
// PostgreSQL 18's client on PATH, it fails. Any other error of the dump fails the test with its
// message.
func schemaDump(t *testing.T, databaseURL string) string {
	t.Helper()
	dump, err := dbcompare.SchemaDump(t.Context(), databaseURL)
	if _, missing := errors.AsType[*exec.Error](err); missing {
		testskip.SkipOutsideCI(t, "pg_dump is not on PATH, and the schema comparisons dump each schema with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	if err != nil {
		t.Fatal(err)
	}
	return dump
}

// schemaDiffLines is how many lines of a schema diff a failure prints before it counts the rest
// (dbcompare.SchemaDiffLines).
const schemaDiffLines = dbcompare.SchemaDiffLines

// schemaDiff is dbcompare.SchemaDiff of before and after.
func schemaDiff(before, after string) string {
	return dbcompare.SchemaDiff(before, after)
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

// comparedRelations is dbcompare.ComparedRelations, the filter of pg_class c and pg_namespace n
// that dbcompare.TableNames lists its tables by, which the apply order's seed (seedTables) reads
// its tables by too, so the seed fills the tables a comparison reads.
const comparedRelations = dbcompare.ComparedRelations

// comparedTableNames is every table dbcompare.TableNames lists, in name order.
func comparedTableNames(ctx context.Context, q pgmigrate.Querier) ([]string, error) {
	return dbcompare.TableNames(ctx, q)
}

// rowDigests digests every table dbcompare.TableNames lists (rowDigest), each read by comparedRows
// with varying's columns of that table read as whether they are null, and returns the tables it
// read, in name order, for requireEveryTable. varying naming a table or a column the database
// lacks is an error, since a misspelt name would leave that column compared by value.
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
// now(), and without applied_checksum, the checksum of the text each database applied: a
// prose-only edit with its replaces line gives the base's text and the head's two checksums under
// one identity, so two databases can record two of them for one version, and the apply-order test
// holds each database's to the text it applied instead (appliedChecksumMismatches). The text of
// each row is then its composite text (t.*::text, which no column named t can stand in for).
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
		case table == versionTable && (column == "applied_at" || column == "applied_checksum"):
			// Left out: the time each migration was recorded differs between any two databases,
			// and the text each applied is held to that database's own files.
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

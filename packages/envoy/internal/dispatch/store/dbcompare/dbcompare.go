// Package dbcompare is what two Dispatch databases are compared with, in the store's tests and
// outside them: pg_dump's schema-only dump of each, the diff of two dumps, and the tables a
// comparison of their rows reads.
package dbcompare

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pmezard/go-difflib/difflib"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

// dumpRestrictKey is the key every schema dump here is taken with. PostgreSQL 18's pg_dump opens a
// plain dump with `\restrict <key>` and closes it with `\unrestrict <key>`, which keep psql from
// running a meta-command a crafted dump could carry, and it draws a random key on each run when
// none is given: two dumps of one schema would then differ on those two lines. A fixed key leaves
// them equal; no dump here is ever restored.
const dumpRestrictKey = "dispatchtest"

// SchemaDump is pg_dump's --schema-only dump of the database databaseURL names, taken with the
// fixed restrict key. pg_dump comes from PATH: where it is missing the error wraps exec.LookPath's
// *exec.Error, which names it. A pg_dump older than the server refuses to dump it, and the error
// carries pg_dump's message.
func SchemaDump(ctx context.Context, databaseURL string) (string, error) {
	// The URL can carry a password, so it goes to pg_dump alone and is never printed. pg_dump's
	// error for a malformed percent escape quotes the token around it, the password included; Go's
	// parser refuses such an escape first, so a URL that reaches pg_dump gives it no such error.
	if _, err := url.Parse(databaseURL); err != nil {
		return "", errors.New("the URL of the database to dump does not parse")
	}
	program, err := exec.LookPath("pg_dump")
	if err != nil {
		return "", fmt.Errorf("%w: install PostgreSQL 18's client (postgresql-client-18)", err)
	}
	var stdout, stderr bytes.Buffer
	dump := exec.CommandContext(ctx, program, "--schema-only", "--restrict-key="+dumpRestrictKey, "--dbname="+databaseURL)
	dump.Stdout, dump.Stderr = &stdout, &stderr
	if err := dump.Run(); err != nil {
		// pg_dump's message names the server and the database it could not dump, never the
		// password: a missing database, an unknown role and a refused connection each print so.
		return "", fmt.Errorf("pg_dump --schema-only of the database: %w\n%s", err, stderr.String())
	}
	return stdout.String(), nil
}

// SchemaDiffLines is how many lines of a schema diff a failure prints before it counts the rest.
const SchemaDiffLines = 40

// SchemaDiff is the unified diff of two schema dumps, with three lines of context, cut after
// SchemaDiffLines lines with the count of the lines it left out; "" when the dumps are equal. It
// prints each line only one side holds, under that side's sign, so an added column names its own
// line: the first differing line alone would name the column before it, which gains a comma.
func SchemaDiff(before, after string) string {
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
	if len(lines) <= SchemaDiffLines {
		return diff
	}
	return strings.Join(lines[:SchemaDiffLines], "") + fmt.Sprintf("… and %d more lines\n", len(lines)-SchemaDiffLines)
}

// dumpLines is a dump's lines, each with its line end, as difflib reads them: SplitLines adds a line
// end to the last line, so the dump's own last one is taken off first, as text.UnifiedDiff does.
func dumpLines(dump string) []string {
	if dump == "" {
		return nil
	}
	return difflib.SplitLines(strings.TrimSuffix(dump, "\n"))
}

// comparedTables lists every table a comparison reads: each table (relkind r) and each partitioned
// table (p) of every schema but information_schema and those named pg_*, which Postgres reserves
// for its own (pg_catalog, pg_toast and the temporary schemas). A partition counts as a table of
// its own, since the catalog lists it as one and its digest then names the partition that differs.
// Its rows are read through its parent as well, as a select from the parent reads them, so a
// difference in them is named twice and never missed.
const comparedTables = `select c.oid::regclass::text
	from pg_class c join pg_namespace n on n.oid = c.relnamespace
	where ` + ComparedRelations

// ComparedRelations is the filter of pg_class c and pg_namespace n that picks the tables a
// comparison reads (TableNames).
const ComparedRelations = `c.relkind in ('r', 'p') and n.nspname <> 'information_schema' and n.nspname !~ '^pg_'`

// TableNames is every table a comparison reads, in name order.
func TableNames(ctx context.Context, q pgmigrate.Querier) ([]string, error) {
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

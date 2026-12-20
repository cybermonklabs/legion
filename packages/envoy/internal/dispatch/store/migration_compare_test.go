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

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// This file holds what the down-file test compares two databases with: a dump of each schema and
// its diff, and the way a down file is applied.

// dumpRestrictKey is the key every schema dump here is taken with. PostgreSQL 18's pg_dump opens a
// plain dump with `\restrict <key>` and closes it with `\unrestrict <key>`, which keep psql from
// running a meta-command a crafted dump could carry, and it draws a random key on each run when
// none is given: two dumps of one schema would then differ on those two lines. A fixed key leaves
// them equal; no dump here is ever restored.
const dumpRestrictKey = "dispatchtest"

// schemaDump is pg_dump's --schema-only dump of the database databaseURL names, taken with the
// fixed restrict key. pg_dump comes from PATH: where it is missing the test skips naming it, and
// in CI, where store_test's postgresql tool puts PostgreSQL 18's client on PATH, it fails. A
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
// a failure of the down-file test names the column, the default, the index or the function body
// that one database has and the other has not. The dumps are fixtures of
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

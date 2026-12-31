package store

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/dbcompare"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

// schemaDump is dbcompare.SchemaDump of the database databaseURL names. Where pg_dump is missing
// from PATH the test skips naming it, and in CI, where store_test's postgresql tool puts
// PostgreSQL 18's client on PATH, it fails. Any other error of the dump fails the test with its
// message.
func schemaDump(t *testing.T, databaseURL string) string {
	t.Helper()
	dump, err := dbcompare.SchemaDump(t.Context(), databaseURL)
	if _, missing := errors.AsType[*exec.Error](err); missing {
		testdb.SkipOutsideCI(t, "pg_dump is not on PATH, and the schema comparisons dump each schema with it: install PostgreSQL 18's client (postgresql-client-18)")
	}
	if err != nil {
		t.Fatal(err)
	}
	return dump
}

// pgdumpFixture is one dump of testdata/pgdump: PostgreSQL 18's pg_dump of a database holding one
// shape (column, default, index or function) before or after one change, taken with
// dbcompare.RestrictKey.
func pgdumpFixture(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("testdata", "pgdump", name))
	if err != nil {
		t.Fatalf("read the dump fixture: %v", err)
	}
	return string(text)
}

// A schema difference prints the lines only one side's dump holds, each under its side's sign, so
// a failure of the down-file test names the column, the default, the index or the function body that
// one database has and the other has not. The dumps are fixtures of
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
			diff := dbcompare.SchemaDiff(before, after)
			t.Logf("the diff of the %s dumps:\n%s", row.shape, diff)
			printed := strings.Split(diff, "\n")
			for _, line := range row.lines {
				if !slices.Contains(printed, line) {
					t.Errorf("the diff of the %s dumps does not print the line %q", row.shape, line)
				}
			}
			for _, dump := range []string{before, after} {
				if same := dbcompare.SchemaDiff(dump, dump); same != "" {
					t.Errorf("a %s dump against itself prints\n%s\nwant nothing", row.shape, same)
				}
			}
		})
	}
}

// A schema diff longer than dbcompare.SchemaDiffLines prints its first lines and counts the rest,
// so a failure whose schemas differ everywhere is still a message one can read.
func TestTheSchemaDiffStopsAfterFortyLinesSayingHowManyMore(t *testing.T) {
	t.Parallel()
	var before, after strings.Builder
	for line := range 100 {
		fmt.Fprintf(&before, "line %d\n", line)
		fmt.Fprintf(&after, "line %d changed\n", line)
	}
	// The whole diff is 203 lines: its two file lines, one hunk line, and each of the 100 lines
	// removed and added.
	diff := dbcompare.SchemaDiff(before.String(), after.String())
	printed := strings.Split(strings.TrimSuffix(diff, "\n"), "\n")
	if len(printed) != dbcompare.SchemaDiffLines+1 || printed[0] != "--- before" || printed[dbcompare.SchemaDiffLines] != "… and 163 more lines" {
		t.Errorf("the diff of two dumps that differ on all 100 lines prints %d lines:\n%s\nwant its first %d and then `… and 163 more lines`",
			len(printed), diff, dbcompare.SchemaDiffLines)
	}
}

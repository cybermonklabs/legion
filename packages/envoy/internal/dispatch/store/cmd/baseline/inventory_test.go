package main

import (
	"bytes"
	"cmp"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestAFileThatIsNotTheAnswerOfTheQueryIsRefused(t *testing.T) {
	t.Parallel()
	sum := strings.Repeat("5", 64)
	row := func(version, name string) string {
		return strings.Join([]string{version, name, sum, sum}, "\t") + "\n"
	}
	a, b := row("1", "0001_a.up.sql"), row("2", "0002_b.up.sql")
	for _, r := range []struct {
		name, text string
		rows       int
		says       []string
	}{
		{"the versions rise", a + b, 2, nil},
		{"version 10 follows version 9", row("9", "0009_a.up.sql") + row("10", "0010_b.up.sql"), 2, nil},
		{"a row from before the names and the checksums", "1\t\\N\t\\N\t\\N\n", 1, nil},
		{"no row", "", 0, nil},
		{"another count of fields", "1\t0001_a.up.sql\n", 0, []string{"line 1", "2 fields"}},
		{"a version that is no number", a + row("two", "0002_b.up.sql"), 0, []string{"line 2", "two"}},
		{"a null version", a + row(`\N`, "0002_b.up.sql"), 0, []string{"line 2", "null version"}},
		{"an escape", row("1", `0001\ta.up.sql`), 0, []string{"line 1", `\t`}},
		{"a last line that was cut", a + strings.TrimSuffix(b, sum[:9]+"\n"), 0, []string{"line 2", "applied_checksum", "64"}},
		{"a checksum that was cut", "1\t0001_a.up.sql\t5\t" + sum + "\n", 0, []string{"line 1", "checksum", "64"}},
		{"line ends of Windows", strings.ReplaceAll(a+b, "\n", "\r\n"), 0, []string{"line 1", "applied_checksum", "64"}},
		{"two databases one after the other", a + b + a, 0, []string{"line 3", "version 1", "version 2", "more than one database"}},
		{"one database two times", a + a, 0, []string{"line 2", "version 1", "more than one database"}},
		{"another order", b + a, 0, []string{"line 2", "version 1", "version 2"}},
	} {
		rows, err := readRecordedCopy(r.text)
		if (err == nil) != (r.says == nil) || len(rows) != r.rows {
			t.Errorf("%s: the reader answers %d rows, %v; want %d", r.name, len(rows), err, r.rows)
			continue
		}
		if err != nil {
			requireWords(t, err.Error(), r.says...)
		}
	}
}

func TestANullOfARowIsNoText(t *testing.T) {
	t.Parallel()
	sum, applied := strings.Repeat("5", 64), strings.Repeat("6", 64)
	rows, err := readRecordedCopy("1\t\\N\t\\N\t\\N\n2\t0002_b.up.sql\t" + sum + "\t" + applied + "\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []pgmigrate.Recorded{{Version: 1, Unnamed: true}, {Version: 2, Applied: applied}}
	want[1].Identity.Name, want[1].Identity.Checksum = "0002_b.up.sql", sum
	if !slices.Equal(rows, want) {
		t.Errorf("the rows are %+v; want %+v", rows, want)
	}
}

func TestTheInventoryJudgesARecordedTable(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	const firstText = "create table inv_a (id integer primary key);\n"
	first := pgmigrate.Checksum([]byte(firstText))
	ordinary := crafted{
		"0001_a.up.sql": "-- replaces: 0001_a.up.sql sha256:" + first + "\n" + firstText,
		"0002_b.up.sql": "create table inv_b (id integer primary key);\n",
		"0003_c.up.sql": "create table inv_c (id integer primary key);\n",
	}
	loaded, err := pgmigrate.Load(ordinary.fs(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	var covers []pgmigrate.Covered
	for _, m := range loaded[:2] {
		covers = append(covers, pgmigrate.CoveredRecord(m))
	}
	set := ordinary.with(crafted{"0004_baseline.up.sql": pgmigrate.Baseline{From: strings.Repeat("a", 40), Release: strings.Repeat("b", 40), Covers: covers}.Header() +
		"create table inv_a (id integer primary key);\ncreate table inv_b (id integer primary key);\n"})
	directory := func(files crafted) string {
		dir := t.TempDir()
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	migrations, withoutCovered := directory(set), directory(set.without("0001_a.up.sql", "0002_b.up.sql"))
	database := testDatabase(t, server)
	ctx := context.Background()
	opened, err := store.Open(ctx, database.URL())
	if err != nil {
		t.Fatal(err)
	}
	storetest.WithTestDeadline(t, opened)
	err = migrateSet(ctx, opened, set.fs(), nil)
	opened.Pool.Close()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := testdb.Connect(ctx, urlFlag, database.URL())
	if err != nil {
		t.Fatal(err)
	}
	var copied bytes.Buffer
	if _, err := conn.PgConn().CopyTo(ctx, &copied, "copy (select version, name, checksum, applied_checksum from schema_migrations order by version) to stdout"); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close(ctx)
	recorded := copied.String()
	lines := strings.SplitAfter(recorded, "\n")
	if len(lines) < 5 {
		t.Fatalf("the version table's COPY text holds %d lines; want a row of each of 4 versions:\n%s", len(lines), recorded)
	}
	a, b, foreign := migration(t, loaded, "0001_a.up.sql"), migration(t, loaded, "0002_b.up.sql"), strings.Repeat("0", 64)
	beforeTheEdit := strings.Replace(recorded, a.Checksum, first, 1)

	inventory := func(t *testing.T, migrations, text string) (int, string, string) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "recorded.tsv")
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return runCommand(t, "inventory", "--recorded", file, "--migrations", migrations, "--label", "crafted")
	}
	for _, row := range []struct {
		name, text string
		code       int
		want       []string
		absent     []string
		migrations string
	}{
		{"the rows of two databases", recorded + recorded, exitNoAnswer, []string{"line 5", "more than one database"}, nil, ""},
		{"every version recorded", recorded, exitDone, []string{
			"inventory crafted: 4 rows\n",
			"inventory crafted: baseline 0004_baseline.up.sql names 2 files\n",
			"inventory crafted: the next run applies no file\n",
			"inventory crafted: baseline 0004_baseline.up.sql is recorded already\n",
			"inventory crafted: eligible\n",
		}, nil, ""},
		{"a covered version missing", strings.Replace(recorded, lines[1], "", 1), exitFinding, []string{
			"inventory crafted: MISSING version 2 (0002_b.up.sql), which baseline 0004_baseline.up.sql names\n",
			"inventory crafted: the next run applies 1 file: 0002_b.up.sql\n",
			"inventory crafted: NOT ELIGIBLE\n",
		}, nil, ""},
		{"a covered version missing, whose file the set lacks", strings.Replace(recorded, lines[1], "", 1), exitFinding, []string{
			"inventory crafted: MISSING version 2 (0002_b.up.sql), which baseline 0004_baseline.up.sql names\n",
			"inventory crafted: the next run refuses this table, so it applies and records nothing\n",
			"inventory crafted: NOT ELIGIBLE\n",
		}, []string{"the next run applies", "the next run records", "the next run runs"}, withoutCovered},
		{"a covered version missing before the baseline is recorded, whose file the set lacks", lines[0], exitFinding, []string{
			"inventory crafted: MISSING version 2 (0002_b.up.sql), which baseline 0004_baseline.up.sql names\n",
			"inventory crafted: the next run refuses this table, so it applies and records nothing\n",
			"inventory crafted: NOT ELIGIBLE\n",
		}, []string{"the next run records", "the next run applies"}, withoutCovered},
		{"a covered version missing before the baseline is recorded", lines[0], exitFinding, []string{
			"inventory crafted: the next run applies 2 files: 0002_b.up.sql, 0003_c.up.sql\n",
			"inventory crafted: the next run records baseline 0004_baseline.up.sql\n",
			"inventory crafted: NOT ELIGIBLE\n",
		}, nil, ""},
		{"every version recorded, in a set without the covered files", recorded, exitDone, []string{
			"inventory crafted: 2 rows have no file in this set, and none records another text than baseline 0004_baseline.up.sql names\n",
			"inventory crafted: eligible\n",
		}, []string{"has no file in this set; the next run leaves its row"}, withoutCovered},
		{"a checksum that the baseline does not name, in a set without the file", strings.Replace(recorded, b.Checksum, foreign, 1), exitDone, []string{
			"inventory crafted: version 2 is recorded as 0002_b.up.sql sha256:" + foreign + " applied sha256:" + b.Checksum + ", and baseline 0004_baseline.up.sql names 0002_b.up.sql sha256:" + b.Checksum,
			"inventory crafted: 1 rows have no file in this set",
			"inventory crafted: the next run applies no file\n",
			"inventory crafted: eligible\n",
		}, []string{"REFUSED"}, withoutCovered},
		{"a checksum that the baseline does not name and no applied one, in a set without the file", strings.Replace(recorded, b.Checksum+"\t"+b.Checksum, foreign+"\t"+copyNull, 1), exitDone, []string{
			"inventory crafted: version 2 is recorded as 0002_b.up.sql sha256:" + foreign + " with no applied checksum, and baseline 0004_baseline.up.sql names 0002_b.up.sql sha256:" + b.Checksum,
		}, nil, withoutCovered},
		{"the text from before an edit of the file", beforeTheEdit, exitDone, []string{"inventory crafted: eligible\n"}, []string{"REFUSED", "is recorded as"}, ""},
		{"the text from before an edit of the file, in a set without the file", beforeTheEdit, exitDone, []string{
			"inventory crafted: version 1 is recorded as 0001_a.up.sql sha256:" + first + " applied sha256:" + first + ", and baseline 0004_baseline.up.sql names 0001_a.up.sql sha256:" + first + " applied sha256:" + a.Checksum,
			"inventory crafted: eligible\n",
		}, []string{"REFUSED"}, withoutCovered},
		{"a checksum the file does not accept", strings.Replace(recorded, b.Checksum, foreign, 1), exitFinding, []string{
			"inventory crafted: REFUSED version 2 is recorded as 0002_b.up.sql sha256:" + foreign,
			"inventory crafted: the next run refuses this table, so it applies and records nothing\n",
			"inventory crafted: NOT ELIGIBLE\n",
		}, []string{"the next run applies", "the next run records", "the next run runs"}, ""},
		{"an empty table", "", exitDone, []string{
			"inventory crafted: 0 rows\n",
			"inventory crafted: the next run runs baseline 0004_baseline.up.sql, then applies 1 file: 0003_c.up.sql\n",
			"inventory crafted: eligible\n",
		}, nil, ""},
		{"a tab escape in a field", strings.Replace(recorded, "0002_b.up.sql", `0002\tb.up.sql`, 1), exitNoAnswer, []string{`\t`}, nil, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := inventory(t, cmp.Or(row.migrations, migrations), row.text)
			if code != row.code {
				t.Errorf("inventory exited %d; want %d", code, row.code)
			}
			for _, line := range row.want {
				if !strings.Contains(stdout+stderr, line) {
					t.Errorf("the inventory prints no %q", line)
				}
			}
			for _, words := range row.absent {
				if strings.Contains(stdout, words) {
					t.Errorf("the inventory prints %q, which this table's next run does not do:\n%s", words, stdout)
				}
			}
		})
	}
}

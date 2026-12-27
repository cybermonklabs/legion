package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestTheInventoryJudgesARecordedTable(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ordinary := crafted{
		"0001_a.up.sql": "create table inv_a (id integer primary key);\n",
		"0002_b.up.sql": "create table inv_b (id integer primary key);\n",
		"0003_c.up.sql": "create table inv_c (id integer primary key);\n",
	}
	loaded, err := pgmigrate.Load(ordinary.fs(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	var covers strings.Builder
	for _, m := range loaded[:2] {
		covers.WriteString(pgmigrate.CoveredRecord(m).Line() + "\n")
	}
	set := ordinary.with(crafted{"0004_baseline.up.sql": "-- pgmigrate:baseline\n-- pgmigrate:from " + strings.Repeat("a", 40) +
		"\n-- pgmigrate:release " + strings.Repeat("b", 40) + "\n" + covers.String() +
		"create table inv_a (id integer primary key);\ncreate table inv_b (id integer primary key);\n"})
	migrations := writeMigrationsDir(t, set)
	database := testDatabase(t, server)
	ctx := context.Background()
	opened, err := store.Open(ctx, database.url)
	if err != nil {
		t.Fatal(err)
	}
	storetest.WithTestDeadline(t, opened)
	err = opened.MigrateSet(ctx, set.fs())
	opened.Pool.Close()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := connect(ctx, database.url)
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
	b := migration(t, loaded, "0002_b.up.sql")

	inventory := func(t *testing.T, text string) (int, string, string) {
		t.Helper()
		return runCommand(t, "inventory", "--recorded", writeRecorded(t, text), "--migrations", migrations, "--label", "crafted")
	}
	for _, row := range []struct {
		name, text string
		code       int
		want       []string
		absent     []string
	}{
		{"every version recorded", recorded, exitDone, []string{
			"inventory crafted: 4 rows\n",
			"inventory crafted: baseline 0004_baseline.up.sql names 2 files\n",
			"inventory crafted: every ordinary file qualifies, through version 3\n",
			"inventory crafted: eligible\n",
		}, nil},
		{"a covered version missing", strings.Replace(recorded, lines[1], "", 1), exitFinding, []string{
			"inventory crafted: MISSING version 2 (0002_b.up.sql), which baseline 0004_baseline.up.sql names\n",
			"inventory crafted: the highest eligible cut is version 1; version 2 is the first ordinary file this table lacks or refuses\n",
			"inventory crafted: NOT ELIGIBLE\n",
		}, nil},
		{"a checksum the file does not accept", strings.Replace(recorded, b.Checksum, strings.Repeat("0", 64), 1), exitFinding, []string{
			"inventory crafted: REFUSED version 2 is recorded as 0002_b.up.sql sha256:" + strings.Repeat("0", 64),
			"inventory crafted: the next boot refuses this table, so it applies and records nothing\n",
			"inventory crafted: NOT ELIGIBLE\n",
		}, []string{"the next boot applies", "the next boot records", "the next boot runs"}},
		{"an empty table", "", exitDone, []string{
			"inventory crafted: 0 rows\n",
			"inventory crafted: the next boot runs baseline 0004_baseline.up.sql, then applies 1 file: 0003_c.up.sql\n",
			"inventory crafted: no row bounds a cut\n",
			"inventory crafted: eligible\n",
		}, nil},
		{"a tab escape in a field", strings.Replace(recorded, "0002_b.up.sql", `0002\tb.up.sql`, 1), exitNoAnswer, nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := inventory(t, row.text)
			if code != row.code {
				t.Errorf("inventory exited %d; want %d", code, row.code)
			}
			for _, line := range row.want {
				if !strings.Contains(stdout, line) {
					t.Errorf("the inventory prints no %q", line)
				}
			}
			for _, words := range row.absent {
				if strings.Contains(stdout, words) {
					t.Errorf("the inventory prints %q, which this table's next boot does not do:\n%s", words, stdout)
				}
			}
			if row.code == exitNoAnswer && !strings.Contains(stderr, `\t`) {
				t.Errorf("the refusal names no escape")
			}
		})
	}
	t.Run("record-only skip repair", func(t *testing.T) {
		t.Parallel()
		const oldName, newName = "0001_l.up.sql", "0002_n.up.sql"
		const oldSQL = "create table inv_l (id integer);\n"
		newSQL := "-- pgmigrate:supersedes " + oldName + " sha256:" + pgmigrate.Checksum([]byte(oldSQL)) + "\ncreate table inv_n (id integer);\n"
		dir := writeMigrationsDir(t, map[string]string{oldName: oldSQL, newName: newSQL})
		text := fmt.Sprintf("2\t%s\t%s\t%s\n", newName, pgmigrate.Checksum([]byte(newSQL)), pgmigrate.Checksum([]byte(newSQL)))
		code, stdout, stderr := runCommand(t, "inventory", "--recorded", writeRecorded(t, text), "--migrations", dir)
		if code != exitDone || !strings.Contains(stdout, "the next boot applies no file") ||
			!strings.Contains(stdout, "repairs the missing skip record of "+oldName+" from "+newName) ||
			strings.Contains(stdout, "applies 1 file") {
			t.Fatalf("record-only repair inventory: exit=%d stdout=%s stderr=%s", code, stdout, stderr)
		}
	})
	t.Run("cuts keep superseding pairs together", func(t *testing.T) {
		t.Parallel()
		files := supersededBaselineSet()
		set := files.load(t)
		dir := writeMigrationsDir(t, files)
		for _, through := range []int{2, 3, 4} {
			t.Run(fmt.Sprintf("recorded through %d", through), func(t *testing.T) {
				var rows strings.Builder
				for _, migration := range set {
					if migration.Version <= through {
						id := migration.RecordedIdentity()
						fmt.Fprintf(&rows, "%d\t%s\t%s\t%s\n", migration.Version, id.Name, id.Checksum, migration.AppliedChecksum())
					}
				}
				code, stdout, stderr := runCommand(t, "inventory", "--recorded", writeRecorded(t, rows.String()), "--migrations", dir)
				if code != exitDone {
					t.Fatalf("inventory exited %d: %s%s", code, stdout, stderr)
				}
				want := "the highest eligible cut is version 1"
				if through == 4 {
					want = "every ordinary file qualifies, through version 4"
				}
				if !strings.Contains(stdout, want) {
					t.Fatalf("inventory must keep L version 2 and N version 4 together; want %q:\n%s", want, stdout)
				}
				pairNote := supersededFile + " (superseded by " + supersedingFile + ")"
				if through < 4 && !strings.Contains(stdout, pairNote) {
					t.Fatalf("inventory must name the pair holding the cut down; want %q:\n%s", pairNote, stdout)
				}
				if through == 4 && strings.Contains(stdout, "cut held below") {
					t.Fatalf("completed pair should not report a held cut:\n%s", stdout)
				}
			})
		}
	})
	t.Run("deferred superseding pairs are refused", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                   string
			oldVersion, newVersion int
		}{
			{"deferred L", 20261221100612, 20261221100613},
			{"deferred N", 1, 20261221100612},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				oldName := fmt.Sprintf("%d_old.up.sql", tc.oldVersion)
				newName := fmt.Sprintf("%d_new.up.sql", tc.newVersion)
				const oldSQL = "create table inv_deferred_old (id integer);\n"
				newSQL := "-- pgmigrate:supersedes " + oldName + " sha256:" + pgmigrate.Checksum([]byte(oldSQL)) + "\ncreate table inv_deferred_new (id integer);\n"
				dir := writeMigrationsDir(t, map[string]string{oldName: oldSQL, newName: newSQL})
				code, stdout, stderr := runCommand(t, "inventory", "--recorded", writeRecorded(t, ""), "--migrations", dir)
				if code != exitNoAnswer || stdout != "" || !strings.Contains(stderr, "the set refused") ||
					!strings.Contains(stderr, "deferred") || !strings.Contains(stderr, oldName) || !strings.Contains(stderr, newName) {
					t.Fatalf("deferred pair refusal: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
				}
			})
		}
	})
	t.Run("embedded set", func(t *testing.T) {
		t.Parallel()
		code, stdout, stderr := runCommand(t, "inventory", "--recorded", writeRecorded(t, ""))
		if code != exitDone || !strings.Contains(stdout, "inventory database: eligible\n") {
			t.Fatalf("embedded inventory: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
}

func writeMigrationsDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "migrations")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func writeRecorded(t *testing.T, text string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "recorded.tsv")
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

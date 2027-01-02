package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// restoreOutputRow is a value that the server quotes when it refuses the row. Its second and third
// lines read as the lines that the restore looks for in pg_restore's and psql's output.
const restoreOutputRow = "a-planted-title\npg_restore: from TOC entry 1; 2 3 TABLE a-planted-title owner\npsql:a-planted-title:4: ERROR:  PLANT:"

// restoreOutputDump writes a dump whose table items takes rows only in the database it was dumped
// from, so that every other database refuses each of its rows.
func restoreOutputDump(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	admin, _ := restoreTestServer(t)
	dsn := testdb.DatabaseOn(t, admin, "", "restore_test")
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, `create table items (id integer, title text, check (current_database() = `+
		`'`+conn.Config().Database+`'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `insert into items values (1, $1)`, restoreOutputRow); err != nil {
		t.Fatal(err)
	}
	source, err := newRestoreTarget(dsn)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := source.run(ctx, newLogger("restore-test", io.Discard), "pg_dump", "--format=custom", "--file="+filepath.Join(dir, "items.pgdump")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeRestoreOutputManifest(t *testing.T, dir string, load []dumpLoadStep) {
	t.Helper()
	var parts []map[string]any
	var listed []string
	for _, step := range load {
		if slices.Contains(listed, step.Part) {
			continue
		}
		listed = append(listed, step.Part)
		raw, err := os.ReadFile(filepath.Join(dir, step.Part))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		parts = append(parts, map[string]any{"name": step.Part, "sha256": hex.EncodeToString(sum[:]), "bytes": len(raw)})
	}
	snapshot := restoreRecentSnapshot().Format(time.RFC3339Nano)
	writeRestoreTestManifest(t, dir, map[string]any{
		"format": 1, "snapshot_time": snapshot, "started_at": snapshot, "finished_at": snapshot,
		"source":         map[string]any{"instance": "restore-test", "database": "dispatch", "server_version": "18"},
		"release":        map[string]any{"image": "none", "last_migration": "0"},
		"masked_columns": restoreMaskedColumns, "parts": parts, "load": load,
	})
}

// runRestoreOutput runs loadgen restore of dir and returns what it printed, its error, and the
// directory of its -dsn-file.
func runRestoreOutput(t *testing.T, dir string, args ...string) (string, error, string) {
	t.Helper()
	return runRestoreOutputWith(t, append([]string{"-dump", dir, "-dump-prefix", "dumps/test/"}, args...)...)
}

func runRestoreOutputWith(t *testing.T, args ...string) (string, error, string) {
	t.Helper()
	work := t.TempDir()
	dsnFile := filepath.Join(work, "dsn")
	if err := os.WriteFile(dsnFile, []byte(restoreTestTarget(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	printed, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = printed.Close() }()
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = printed, printed
	err = runRestore(append(args, "-dsn-file", dsnFile))
	os.Stdout, os.Stderr = stdout, stderr
	raw, readErr := os.ReadFile(printed.Name())
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(raw), err, work
}

// TestTheRestorePrintsNoRowThatAServerRefuses: where the target refuses a row, neither the restore's
// log nor its error holds the row's text, and they name what failed. The output of pg_restore and of
// psql, which quotes the row, is whole in a file beside -dsn-file that only its owner may read, and
// the log names that file. Rows that the restore itself hands to the server, a .copy part's and those of a
// table that goes over several sessions, are in no such file, and the error wraps the server's.
//
//nolint:paralleltest // it replaces os.Stderr, where loadgen restore logs.
func TestTheRestorePrintsNoRowThatAServerRefuses(t *testing.T) {
	dir := restoreOutputDump(t)
	structure := dumpLoadStep{Part: "items.pgdump", Section: "pre-data"}
	for _, tc := range []struct {
		program string
		step    dumpLoadStep
		body    string
		log     string
		err     string
		jobs    string
		code    string
	}{
		{"pg_restore", dumpLoadStep{Part: "items.pgdump", Section: "data"}, "", "at TABLE DATA public items", "load step 1 (items.pgdump --section=data)", "1", ""},
		{"", dumpLoadStep{Part: "items.pgdump", Section: "data"}, "", "", "load step 1 (items.pgdump --section=data): TABLE DATA public items: database error (SQLSTATE 23514)", "8", "23514"},
		{"psql", dumpLoadStep{Part: "items.sql"}, "select 1;\nselect '" + restoreOutputRow + "'::integer;\n", "at line 4 of the script (SQLSTATE 22P02)", "load step 1 (items.sql)", "1", ""},
		{"", dumpLoadStep{Part: "items.copy", Table: "items", Columns: []string{"id", "title"}}, "a-planted-title\tfirst\n", "", "load step 1 (items.copy): database error (SQLSTATE 22P02) at COPY items, line 1, column id", "1", "22P02"},
	} {
		t.Run(tc.step.Part+tc.step.Section+tc.jobs, func(t *testing.T) {
			if tc.body != "" {
				part := filepath.Join(dir, tc.step.Part)
				if err := os.WriteFile(part, []byte(tc.body), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(part) })
			}
			writeRestoreOutputManifest(t, dir, []dumpLoadStep{structure, tc.step})
			printed, err, work := runRestoreOutput(t, dir, "-jobs", tc.jobs)
			if err == nil {
				t.Fatal("the restore loaded a row that the target refuses")
			}
			if !strings.Contains(err.Error(), tc.err) {
				t.Errorf("the restore answered %v; want an error with %q", err, tc.err)
			}
			if strings.Contains(err.Error(), "planted") {
				t.Errorf("the restore's error holds a row's text: %v", err)
			}
			if strings.Contains(printed, "planted") || strings.Contains(printed, "PLANT") {
				t.Errorf("the restore's log holds a row's text:\n%s", printed)
			}
			if !strings.Contains(printed, tc.log) {
				t.Errorf("the restore's log lacks %q:\n%s", tc.log, printed)
			}
			if tc.program == "" {
				var server *pgconn.PgError
				if !errors.As(err, &server) || server.Code != tc.code {
					t.Errorf("the restore's error wraps the server's error %v; want SQLSTATE %s", server, tc.code)
				}
				return
			}
			named := regexp.MustCompile(tc.program + `: exit status [1-9]\d*, (\d+) lines of output in (` + regexp.QuoteMeta(work) + `/\S+\.log)`).FindStringSubmatch(printed)
			if named == nil {
				t.Fatalf("the restore's log names no file beside -dsn-file that holds %s's output:\n%s", tc.program, printed)
			}
			output, err := os.ReadFile(named[2])
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(output), "a-planted-title") || fmt.Sprint(strings.Count(string(output), "\n")) != named[1] {
				t.Errorf("the file holds %d lines, %s logged; want %s's whole output, which quotes the row:\n%s", strings.Count(string(output), "\n"), named[1], tc.program, output)
			}
			info, err := os.Stat(named[2])
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("the file's mode is %o; want 600", info.Mode().Perm())
			}
		})
	}
}

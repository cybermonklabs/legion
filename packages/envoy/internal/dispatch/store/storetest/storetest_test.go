package storetest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestMain(m *testing.M) { os.Exit(Main(m)) }

// makeTemplate writes the pilot's timing line of a template (timing.go) once, however many tests
// ask for it, with the seconds the template took to make, its fill's among them.
//
// Not parallel: it calls t.Setenv, for the outputs directory Bazel gives a test.
func TestATemplateWritesItsTimingLineOnce(t *testing.T) {
	ready(t)
	outputs := t.TempDir()
	t.Setenv(outputsVariable, outputs)
	end, bounded := testdb.ConnectEnd(t)
	const fill = 50 * time.Millisecond
	for range 2 {
		_, err := makeTemplate("the timing row's (TestATemplateWritesItsTimingLineOnce)", end, bounded, emptyTemplate, "fill",
			func(string, string) error {
				time.Sleep(fill)
				return nil
			})
		if err != nil {
			t.Fatalf("make the template: %v", err)
		}
	}
	text, err := os.ReadFile(filepath.Join(outputs, timingFile))
	if err != nil {
		t.Fatalf("read the timing file: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("the timing file holds %d lines, want the template's one: %q", len(lines), text)
	}
	var got struct {
		Service string  `json:"service"`
		Part    string  `json:"part"`
		Seconds float64 `json:"seconds"`
		PID     int     `json:"pid"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatalf("the timing line %q is no JSON object: %v", lines[0], err)
	}
	if got.Service != "postgres" || got.Part != "template" || got.PID != os.Getpid() {
		t.Errorf("the timing line is %+v, want service postgres, part template and this process's pid %d", got, os.Getpid())
	}
	if got.Seconds < fill.Seconds() {
		t.Errorf("the template's line holds %v seconds, less than its fill's %v", got.Seconds, fill.Seconds())
	}
}

// Open clones the template by copying its files (the package comment says why). The test reads
// the write-ahead log of the one backend that runs a clone (pg_stat_get_backend_wal, Postgres 18),
// so what other sessions on the server write does not count.
func TestACloneWritesTheLogOfAFileCopyNotOfTheTemplate(t *testing.T) {
	Open(t) // makes Open's template, or skips the test
	templates.Lock()
	template := templates.byKey[openKey].name
	templates.Unlock()
	ctx := context.Background()
	conn, err := shared.admin.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire an admin connection: %v", err)
	}
	defer conn.Release()
	var templateBytes int64
	if err := conn.QueryRow(ctx, "select pg_database_size($1)", template).Scan(&templateBytes); err != nil {
		t.Fatalf("read the template's size: %v", err)
	}

	name := randomName(t, "dispatch_test_")
	before := backendWALBytes(t, conn)
	if _, err := conn.Exec(ctx, cloneStatement(name, template)); err != nil {
		t.Fatalf("clone the template: %v", err)
	}
	dropDatabase(name)
	written := backendWALBytes(t, conn) - before

	if written > templateBytes/100 {
		t.Fatalf("one clone wrote %d bytes of write-ahead log, more than a hundredth of the %d-byte template: it went through the log", written, templateBytes)
	}
	t.Logf("one clone wrote %d bytes of write-ahead log; the template holds %d bytes", written, templateBytes)
}

// backendWALBytes is the write-ahead log conn's backend has written. pg_stat_get_backend_wal
// reads the counters the backend last flushed, and the forced flush runs as its own statement ends.
func backendWALBytes(t *testing.T, conn *pgxpool.Conn) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := conn.Exec(ctx, "select pg_stat_force_next_flush()"); err != nil {
		t.Fatalf("force the backend's statistics flush: %v", err)
	}
	var written int64
	if err := conn.QueryRow(ctx, "select wal_bytes::bigint from pg_stat_get_backend_wal(pg_backend_pid())").Scan(&written); err != nil {
		t.Fatalf("read the backend's write-ahead log: %v", err)
	}
	return written
}

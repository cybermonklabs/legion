package storetest

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

func TestMain(m *testing.M) { os.Exit(Main(m)) }

// prereqRecorder is a testing.TB that keeps what requireServerURL's testprereq.Require asked of
// it instead of ending the test, so the test reads the failure or the skip a real test would get.
type prereqRecorder struct {
	testing.TB
	failed, skipped string
}

func (r *prereqRecorder) Helper() {}

func (r *prereqRecorder) Fatalf(format string, args ...any) { r.failed = fmt.Sprintf(format, args...) }

func (r *prereqRecorder) Skipf(format string, args ...any) { r.skipped = fmt.Sprintf(format, args...) }

// With DISPATCH_TEST_DATABASE_URL unset, requireServerURL fails the test on GitHub Actions, naming
// the variable and the jobs that must set it, and skips it, naming the variable, where
// GITHUB_ACTIONS is unset; with it set, it answers the URL and does neither. The test calls the
// helper alone, never ready: ready with no URL would run the package's one admin pool open with
// it and leave that open failed for every later test of the binary. Not parallel: it sets the
// process's variables.
func TestRequireServerURLFailsOnGitHubActionsAndSkipsElsewhere(t *testing.T) {
	const server = "postgres://storetest@127.0.0.1:1/postgres"
	t.Run("on GitHub Actions", func(t *testing.T) {
		t.Setenv("GITHUB_ACTIONS", "true")
		fixtureenv.Unset(t, DatabaseURLEnv)
		missing := &prereqRecorder{TB: t}
		requireServerURL(missing)
		if !strings.Contains(missing.failed, DatabaseURLEnv+" must be set") || !strings.Contains(missing.failed, "envoy-go-race") || missing.skipped != "" {
			t.Errorf("with %s unset under GITHUB_ACTIONS=true the helper failed with %q and skipped with %q, want a failure naming the variable and the jobs, and no skip", DatabaseURLEnv, missing.failed, missing.skipped)
		}
		t.Setenv(DatabaseURLEnv, server)
		present := &prereqRecorder{TB: t}
		if got := requireServerURL(present); got != server || present.failed != "" || present.skipped != "" {
			t.Errorf("with %s set the helper answered %q, failed with %q and skipped with %q, want the URL and neither", DatabaseURLEnv, got, present.failed, present.skipped)
		}
	})
	t.Run("off GitHub Actions", func(t *testing.T) {
		fixtureenv.Unset(t, "GITHUB_ACTIONS", DatabaseURLEnv)
		missing := &prereqRecorder{TB: t}
		requireServerURL(missing)
		if !strings.Contains(missing.skipped, DatabaseURLEnv+" must be set") || missing.failed != "" {
			t.Errorf("with %s and GITHUB_ACTIONS unset the helper skipped with %q and failed with %q, want a skip naming the variable and no failure", DatabaseURLEnv, missing.skipped, missing.failed)
		}
		t.Setenv(DatabaseURLEnv, server)
		present := &prereqRecorder{TB: t}
		if got := requireServerURL(present); got != server || present.failed != "" || present.skipped != "" {
			t.Errorf("with %s set the helper answered %q, failed with %q and skipped with %q, want the URL and neither", DatabaseURLEnv, got, present.failed, present.skipped)
		}
	})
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

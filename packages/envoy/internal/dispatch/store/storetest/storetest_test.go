package storetest

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost"
)

func TestMain(m *testing.M) { os.Exit(Main(m)) }

// On this branch, the measured WAL_LOG trial of INFRA-7830, which is never merged, Open clones the
// template through the write-ahead log (cloneStatement; the package comment says why). The test
// keeps the name it has on main, where it fails a clone that writes more than a hundredth of the
// template's size into the log, so that both sides of the trial's measured pair run the same tests;
// here it asserts the trial's strategy instead, and fails a clone that writes no more than that
// hundredth: such a clone copied the template's files, as a file copy does, which writes a few
// hundred bytes of log. It holds the clone to no upper bound, since none has been measured for
// WAL_LOG on today's CI; it logs the bytes, the trial's figure for one clone. The test reads the
// write-ahead log of the one backend that runs a clone (pg_stat_get_backend_wal, Postgres 18), so
// what other sessions on the server write does not count, and the clone's create span names its
// strategy.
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
	span := testdbcost.Start(t, "create", "storetest_test.clone", testdbcost.String("database", "test"),
		testdbcost.String("from", "template"), testdbcost.String("strategy", "wal_log"), testdbcost.DB(name))
	_, err = conn.Exec(ctx, cloneStatement(name, template))
	span.End(err)
	if err != nil {
		t.Fatalf("clone the template: %v", err)
	}
	dropDatabase(name)
	written := backendWALBytes(t, conn) - before

	if written <= templateBytes/100 {
		t.Fatalf("one clone wrote %d bytes of write-ahead log, no more than a hundredth of the %d-byte template: it copied the template's files rather than writing them through the log", written, templateBytes)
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

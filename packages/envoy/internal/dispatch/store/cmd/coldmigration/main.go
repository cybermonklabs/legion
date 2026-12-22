// Command coldmigration measures one cold migration of Dispatch's whole migration set: it makes an
// empty database on the Postgres server --database-url names, opens a store on it, measures the
// CPU time Store.Migrate uses from the call to its return, in the server's processes and its own,
// prints that time against --bound, and drops the database.
//
// Why it is measured, and how: the store's tests build their templates from one cold migration
// (storetest's Open, and the store package's own templates) under -race, so each of their runs pays
// the migration before the tests that need the schema start. The package's test
// coldmigration_test calls the command's run in its race-built test binary, against a PostgreSQL
// server of its own. It measures CPU time, not wall time: a loaded machine stretches the wall time
// of the same work and leaves its CPU time about as it is, so the test runs beside other tests
// and its result is reused until the migrations or the store change.
//
// It prints two lines on stdout: the count of migrations, the CPU time and the bound, then
// "cold migration: ok" or "cold migration: OVER THE BOUND: <seconds> s of CPU time is above
// <bound>". It exits 0 at or under the bound and 1 above it. It exits 2 when it cannot take the
// measurement (a flag missing or wrong, a server it cannot reach or whose processes it cannot
// read, a migration refused or failed) or cannot drop the database it made, with a line on stderr
// that names the cause. No line names the URL, which carries the server's password.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/pgdsn"
)

// The command's exits: the migration took the bound or less, it took longer, and no measurement
// was taken or the database it made was not dropped.
const (
	exitWithin     = 0
	exitOver       = 1
	exitUnmeasured = 2
)

// urlFlag is the flag that names the server, as a refusal of its value names it.
const urlFlag = "--database-url"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the command over args: it writes the verdict's two lines to stdout and each failure to
// stderr, and answers the exit. It drops the database it made on every path, a failed migration's
// included, and a failed drop exits 2 whatever the verdict.
func run(args []string, stdout, stderr io.Writer) (code int) {
	flags := flag.NewFlagSet("coldmigration", flag.ContinueOnError)
	flags.SetOutput(stderr)
	serverURL := flags.String("database-url", "", "the URL of the Postgres server to make the empty database on (required)")
	bound := flags.Duration("bound", 0, "the most CPU time the migration may use, a duration above zero such as 20s (required)")
	if err := flags.Parse(args); err != nil {
		return exitUnmeasured
	}
	switch {
	case flags.NArg() > 0:
		// The arguments are not printed: a URL given without its flag would be one of them.
		_, _ = fmt.Fprintf(stderr, "cold migration: it takes no argument but its two flags, and was given %d\n", flags.NArg())
		return exitUnmeasured
	case *serverURL == "":
		_, _ = fmt.Fprintf(stderr, "cold migration: %s is required: the URL of the Postgres server to make the empty database on\n", urlFlag)
		return exitUnmeasured
	case *bound <= 0:
		_, _ = fmt.Fprintln(stderr, "cold migration: --bound is required: the most CPU time the migration may use, a duration above zero such as 20s")
		return exitUnmeasured
	}
	server, err := serverOf(*serverURL)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	migrations, err := store.MigrationCount()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	ctx := context.Background()
	name, err := createEmptyDatabase(ctx, *serverURL)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	defer func() {
		if err := dropDatabase(ctx, *serverURL, name); err != nil {
			_, _ = fmt.Fprintf(stderr, "cold migration: %v; drop it by hand\n", err)
			code = exitUnmeasured
		}
	}()
	var walBefore string
	if err := adminRow(ctx, *serverURL, `select pg_current_wal_lsn()::text`, nil, &walBefore); err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: experiment: wal before: %v\n", err)
	}
	took, err := cpuMigrate(ctx, testdb.DatabaseURL(server, name))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	blocks, wal, countErr := workCounts(ctx, *serverURL, name, walBefore)
	_, _ = fmt.Fprintf(stdout, "cold migration: experiment: %d blocks hit or read, %d WAL bytes, error %v\n", blocks, wal, countErr)
	within, lines := verdict(migrations, took, *bound)
	for _, line := range lines {
		_, _ = fmt.Fprintln(stdout, line)
	}
	if !within {
		return exitOver
	}
	return exitWithin
}

// verdict is the two lines the command prints for a cold migration of migrations files that used
// took of CPU time, against bound, and whether it passes: a migration that uses exactly the bound
// passes. The time is printed in seconds to the nanosecond, so a time a hair above the bound never
// reads as the bound itself.
func verdict(migrations int, took, bound time.Duration) (bool, [2]string) {
	seconds := strconv.FormatFloat(took.Seconds(), 'f', -1, 64)
	measured := fmt.Sprintf("cold migration: %d migrations of Dispatch's set in %s s of CPU time on an empty database; the bound is %s",
		migrations, seconds, bound)
	if took <= bound {
		return true, [2]string{measured, "cold migration: ok"}
	}
	return false, [2]string{measured, fmt.Sprintf("cold migration: OVER THE BOUND: %s s of CPU time is above %s", seconds, bound)}
}

// serverOf is the server serverURL names, which the database's own URL is built from
// (testdb.DatabaseURL). It refuses, before anything connects, a URL pgdsn refuses (one a driver
// would print part of the credential of) and one that is no postgres:// URL. No refusal quotes the
// URL: url.Parse's error does, so it is not printed.
func serverOf(serverURL string) (url.URL, error) {
	if err := pgdsn.Refusal(urlFlag, serverURL); err != nil {
		return url.URL{}, err
	}
	server, err := url.Parse(serverURL)
	if err != nil || (server.Scheme != "postgres" && server.Scheme != "postgresql") {
		return url.URL{}, fmt.Errorf("%s is no postgres:// or postgresql:// URL", urlFlag)
	}
	return *server, nil
}

// createEmptyDatabase makes a database of its own on the server serverURL names and answers its
// name, NewDatabaseName's of "cold_migration". It is a copy of template1's files (strategy
// file_copy) with JIT off (testdb.WithoutJIT), as each template the store's tests migrate is
// (storetest's OpenFrom; docs/testing/a-database-a-go-test-creates.md, "A database a Go test creates"), so the migration runs
// as theirs does. A database it made and could not turn JIT off on, it drops again.
func createEmptyDatabase(ctx context.Context, serverURL string) (string, error) {
	name, err := testdb.NewDatabaseName("cold_migration")
	if err != nil {
		return "", err
	}
	if err := admin(ctx, serverURL, "create database "+name+" strategy file_copy"); err != nil {
		return "", fmt.Errorf("create the database %s: %w", name, err)
	}
	if err := admin(ctx, serverURL, testdb.WithoutJIT(name)); err != nil {
		if dropErr := dropDatabase(ctx, serverURL, name); dropErr != nil {
			return "", fmt.Errorf("turn JIT off on the database %s: %w; and %w, so drop it by hand", name, err, dropErr)
		}
		return "", fmt.Errorf("turn JIT off on the database %s: %w", name, err)
	}
	return name, nil
}

// dropDatabase drops the database name with (force), which ends any backend still attached to it,
// a pool's connection the migration left open among them.
func dropDatabase(ctx context.Context, serverURL, name string) error {
	if err := admin(ctx, serverURL, "drop database if exists "+name+" with (force)"); err != nil {
		return fmt.Errorf("drop the database %s: %w", name, err)
	}
	return nil
}

// cpuMigrate opens a store on the database databaseURL names and measures its Migrate alone, from
// the call to its return: the CPU time the Postgres server's processes and this process used
// (cpuSpent), which other work on the machine leaves about as it is, where it stretches the wall
// time. The open before it and the pool's close after it are outside the measurement. The server
// is the one the store's first connection reaches: its backend's parent is the postmaster.
func cpuMigrate(ctx context.Context, databaseURL string) (time.Duration, error) {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return 0, fmt.Errorf("open a store on the database: %w", err)
	}
	defer database.Pool.Close()
	var backend int
	if err := database.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
		return 0, fmt.Errorf("read the server's backend process: %w", err)
	}
	postmaster, err := parentOf(backend)
	if err != nil {
		return 0, err
	}
	before, err := cpuSpent(postmaster)
	if err != nil {
		return 0, err
	}
	if err := database.Migrate(ctx); err != nil {
		return 0, fmt.Errorf("migrate the database: %w", err)
	}
	after, err := cpuSpent(postmaster)
	if err != nil {
		return 0, err
	}
	return after - before, nil
}

// workCounts (experiment) waits until no backend is attached to the database name, so each one's
// counts reached pg_stat_database when it exited, and answers its blocks hit or read and the WAL
// written since walBefore.
func workCounts(ctx context.Context, serverURL, name, walBefore string) (blocks, wal int64, err error) {
	for range 100 {
		var attached int
		if err := adminRow(ctx, serverURL, `select count(*) from pg_stat_activity where datname = $1`, []any{name}, &attached); err != nil {
			return 0, 0, err
		}
		if attached == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := adminRow(ctx, serverURL, `select coalesce(blks_hit + blks_read, 0) from pg_stat_database where datname = $1`, []any{name}, &blocks); err != nil {
		return 0, 0, err
	}
	if err := adminRow(ctx, serverURL, `select pg_wal_lsn_diff(pg_current_wal_lsn(), $1::pg_lsn)::bigint`, []any{walBefore}, &wal); err != nil {
		return blocks, 0, err
	}
	return blocks, wal, nil
}

// adminRow scans one row of query over a connection of its own to the server serverURL names.
func adminRow(ctx context.Context, serverURL, query string, args []any, dest ...any) error {
	connectCtx, cancel := context.WithTimeout(ctx, testdb.NoDeadlineConnectTimeout)
	defer cancel()
	conn, err := pgx.Connect(connectCtx, serverURL)
	if err != nil {
		return pgdsn.ConnectError(urlFlag, serverURL, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	return conn.QueryRow(ctx, query, args...).Scan(dest...)
}

// admin runs one statement over a connection of its own to the server serverURL names: create
// database and drop database run neither inside a transaction nor on the database they name. The
// connect waits testdb.NoDeadlineConnectTimeout at most, since pgx.Connect gives a URL that names
// no connect_timeout no bound at all. A failed connect names the server's address and never the
// URL (pgdsn.ConnectError).
func admin(ctx context.Context, serverURL, statement string) error {
	connectCtx, cancel := context.WithTimeout(ctx, testdb.NoDeadlineConnectTimeout)
	defer cancel()
	conn, err := pgx.Connect(connectCtx, serverURL)
	if err != nil {
		return pgdsn.ConnectError(urlFlag, serverURL, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, statement)
	return err
}

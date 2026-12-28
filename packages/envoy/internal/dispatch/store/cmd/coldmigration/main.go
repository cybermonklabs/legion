// Command coldmigration measures one cold migration of Dispatch's whole migration set: it makes an
// empty database on the Postgres server --database-url names, opens a store on it, runs
// Store.Migrate, counts the shared-buffer blocks the database's backends hit or read
// (pg_stat_database's blks_hit and blks_read), prints that count against --bound, and drops the
// database.
//
// Why it is measured, and how: the store's tests build their templates from one cold migration
// (storetest's Open, and the store package's own templates), so each of their runs pays the
// migration before the tests that need the schema start. The package's test coldmigration_test
// calls the command's run against a PostgreSQL server of its own. It counts work, not time: wall
// time and CPU time both stretch on a loaded machine (CPU time grew from 18 s to 46 s beside 32
// busy loops on 16 CPUs), where the block count of the same migrations moves by under 3%. So the
// test runs beside other tests, and its result is reused until the migrations or the store change.
//
// It prints two lines on stdout: the count of migrations the migration applies
// (store.MigrationCount: the set's baseline as one and each file it does not cover), the blocks
// and the bound, then "cold migration: ok" or "cold migration: OVER THE BOUND: <blocks> blocks is
// above <bound>". It exits 0 at or under the bound and 1 above it. It exits 2 when it cannot take
// the measurement (a flag missing or wrong, a server it cannot reach, a migration refused or
// failed) or cannot drop the database it made, with a line on stderr that names the cause. No line
// names the URL, which carries the server's password.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/pgdsn"
)

const (
	exitWithin     = 0
	exitOver       = 1
	exitUnmeasured = 2
)

const urlFlag = "--database-url"

const detachWait = 10 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) (code int) {
	flags := flag.NewFlagSet("coldmigration", flag.ContinueOnError)
	flags.SetOutput(stderr)
	serverURL := flags.String("database-url", "", "the URL of the Postgres server to make the empty database on (required)")
	bound := flags.Int64("bound", 0, "the most shared-buffer blocks the migration may hit or read, a count above zero such as 900000 (required)")
	if err := flags.Parse(args); err != nil {
		return exitUnmeasured
	}
	switch {
	case flags.NArg() > 0:
		_, _ = fmt.Fprintf(stderr, "cold migration: it takes no argument but its two flags, and was given %d\n", flags.NArg())
		return exitUnmeasured
	case *serverURL == "":
		_, _ = fmt.Fprintf(stderr, "cold migration: %s is required: the URL of the Postgres server to make the empty database on\n", urlFlag)
		return exitUnmeasured
	case *bound <= 0:
		_, _ = fmt.Fprintln(stderr, "cold migration: --bound is required: the most shared-buffer blocks the migration may hit or read, a count above zero such as 900000")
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
	if err := migrate(ctx, testdb.DatabaseURL(server, name)); err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	blocks, err := blocksOf(ctx, *serverURL, name)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	within, lines := verdict(migrations, blocks, *bound)
	for _, line := range lines {
		_, _ = fmt.Fprintln(stdout, line)
	}
	if !within {
		return exitOver
	}
	return exitWithin
}

func verdict(migrations int, blocks, bound int64) (bool, [2]string) {
	measured := fmt.Sprintf("cold migration: %d migrations of Dispatch's set hit or read %d blocks on an empty database; the bound is %d",
		migrations, blocks, bound)
	if blocks <= bound {
		return true, [2]string{measured, "cold migration: ok"}
	}
	return false, [2]string{measured, fmt.Sprintf("cold migration: OVER THE BOUND: %d blocks is above %d", blocks, bound)}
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

func dropDatabase(ctx context.Context, serverURL, name string) error {
	if err := admin(ctx, serverURL, "drop database if exists "+name+" with (force)"); err != nil {
		return fmt.Errorf("drop the database %s: %w", name, err)
	}
	return nil
}

func migrate(ctx context.Context, databaseURL string) error {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open a store on the database: %w", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate the database: %w", err)
	}
	return nil
}

func blocksOf(ctx context.Context, serverURL, name string) (int64, error) {
	var tracking string
	if err := adminRow(ctx, serverURL, `select current_setting('track_counts')`, nil, &tracking); err != nil {
		return 0, fmt.Errorf("read whether the server counts blocks (track_counts): %w", err)
	}
	if tracking != "on" {
		return 0, fmt.Errorf("the server keeps no block counts (track_counts is %q)", tracking)
	}
	for deadline := time.Now().Add(detachWait); ; {
		var attached int
		if err := adminRow(ctx, serverURL, `select count(*) from pg_stat_activity where datname = $1`, []any{name}, &attached); err != nil {
			return 0, fmt.Errorf("read the backends on the database %s: %w", name, err)
		}
		if attached == 0 {
			break
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("%d backends are still on the database %s %s after the store closed its pool", attached, name, detachWait)
		}
		time.Sleep(100 * time.Millisecond)
	}
	var blocks int64
	if err := adminRow(ctx, serverURL, `select blks_hit + blks_read from pg_stat_database where datname = $1`, []any{name}, &blocks); err != nil {
		return 0, fmt.Errorf("read the blocks of the database %s: %w", name, err)
	}
	if blocks <= 0 {
		return 0, fmt.Errorf("the database %s counted %d blocks after a migration of the whole set: its counts were not kept or were reset", name, blocks)
	}
	return blocks, nil
}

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

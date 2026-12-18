// Command coldmigration times one cold migration of Dispatch's whole migration set: it makes an
// empty database on the Postgres server --database-url names, opens a store on it, times
// Store.Migrate from the call to its return, prints that time against --bound, and drops the
// database.
//
// Why it is measured, and where: the store's tests build their templates from one cold migration
// (storetest's Open, and the store package's own templates), so each run of them pays the
// migration's time before the tests that need the schema start. The bound, 20 s, holds for this
// command built with -race and run on a native arm64 machine, as CI's ubuntu-24.04-arm runners
// are, against a Postgres server started with CI's service command line
// (.github/scripts/postgres-service-settings.sh --command); under gVisor the same run takes about
// three times as long. No CI job runs it: the store's README says how to ("A cold migration of
// the whole set stays under 20 s").
//
// It prints two lines on stdout: the count of migrations, the time and the bound, then
// "cold migration: ok" or "cold migration: OVER THE BOUND: <seconds> s is above <bound>". It exits
// 0 at or under the bound and 1 above it. It exits 2 when it cannot take the measurement (a flag
// missing or wrong, a server it cannot reach, a migration refused or failed) or cannot drop the
// database it made, with a line on stderr that names the cause. No line names the URL, which
// carries the server's password.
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
	bound := flags.Duration("bound", 0, "the longest the migration may take, a duration above zero such as 20s (required)")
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
		_, _ = fmt.Fprintln(stderr, "cold migration: --bound is required: the longest the migration may take, a duration above zero such as 20s")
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
	took, err := timeMigrate(ctx, testdb.DatabaseURL(server, name))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "cold migration: no measurement: %v\n", err)
		return exitUnmeasured
	}
	within, lines := verdict(migrations, took, *bound)
	for _, line := range lines {
		_, _ = fmt.Fprintln(stdout, line)
	}
	if !within {
		return exitOver
	}
	return exitWithin
}

// verdict is the two lines the command prints for a cold migration of migrations files that took
// took, against bound, and whether it passes: a migration that takes exactly the bound passes. The
// time is printed in seconds to the nanosecond the clock gave, so a time a hair above the bound
// never reads as the bound itself.
func verdict(migrations int, took, bound time.Duration) (bool, [2]string) {
	seconds := strconv.FormatFloat(took.Seconds(), 'f', -1, 64)
	measured := fmt.Sprintf("cold migration: %d migrations of Dispatch's set in %s s on an empty database; the bound is %s",
		migrations, seconds, bound)
	if took <= bound {
		return true, [2]string{measured, "cold migration: ok"}
	}
	return false, [2]string{measured, fmt.Sprintf("cold migration: OVER THE BOUND: %s s is above %s", seconds, bound)}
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
// (storetest's OpenFrom; docs/testing.md, "A database a Go test creates"), so the migration runs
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

// timeMigrate opens a store on the database databaseURL names and times its Migrate alone, from
// the call to its return: the open before it and the pool's close after it are outside the time.
func timeMigrate(ctx context.Context, databaseURL string) (time.Duration, error) {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return 0, fmt.Errorf("open a store on the database: %w", err)
	}
	defer database.Pool.Close()
	began := time.Now()
	err = database.Migrate(ctx)
	took := time.Since(began)
	if err != nil {
		return 0, fmt.Errorf("migrate the database: %w", err)
	}
	return took, nil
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

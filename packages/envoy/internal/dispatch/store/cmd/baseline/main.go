// Command baseline makes, judges and proves the baseline of Dispatch's migration set: the file
// from which an empty database builds the schema and rows of the files it covers, which stay in
// the set (pgmigrate.Baseline).
//
//	baseline cut --database-url <server> --repo <checkout> --from <commit> --release <commit> --cut <version> --version <version> [--out <file>]
//	baseline inventory --recorded <file> [--migrations <dir>] [--label <name>]
//	baseline prove --database-url <server> --repo <checkout>
//
// cut replays the files of the commit --from names through version --cut twice, each on an empty
// database of the server, and writes the baseline of version --version from the first: into the
// checkout's internal/dispatch/store/migrations, or into --out. Both commits must be commits of
// the checkout's refs/remotes/origin/main, and --release, the release the proof of an upgrade
// migrates first, an ancestor of --from (cut.go says each step).
//
// inventory judges a deployed database's schema_migrations, read as the COPY text of its version,
// name, checksum and applied_checksum, with the runner's own judgment and plan against this
// binary's embedded set or the set in --migrations, and names the highest eligible cut
// (inventory.go).
//
// prove compares a database each baseline of this binary's set builds with one the runner of the
// commit it was cut from built, and a database the newest baseline's release migrated and this
// binary moved forward with one this binary migrated from empty; the commits are the ones each
// baseline's header pins, so the proof reads no variable (prove.go).
//
// It exits 0 when it wrote the baseline, the database is eligible or the proof holds; 1 on a
// finding: a database that is not eligible, or a proof that fails; and 2 when it has no answer: a
// flag missing or wrong, a server it cannot reach, a set or a cut it refuses, or a commit that is
// not one of main. Each failure prints a line on stderr that names its cause. No line names a URL,
// which carries the server's password.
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

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/pgdsn"
)

// The command's exits.
const (
	exitDone     = 0
	exitFinding  = 1
	exitNoAnswer = 2
)

// urlFlag is the flag that names the server, as a refusal of its value names it.
const urlFlag = "--database-url"

// usage is the command's synopsis, printed with a refusal of its subcommand.
const usage = `usage:
  baseline cut --database-url <server> --repo <checkout> --from <commit> --release <commit> --cut <version> --version <version> [--out <file>]
  baseline inventory --recorded <file> [--migrations <dir>] [--label <name>]
  baseline prove --database-url <server> --repo <checkout>`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the command over args: its subcommand's lines to stdout, each failure to stderr, and its
// exit.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "cut":
			return runCut(args[1:], stdout, stderr)
		case "inventory":
			return runInventory(args[1:], stdout, stderr)
		case "prove":
			return runProve(args[1:], stdout, stderr, embeddedHead)
		}
	}
	// The argument is not printed: a URL given without its flag could be it.
	_, _ = fmt.Fprintf(stderr, "baseline: the first argument names no subcommand; give cut, inventory or prove\n%s\n", usage)
	return exitNoAnswer
}

// parseFlags keeps the flag package's errors from quoting a value that may be a database URL,
// including one supplied as an unknown flag's name.
func parseFlags(flags *flag.FlagSet, args []string, stderr io.Writer) bool {
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		if err != flag.ErrHelp {
			_, _ = fmt.Fprintf(stderr, "%s: a flag is unknown, missing its value, or has a value of the wrong type\n", flags.Name())
		}
		flags.SetOutput(stderr)
		flags.PrintDefaults()
		return false
	}
	return true
}

// serverOf is the server serverURL names, which each database's own URL is built from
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

// databaseURLOf is the URL of the database name on the server serverURL names, which serverOf has
// accepted.
func databaseURLOf(serverURL, name string) string {
	server, _ := serverOf(serverURL)
	return testdb.DatabaseURL(server, name)
}

// scratchDatabase is a database the command made on the server: by its name, and by the URL that
// names it, which carries the server's password and is never printed.
type scratchDatabase struct {
	name, url string
}

// createDatabase makes an empty database of its own on the server serverURL names, which may name
// a database of that server: a copy of template1's files (strategy file_copy) with JIT off
// (testdb.WithoutJIT), as cmd/coldmigration makes one and as each template the store's tests
// migrate is made, so each migration here runs as theirs does. Its name is prefix and random hex
// (testdb.NewDatabaseName). A database it made and could not turn JIT off on, it drops again.
func createDatabase(ctx context.Context, serverURL, prefix string) (scratchDatabase, error) {
	if _, err := serverOf(serverURL); err != nil {
		return scratchDatabase{}, err
	}
	name, err := testdb.NewDatabaseName(prefix)
	if err != nil {
		return scratchDatabase{}, err
	}
	if err := admin(ctx, serverURL, "create database "+name+" strategy file_copy"); err != nil {
		return scratchDatabase{}, fmt.Errorf("create the database %s: %w", name, err)
	}
	database := scratchDatabase{name: name, url: databaseURLOf(serverURL, name)}
	if err := admin(ctx, serverURL, testdb.WithoutJIT(name)); err != nil {
		if dropErr := database.drop(ctx, serverURL); dropErr != nil {
			return scratchDatabase{}, fmt.Errorf("turn JIT off on the database %s: %w; and %w", name, err, dropErr)
		}
		return scratchDatabase{}, fmt.Errorf("turn JIT off on the database %s: %w", name, err)
	}
	return database, nil
}

// dropTimeout bounds a drop's attempts (testdb.Drop), which a client that keeps reconnecting
// would otherwise hold forever.
const dropTimeout = 2 * time.Minute

// drop drops the database over a connection of its own to the server serverURL names, trying
// again while a session of it is still exiting (testdb.Drop). A failure names the database, so a
// person can drop it by hand.
func (d scratchDatabase) drop(ctx context.Context, serverURL string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropTimeout)
	defer cancel()
	conn, err := connect(ctx, serverURL)
	if err != nil {
		return fmt.Errorf("drop the database %s: %w; drop it by hand", d.name, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if err := testdb.Drop(ctx, conn, d.name); err != nil {
		return fmt.Errorf("drop the database %s: %w; drop it by hand", d.name, err)
	}
	return nil
}

// admin runs one statement over a connection of its own to the server serverURL names: create
// database and drop database run neither inside a transaction nor on the database they name.
func admin(ctx context.Context, serverURL, statement string) error {
	conn, err := connect(ctx, serverURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, statement)
	return err
}

// connect opens a connection to the database databaseURL names. The connect waits
// testdb.NoDeadlineConnectTimeout at most, since pgx.Connect gives a URL that names no
// connect_timeout no bound at all. A failed connect names the server's address and never the URL
// (pgdsn.ConnectError).
func connect(ctx context.Context, databaseURL string) (*pgx.Conn, error) {
	connectCtx, cancel := context.WithTimeout(ctx, testdb.NoDeadlineConnectTimeout)
	defer cancel()
	conn, err := pgx.Connect(connectCtx, databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(urlFlag, databaseURL, err)
	}
	return conn, nil
}

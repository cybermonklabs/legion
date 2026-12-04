package dispatchstack

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// stackDatabaseName is the database each stack's own server holds, named the same in each: the
// stacks are separate clusters, and nothing outside a stack reads it.
const stackDatabaseName = "dispatch_e2e"

// createStackDatabase creates the database name on admin's server for a stack's Dispatch: the
// bare database (createDatabase) and then the vector extension in it, which Dispatch's migration
// 0072 needs and which only a superuser may create where the server's template holds none. Every
// Dispatch database of a stack is made here and nowhere else: the binaries provider's template,
// the image provider's database, a row's own database and dispatch:local's. A database a stack
// starts from something other than an empty one (a clone of a named data shape) is a change to
// this function alone.
func createStackDatabase(ctx context.Context, admin *pgx.Conn, name string) error {
	if err := createDatabase(ctx, admin, name); err != nil {
		return err
	}
	config := admin.Config().Copy()
	config.Database = name
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("connect to the new database %s: %w", pgx.Identifier{name}.Sanitize(), err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "create extension if not exists vector"); err != nil {
		return fmt.Errorf("create the vector extension in %s: %w", pgx.Identifier{name}.Sanitize(), err)
	}
	return nil
}

// createDatabase creates the database name on admin's server, empty: a copy of template1's files
// (docs/testing.md, "A database a Go test creates"), with JIT off for every session on it, as
// production's database runs. name is quoted, so it is taken as it is spelled. The real broker's
// database is made here, and not by createStackDatabase, since it is no Dispatch database.
func createDatabase(ctx context.Context, admin *pgx.Conn, name string) error {
	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "create database "+quoted+" strategy file_copy"); err != nil {
		return fmt.Errorf("create the database %s: %w", quoted, err)
	}
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(quoted)); err != nil {
		return fmt.Errorf("turn JIT off in the database %s: %w", quoted, err)
	}
	return nil
}

// dropDatabase drops the database name from the server the URL admin names (dropDatabaseOn): the
// database --own-database or create-db made, and the real broker's, which the launcher made on a
// server it did not start.
func dropDatabase(ctx context.Context, admin, name string) error {
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return fmt.Errorf("drop the database %s: %w", pgx.Identifier{name}.Sanitize(), err)
	}
	defer conn.Close(ctx)
	if err := dropDatabaseOn(ctx, conn, name); err != nil {
		return fmt.Errorf("drop the database %s: %w", pgx.Identifier{name}.Sanitize(), err)
	}
	return nil
}

// dropDatabaseOn drops the database name from admin's server, ending every session on it first,
// and drops nothing where it does not exist. name is quoted, so it is taken as it is spelled.
func dropDatabaseOn(ctx context.Context, admin *pgx.Conn, name string) error {
	_, err := admin.Exec(ctx, "drop database if exists "+pgx.Identifier{name}.Sanitize()+" with (force)")
	return err
}

// CreateDatabase is `dispatch-stack create-db --name <name>`: it creates the stack database name
// (createStackDatabase) on the server DATABASE_URL names, and writes the new database's URL to
// stdout, one line: DATABASE_URL with its database replaced (withDatabase), so a socket
// directory's URL names the same server. A row that starts its own servers on a database of its
// own (e2e/served-addresses.e2e.ts) makes it here and drops it with DropDatabase.
func CreateDatabase(ctx context.Context, name string, stdout io.Writer) error {
	if name == "" {
		return UsageError{"--name names the database to create"}
	}
	server, err := databaseServer(os.LookupEnv)
	if err != nil {
		return err
	}
	made, err := withDatabase(server, name)
	if err != nil {
		return err
	}
	if err := createOn(ctx, server, name); err != nil {
		return fmt.Errorf("make the database %s on the server %s names: %w", pgx.Identifier{name}.Sanitize(), databaseURLVariable, err)
	}
	_, err = fmt.Fprintln(stdout, made)
	return err
}

// DropDatabase is `dispatch-stack drop-db --name <name>`: it drops the database name from the
// server DATABASE_URL names, ending every session on it first, and drops nothing where it does not
// exist (dropDatabase).
func DropDatabase(ctx context.Context, name string) error {
	if name == "" {
		return UsageError{"--name names the database to drop"}
	}
	server, err := databaseServer(os.LookupEnv)
	if err != nil {
		return err
	}
	return dropDatabase(ctx, server, name)
}

// withDatabase is the URL raw naming the database name in every field pgx selects a database by
// (testdb.DatabaseURL): its path, with no dbname or database pair left in its query, which pgx
// reads over the path. The server, user, password and every other parameter stay, a socket
// directory's host parameter among them. raw is a URL, as every DATABASE_URL the launcher takes
// is (databaseURLRefusal). A failure names no part of raw, which can carry a password.
func withDatabase(raw, name string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("the database URL does not parse as a URL, so the database %s cannot be named in it", name)
	}
	return testdb.DatabaseURL(*parsed, name), nil
}

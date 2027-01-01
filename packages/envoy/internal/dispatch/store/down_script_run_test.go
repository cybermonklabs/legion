package store

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

// psqlRun is one way psql runs a file given with -f once a statement of the file fails.
type psqlRun struct {
	// name is the command an operator types for it.
	name string
	// stops is whether psql stops at the failed statement, as -v ON_ERROR_STOP=1 makes it, rather
	// than go on to the next statement, as it does by default.
	stops bool
}

var (
	psqlGoesOn = psqlRun{name: "psql -f", stops: false}
	psqlStops  = psqlRun{name: "psql -v ON_ERROR_STOP=1 -f", stops: true}
	// psqlRuns are both: a rollback script must leave the same database whichever one an operator
	// types.
	psqlRuns = []psqlRun{psqlGoesOn, psqlStops}
)

// runDownScript runs migrations/<name>.down.sql on store's database as run runs it, on a session of
// its own that opens no transaction (runStatements), and answers the error of the first statement
// that failed. Only the script's own begin and commit, or the commits inside its DO block, then
// bound its transactions. Two other ways of sending the file hide that. Sent whole in one Exec, it
// is one simple query, since pgx sends a text with no arguments so, and PostgreSQL runs a simple
// query of several statements as one implicit transaction, whether the script has begin and commit
// or not. Sent a statement at a time through store.Pool, each statement can land on another
// connection, and the pool closes a connection handed back inside a transaction, so a script's
// begin ends with its connection and every statement after it commits on its own. When the run ends
// inside the script's transaction, as psqlStops's run does when a statement after begin fails,
// psql's session ends and the server rolls that transaction back; the helper sends the rollback
// itself before it closes the session, so the next session that locks the script's tables does not
// wait for the closing one.
func runDownScript(t *testing.T, store *Store, name string, run psqlRun) error {
	t.Helper()
	ctx := context.Background()
	text, err := migrationFiles.ReadFile("migrations/" + name + ".down.sql")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to run %s.down.sql: %v", name, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	ran := runStatements(ctx, conn, string(text), run)
	if conn.PgConn().TxStatus() != 'I' {
		if _, err := conn.Exec(ctx, "rollback"); err != nil {
			t.Fatalf("roll back the transaction %s.down.sql left open: %v", name, err)
		}
	}
	return ran
}

// runStatements runs text on conn as psql runs a file: each statement alone, split at each
// semicolon outside quotes and comments (pgmigrate.Statements), in a simple query of its own, and
// past a statement that fails it goes on to the next or stops there, as run says. It answers the
// error of the first statement that failed, naming the statement.
func runStatements(ctx context.Context, conn *pgx.Conn, text string, run psqlRun) error {
	var first error
	for _, statement := range pgmigrate.Statements(text) {
		if _, err := conn.Exec(ctx, statement); err != nil {
			if first == nil {
				first = fmt.Errorf("%s: %w", statement, err)
			}
			if run.stops {
				break
			}
		}
	}
	return first
}

func runDownFileAs(t *testing.T, s *Store, conn *pgx.Conn, role string, migration pgmigrate.Migration) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, "create table schema_migrations (version bigint primary key); insert into schema_migrations values ("+
		strconv.Itoa(migration.Version)+"); grant select, delete on schema_migrations to "+role); err != nil {
		t.Fatalf("record %s's version: %v", migration.Name, err)
	}
	if err := runStatements(ctx, conn, migration.Down, psqlStops); err != nil {
		t.Fatalf("run %s as %s runs it, as %s: %v", migration.DownName, psqlStops.name, role, err)
	}
	var recorded int
	if err := s.Pool.QueryRow(ctx, "select count(*) from schema_migrations").Scan(&recorded); err != nil {
		t.Fatalf("count the versions after %s: %v", migration.DownName, err)
	}
	if recorded != 0 {
		t.Errorf("after %s schema_migrations records %d versions, want none, so the next boot applies the migration again", migration.DownName, recorded)
	}
}

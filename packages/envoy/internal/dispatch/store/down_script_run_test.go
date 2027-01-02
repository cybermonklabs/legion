package store

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type psqlRun struct {
	name  string
	stops bool
}

var (
	psqlGoesOn = psqlRun{name: "psql -f", stops: false}
	psqlStops  = psqlRun{name: "psql -v ON_ERROR_STOP=1 -f", stops: true}
	psqlRuns   = []psqlRun{psqlGoesOn, psqlStops}
)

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

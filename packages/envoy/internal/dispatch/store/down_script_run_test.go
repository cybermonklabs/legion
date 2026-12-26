package store

import (
	"context"
	"fmt"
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

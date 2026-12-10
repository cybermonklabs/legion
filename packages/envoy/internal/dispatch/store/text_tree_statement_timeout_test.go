package store

import (
	"context"
	"testing"
	"time"
)

// Every connection of the display tree fill's pool (Pool.TextTrees) runs under
// TextTreeStatementTimeout, which Postgres holds each of the fill's statements to, while the shared
// pool, which the requests' reads and stores of trees run on, keeps the database's default of no
// timeout. The shared pool's reading is the control: it shows the timeout is the fill pool's own and
// not the database's or the connection string's. Both of the fill pool's connections are held at
// once, so each one is read and not the same one twice.
func TestEveryConnectionOfTheDisplayTreeFillsPoolBoundsItsStatements(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := migratedToOne(t)

	var shared string
	if err := store.Pool.QueryRow(ctx, "show statement_timeout").Scan(&shared); err != nil {
		t.Fatalf("control: show the shared pool's statement_timeout: %v", err)
	}
	if shared != "0" {
		t.Fatalf("control: the shared pool reads statement_timeout = %q, want the database's default 0", shared)
	}

	if _, err := store.Pool.TextTrees(); err != nil {
		t.Fatalf("open the display tree fill's pool: %v", err)
	}
	if TextTreeStatementTimeout != time.Minute {
		t.Fatalf("TextTreeStatementTimeout is %s; this test reads Postgres's spelling of a minute", TextTreeStatementTimeout)
	}
	for index := range textTreePoolSize {
		conn, err := store.Pool.textTrees.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire connection %d of the display tree fill's pool: %v", index, err)
		}
		defer conn.Release()
		var bound string
		if err := conn.QueryRow(ctx, "show statement_timeout").Scan(&bound); err != nil {
			t.Fatalf("show connection %d's statement_timeout: %v", index, err)
		}
		if bound != "1min" {
			t.Errorf("connection %d of the display tree fill's pool reads statement_timeout = %q, want 1min", index, bound)
		}
	}
}

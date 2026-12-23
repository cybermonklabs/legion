package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestEveryConnectionOfTheOutboxPoolEndsATransactionLeftIdle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := migratedToOne(t)
	if _, err := database.Pool.Outbox(); err != nil {
		t.Fatalf("open the outbox pool: %v", err)
	}
	for index := range database.Pool.sizes.Outbox {
		conn, err := database.Pool.outbox.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire outbox connection %d: %v", index, err)
		}
		defer conn.Release()
		var seconds float64
		if err := conn.QueryRow(ctx, `select extract(epoch from current_setting('idle_in_transaction_session_timeout')::interval)::double precision`).Scan(&seconds); err != nil {
			t.Fatalf("read outbox connection %d's idle transaction bound: %v", index, err)
		}
		if got := time.Duration(seconds * float64(time.Second)); got != 10*time.Second {
			t.Errorf("outbox connection %d has idle transaction bound %s, want 10s", index, got)
		}
	}

	var shared string
	if err := database.Pool.QueryRow(ctx, "show idle_in_transaction_session_timeout").Scan(&shared); err != nil {
		t.Fatalf("read the shared pool's idle transaction bound: %v", err)
	}
	if shared != "0" {
		t.Errorf("shared pool idle transaction bound = %q, want the database default 0", shared)
	}
	fresh, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open a connection from the shared pool's configuration: %v", err)
	}
	defer fresh.Close(context.Background())
	if err := fresh.QueryRow(ctx, "show idle_in_transaction_session_timeout").Scan(&shared); err != nil {
		t.Fatalf("read a fresh shared connection's idle transaction bound: %v", err)
	}
	if shared != "0" {
		t.Errorf("fresh shared connection idle transaction bound = %q, want the database default 0", shared)
	}
}

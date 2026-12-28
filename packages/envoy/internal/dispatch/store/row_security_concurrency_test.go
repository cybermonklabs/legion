package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func beginRowSecurityTransaction(t *testing.T, ctx context.Context, database *Store, options pgx.TxOptions) (pgx.Tx, uint32) {
	t.Helper()
	tx, err := database.Pool.BeginTx(ctx, options)
	if err != nil {
		t.Fatalf("begin a row-security transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx, tx.Conn().PgConn().PID()
}

func startRowSecurityStatement(t *testing.T, ctx context.Context, tx pgx.Tx, statement string, args ...any) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	answered := make(chan error, 1)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		_, err := tx.Exec(ctx, statement, args...)
		answered <- err
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the row-security statement worker to return before transaction cleanup", joined)
	})
	return answered
}

func requireRowSecurityFields(t *testing.T, row pgx.Row, expected string) {
	t.Helper()
	var got, want map[string]any
	if err := row.Scan(&got); err != nil {
		t.Fatalf("read the stored row's protection: %v", err)
	}
	if err := json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatalf("decode the expected protection: %v", err)
	}
	for column, value := range want {
		if held, found := got[column]; !found || !reflect.DeepEqual(held, value) {
			t.Errorf("stored %s = %#v (present %t), want %#v", column, held, found, value)
		}
	}
}

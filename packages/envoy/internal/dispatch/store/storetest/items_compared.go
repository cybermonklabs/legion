package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const itemsCompared = 20270101000200

// RequireItemsFollowTheGraph runs the migration that compares every comment, question, answer and
// follower with the graph, and fails the test where it stops. It connects by itself, because the
// store's pool refuses a do block. A test of a program that writes such rows drops the facts of
// hand-written rows (facts.DropHandWrittenRows) before the program runs, or the database gives those
// rows what the program left out.
func RequireItemsFollowTheGraph(t testing.TB, database *store.Store) {
	t.Helper()
	comparison, err := store.MigrationText(itemsCompared)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect to compare the items with the graph: %v", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	if _, err := conn.Exec(t.Context(), comparison); err != nil {
		t.Errorf("the comparison of the items with the graph stopped: %.2000v", err)
	}
}

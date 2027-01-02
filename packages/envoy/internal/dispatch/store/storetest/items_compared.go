package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const itemsCompared = 20270101000200

const copiesAsTheyStood = `
	alter table public.asks add column answer jsonb, add column resolution jsonb;
	create table public.ask_followers (ask_id uuid, session_id text, since timestamptz, node_kind text, node_address text);
	set local session_replication_role = replica;
	update public.asks a set answer = given.answer, resolution = given.resolution
	from public.ask_answers given where given.ask_id = a.id;
	insert into public.ask_followers (ask_id, session_id, since, node_kind, node_address)
	select ask_id, session_id, since, 'ask', ask_id::text from public.ask_follows;`

// RequireItemsFollowTheGraph runs the migration that compares every comment, question, answer and
// follower with the graph, and fails the test where it stops. The server writes no answer, resolution
// or follower in a row, and the migration compares rows that have them. So a row without them gets
// them from the graph first, in a transaction that is rolled back. It connects by itself, because the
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
	if _, err := conn.Exec(t.Context(), "begin;"+copiesAsTheyStood+comparison+";rollback"); err != nil {
		t.Errorf("the comparison of the items with the graph stopped: %.2000v", err)
	}
}

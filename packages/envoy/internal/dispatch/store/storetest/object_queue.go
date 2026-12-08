package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RecordObjectQueue installs on database a trigger that records, in test_object_queue_record, the
// kind and key of every row object_nodes_owed (migration 20261208100000) takes, whether an insert
// writes it or queues it again (the queue triggers' `on conflict ... do update`, which fires the
// update triggers), and answers a reader of that record: each "kind key" it holds, in order. A key
// that a pass deletes from the queue later is still read, so a writer that inserts its row before
// its node fails the test that reads the record, whatever clears the queue afterwards.
func RecordObjectQueue(t testing.TB, database *store.Store) func() []string {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		create table test_object_queue_record (kind text not null, key text not null);
		create function test_object_queue_record() returns trigger language plpgsql as $$
		begin
		  insert into test_object_queue_record (kind, key) values (new.kind, new.key);
		  return null;
		end $$;
		create trigger test_object_queue_record after insert or update on object_nodes_owed for each row
		  execute function test_object_queue_record();
	`); err != nil {
		t.Fatalf("install the record of the object queue's writes: %v", err)
	}
	return func() []string {
		t.Helper()
		rows, err := database.Pool.Query(context.Background(), `select kind || ' ' || key from test_object_queue_record order by kind, key`)
		if err != nil {
			t.Fatalf("read the record of the object queue's writes: %v", err)
		}
		queued, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the record of the object queue's writes: %v", err)
		}
		return queued
	}
}

package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// historyTables are the typed history tables, <entity>_history of each of store.HistoryEntities.
var historyTables = func() []string {
	tables := make([]string, len(store.HistoryEntities))
	for index, entity := range store.HistoryEntities {
		tables[index] = entity + "_history"
	}
	return tables
}()

// eventsWithHistory makes a database whose events carry ids from 1 and whose histories each hold a
// row of every event, so the tests need no migration.
func eventsWithHistory(t *testing.T, events int, tables []string) *pgx.Conn {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `create table events (id bigserial primary key, kind text)`); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if _, err := conn.Exec(ctx, `create table `+pgx.Identifier{table}.Sanitize()+` (event_id bigint unique)`); err != nil {
			t.Fatal(err)
		}
	}
	for range events {
		var id int64
		if err := conn.QueryRow(ctx, `insert into events (kind) values ('seeded') returning id`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		for _, table := range tables {
			if _, err := conn.Exec(ctx, `insert into `+pgx.Identifier{table}.Sanitize()+` values ($1)`, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	return conn
}

func historyIDs(t *testing.T, conn *pgx.Conn, table string) []int64 {
	t.Helper()
	rows, err := conn.Query(t.Context(), `select event_id from `+pgx.Identifier{table}.Sanitize()+` order by event_id`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestEventLogResetClearsHistoryBeforeReusingAnID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn := eventsWithHistory(t, 1, historyTables)
	if _, err := conn.Exec(ctx, `truncate events restart identity cascade;`+ClearEventHistory); err != nil {
		t.Fatal(err)
	}
	for _, table := range historyTables {
		if ids := historyIDs(t, conn, table); len(ids) != 0 {
			t.Fatalf("%s still holds history rows %v after the log reset", table, ids)
		}
	}
	var reused int64
	if err := conn.QueryRow(ctx, `insert into events (kind) values ('reset') returning id`).Scan(&reused); err != nil {
		t.Fatal(err)
	}
	if reused != 1 {
		t.Fatalf("reused event ID = %d, want 1", reused)
	}
	for _, table := range historyTables {
		if _, err := conn.Exec(ctx, `insert into `+pgx.Identifier{table}.Sanitize()+` values ($1)`, reused); err != nil {
			t.Fatalf("reuse event ID in %s: %v", table, err)
		}
	}
}

func TestEventLogResetWithoutHistoryKeepsItsStatement(t *testing.T) {
	t.Parallel()
	conn := eventsWithHistory(t, 1, nil)
	if _, err := conn.Exec(t.Context(), `delete from events;`+ClearEventHistory+`alter sequence events_id_seq restart`); err != nil {
		t.Fatalf("reset a log migrated before the histories: %v", err)
	}
}

func TestDeleteEventsRemovesOnlyItsHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tables := historyTables[:2]
	conn := eventsWithHistory(t, 2, tables)
	tag, err := DeleteEvents(ctx, conn, `delete from events where id = $1 returning id`, 1)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("deleted %d events, want 1", tag.RowsAffected())
	}
	for _, table := range tables {
		if ids := historyIDs(t, conn, table); len(ids) != 1 || ids[0] != 2 {
			t.Fatalf("%s holds history rows %v, want only the kept event 2", table, ids)
		}
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := DeleteEvents(ctx, tx, `delete from events where id = $1 returning id`, 2); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if ids := historyIDs(t, conn, table); len(ids) != 1 || ids[0] != 2 {
			t.Fatalf("after the caller rolled back, %s holds %v, want event 2", table, ids)
		}
	}
}

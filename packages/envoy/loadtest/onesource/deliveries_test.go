package onesource_test

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func oldEvents(t *testing.T, conn *pgx.Conn, through int64, old, newer []int64) {
	t.Helper()
	mustExec(t, conn, `set session_replication_role = replica; drop view if exists event_delivery, event_delivery_outstanding, event_delivery_published; drop table if exists event_delivery_rollout, event_delivery_state cascade;
		create table event_delivery_rollout (one boolean, cursor_id bigint default 0, through_id bigint, seeded boolean default false);
		create table event_delivery_state (id bigint primary key, published_at timestamptz, attempt_count integer, next_attempt_at timestamptz, published_destinations text[], publish_error text, refused_destinations jsonb, owed_keys text[], owed_seq integer);
		insert into projects (key, name, default_assignee) values ('OLD', 'old', 'alice')`)
	mustExec(t, conn, `insert into event_delivery_rollout (one, through_id) values (true, $1)`, through)
	mustExec(t, conn, `insert into events (id, project_key, seq, type, actor, payload, notify, published_at, attempt_count, publish_error) overriding system value
		select n, 'OLD', n % 1000000, 'project.updated', '{"kind": "user", "id": "alice"}', '{}', false, case when n % 3 > 0 then now() end, n % 7, 'error ' || n from unnest($1::bigint[]) n`, slices.Concat(old, newer))
	mustExec(t, conn, `reset session_replication_role`)
}

func TestTheProgramGivesEachOldEventItsDeliveryOnce(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	const jump = 1_798_736_434_749
	oldEvents(t, conn, jump+4, []int64{1, 2, 3, 250, 251, 500, jump, jump + 1, jump + 3, jump + 4}, []int64{jump + 5, jump + 250})
	mustExec(t, conn, `insert into event_delivery_state (id, publish_error) values (2, 'what the worker copied')`)
	deliver := func() (string, error) {
		var log bytes.Buffer
		err := onesource.Deliver(t.Context(), onesource.NewLog(&log, time.Now), conn.Config(), 3)
		return log.String(), err
	}
	said, err := deliver()
	if err != nil || !strings.Contains(said, `"done":true,"events":9,"still_without":0,"took":`) {
		t.Errorf("the first time: %v, %s", err, said)
	}
	var same, newer, worker int
	if err := conn.QueryRow(t.Context(), `select count(*) filter (where (s.published_at, s.attempt_count, s.next_attempt_at, s.published_destinations, s.publish_error, s.refused_destinations, s.owed_keys, s.owed_seq)
			is not distinct from (e.published_at, e.attempt_count, e.next_attempt_at, e.published_destinations, e.publish_error, e.refused_destinations, e.owed_keys, e.owed_seq)),
		count(*) filter (where s.id > 1798736434753), count(*) filter (where s.publish_error = 'what the worker copied') from event_delivery_state s join events e using (id)`).Scan(&same, &newer, &worker); err != nil {
		t.Fatal(err)
	}
	if same != 9 || newer != 0 || worker != 1 {
		t.Errorf("%d rows are as in events, %d are of newer events, and %d of the worker's stand; want 9, 0 and 1", same, newer, worker)
	}
	if said, err := deliver(); err != nil || said != "" {
		t.Errorf("the second time: %v, %s", err, said)
	}
	mustExec(t, conn, `delete from event_delivery_state where id in (3, 1798736434752);
		create function lose() returns trigger language plpgsql as $f$ begin if new.id = 1798736434752 then return null; end if; return new; end $f$;
		create trigger lose before insert on event_delivery_state for each row execute function lose()`)
	if said, err := deliver(); err == nil || !strings.Contains(err.Error(), "still have no row") || !strings.Contains(said, `"done":false,"events":1,"still_without":1`) {
		t.Errorf("a row is lost: %v, %s", err, said)
	}
	mustExec(t, conn, `update event_delivery_rollout set seeded = true`)
	if said, err := deliver(); err != nil || said != "" {
		t.Errorf("the worker has ended it: %v, %s", err, said)
	}
	mustExec(t, conn, `update event_delivery_rollout set seeded = false; alter table event_delivery_state drop column owed_seq cascade`)
	if said, err := deliver(); err == nil || strings.Contains(err.Error(), "still have no row") || strings.Contains(err.Error(), "stopped") || said != "" {
		t.Errorf("the table has other columns: %v, %s", err, said)
	}
}

func TestTheDeliveryOfTheOldEventsIsWaitedForAsLongAsTheWorkerCopiesIt(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	seeded := func(still, every time.Duration) (string, error) {
		var log bytes.Buffer
		err := onesource.Delivered(t.Context(), onesource.NewLog(&log, time.Now), conn, still, every)
		return log.String(), err
	}
	if said, err := seeded(0, time.Millisecond); err != nil || said != "" {
		t.Errorf("a build without the table: %v, %s", err, said)
	}
	oldEvents(t, conn, 100, []int64{90, 99}, []int64{101})
	mustExec(t, conn, `update event_delivery_rollout set cursor_id = 7`)
	if said, err := seeded(20*time.Millisecond, time.Millisecond); err == nil || !strings.Contains(err.Error(), "the delivery of no further event") || !strings.Contains(said, `"at":7,"through":100`) {
		t.Errorf("the worker copies nothing: %v, %s", err, said)
	}
	worker, err := pgx.ConnectConfig(t.Context(), conn.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.Close(context.Background()) })
	worked := make(chan error, 1)
	go func() {
		for at := range 8 {
			if _, err := worker.Exec(t.Context(), `update event_delivery_rollout set cursor_id = cursor_id + 1, seeded = $1`, at == 7); err != nil {
				worked <- err
				return
			}
			time.Sleep(150 * time.Millisecond)
		}
		worked <- nil
	}()
	said, err := seeded(time.Second, 5*time.Millisecond)
	if err := <-worked; err != nil {
		t.Fatal(err)
	}
	if err != nil || !strings.Contains(said, `"what":"the worker has copied the delivery of the old events","events":2,"took":`) || strings.Count(said, `"done":false`) < 7 {
		t.Errorf("the worker goes on for longer than it may stand still: %v, %s", err, said)
	}
	if said, err := seeded(0, time.Millisecond); err != nil || said != "" {
		t.Errorf("nothing is left: %v, %s", err, said)
	}
}

func TestTheProgramCopiesNoOldEventWhileAPageOfTheWorkerIsOpen(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	looks, err := pgx.ConnectConfig(t.Context(), conn.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = looks.Close(context.Background()) })
	oldEvents(t, conn, 10, []int64{1, 2}, nil)
	page, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := page.Exec(t.Context(), `select from event_delivery_rollout where one for update`); err != nil {
		t.Fatal(err)
	}
	copied := make(chan error, 1)
	go func() {
		copied <- onesource.Deliver(t.Context(), onesource.NewLog(&bytes.Buffer{}, time.Now), looks.Config(), 10)
	}()
	for waits := 0; waits == 0; time.Sleep(5 * time.Millisecond) {
		select {
		case err := <-copied:
			t.Fatalf("the program copies beside a page of the worker: %v", err)
		default:
		}
		if err := looks.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
	}
	if err := page.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-copied; err != nil {
		t.Error(err)
	}
}

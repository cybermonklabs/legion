package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg"
)

func TestSharedRunTriggerCapturesTheInsertTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	raw, err := pgxpool.New(ctx, testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	pool := store.NewPool(raw)
	conn, err := raw.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var enabled bool
	if err := conn.QueryRow(ctx, `select current_setting('track_commit_timestamp') = 'on'`).Scan(&enabled); err != nil || !enabled {
		t.Fatalf("commit timestamp fixture requires track_commit_timestamp=on: %v, %v", enabled, err)
	}
	if _, err := conn.Exec(ctx, `create table public.events (id bigint primary key, issue_key text, artifact_id uuid, project_key text, type text, payload jsonb);
		create table public.handoffs (id uuid, issue_key text, body text, unique (issue_key, id));
		create table public.check_results (id uuid primary key, observed text, negative_control text);
		create table public.doc_updates (artifact_id uuid, version bigint, update bytea)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, commitTriggerSQL); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `insert into public.events values
		(1, 'COPY-1', null, 'COPY', 'issue.pull_request_attribution_changed', '{}'),
		(2, 'COPY-1', null, 'COPY', 'issue.pull_request_attribution_changed', '{"body":"lgm00000004211x"}')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	before, reason := readAttributionCommits(ctx, pool, []attributionPass{{EventIDs: []int64{1, 2}}})
	if reason != "" || len(before) != 2 || before[0].Transaction != before[1].Transaction || before[0].At.IsZero() || !before[0].At.Equal(before[1].At) {
		t.Fatalf("insert transaction capture = %+v, %s", before, reason)
	}
	if _, err := conn.Exec(ctx, `update public.events set payload = '{"outbox_update":true}' where id in (1,2)`); err != nil {
		t.Fatal(err)
	}
	after, reason := readAttributionCommits(ctx, pool, []attributionPass{{EventIDs: []int64{1, 2}}})
	if reason != "" || len(after) != 2 || after[0] != before[0] || after[1] != before[1] {
		t.Fatalf("outbox update rewrote commit proof: before %+v, after %+v, %s", before, after, reason)
	}
	var marker string
	if err := conn.QueryRow(ctx, `select marker from public.loadtest_event_commits where event_id = 2`).Scan(&marker); err != nil || marker != "lgm00000004211x" {
		t.Fatalf("load marker overwritten: %q, %v", marker, err)
	}
	if _, err := conn.Exec(ctx, `delete from public.loadtest_event_commits where event_id = 2`); err != nil {
		t.Fatal(err)
	}
	r := attributionPassesRecord{Window: reportWindow{From: before[0].At.Add(-time.Second), To: before[0].At.Add(time.Minute)}, Passes: []attributionPass{{Events: 2, EventIDs: []int64{1, 2}}}}
	r.Commits, r.CommitUnmeasured = readAttributionCommits(ctx, pool, r.Passes)
	for _, m := range attributionBurstMeasures(&r) {
		if m.State != measureUnmeasured || m.Value != nil {
			t.Errorf("incomplete trigger capture qualified a burst: %+v", m)
		}
	}
}

func TestSharedRunPopulationCountsPrewindowAndBoundaryTransactions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, populationFixtureSQL); err != nil {
		t.Fatal(err)
	}
	var at time.Time
	if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	window := reportWindow{From: at.Add(-time.Hour), To: at.Add(time.Minute)}
	if _, err := pool.Exec(ctx, `insert into public.events values
		(1, $1::timestamptz - interval '1 day', null, '{}'),
		(2, $1::timestamptz + interval '1 second', null, '{}'),
		(3, $2::timestamptz, null, '{}'),
		(4, $1::timestamptz, null, '{"pending":true}'),
		(5, $1::timestamptz, $2::timestamptz, '{}')`, window.From, window.To); err != nil {
		t.Fatal(err)
	}
	open, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Rollback(ctx) }()
	if _, err := open.Exec(ctx, `insert into public.events values (6, $1, null, '{}')`, window.From); err != nil {
		t.Fatal(err)
	}
	got, err := readOutboxPopulation(ctx, pool, window)
	if err != nil || got.Unsent != 2 || got.OpenTransactions < 1 {
		t.Fatalf("pre-window unsent or invisible end-straddling transaction omitted: %+v, %v", got, err)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got, err = readOutboxPopulation(ctx, pool, window)
	if err != nil || got.Unsent != 3 {
		t.Fatalf("committed boundary transaction omitted: %+v, %v", got, err)
	}
}

const populationFixtureSQL = `create table public.events (
	id bigint primary key, created_at timestamptz, published_at timestamptz, payload jsonb);
	create table public.event_delivery_state (id bigint primary key, published_at timestamptz);
	create view public.event_delivery with (security_invoker = true) as
	select e.id, e.created_at, e.payload,
		case when s.id is not null then s.published_at else e.published_at end as published_at
	from public.events e left join public.event_delivery_state s on s.id = e.id`

func TestSharedRunPopulationUsesAuthoritativeStateRowPresence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, populationFixtureSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into public.events values
		(1, now() - interval '1 hour', null, '{}'),
		(2, now() - interval '1 hour', now(), '{}'),
		(3, now() - interval '1 hour', null, '{}');
		insert into public.event_delivery_state values (2, null), (3, now())`); err != nil {
		t.Fatal(err)
	}
	var at time.Time
	if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	window := reportWindow{From: at.Add(-time.Minute), To: at}
	got, err := readOutboxPopulation(ctx, pool, window)
	if err != nil || got.Unsent != 2 {
		t.Fatalf("absent state, present NULL and state-only completion: %+v, %v; want two unsent", got, err)
	}
	if _, err := pool.Exec(ctx, `update public.event_delivery_state set published_at = now() where id = 2;
		insert into public.event_delivery_state values (1, now())`); err != nil {
		t.Fatal(err)
	}
	got, err = readOutboxPopulation(ctx, pool, window)
	if err != nil || got.Unsent != 0 {
		t.Fatalf("state-only completion with stale legacy columns: %+v, %v; want no unsent", got, err)
	}
	if _, err := pool.Exec(ctx, `drop view public.event_delivery`); err != nil {
		t.Fatal(err)
	}
	if _, err := readOutboxPopulation(ctx, pool, window); err == nil {
		t.Fatal("missing authoritative view silently fell back to legacy events")
	}
}

func TestSharedRunPopulationRefusesAnUninspectableRoleTransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, populationFixtureSQL); err != nil {
		t.Fatal(err)
	}
	readerRole := fmt.Sprintf("outbox_reader_%d", time.Now().UnixNano())
	writerRole := fmt.Sprintf("outbox_writer_%d", time.Now().UnixNano())
	for _, role := range []string{readerRole, writerRole} {
		quoted := pgx.Identifier{role}.Sanitize()
		if _, err := pool.Exec(ctx, "create role "+quoted+" login password 'outbox-fixture'"); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := pool.Exec(context.Background(), "drop owned by "+quoted+"; drop role "+quoted); err != nil {
				t.Error(err)
			}
		}()
		if _, err := pool.Exec(ctx, "grant usage on schema public to "+quoted+
			"; grant select, insert on public.events to "+quoted+
			"; grant select on public.event_delivery_state, public.event_delivery to "+quoted); err != nil {
			t.Fatal(err)
		}
	}
	connect := func(role string) *pgx.Conn {
		t.Helper()
		config := pool.Config().ConnConfig.Copy()
		config.User, config.Password = role, "outbox-fixture"
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	reader := connect(readerRole)
	defer func() { _ = reader.Close(context.Background()) }()
	var elevated bool
	if err := reader.QueryRow(ctx, `select rolsuper or pg_has_role(current_user, 'pg_read_all_stats', 'member')
		from pg_roles where rolname = current_user`).Scan(&elevated); err != nil || elevated {
		t.Fatalf("reader must have no statistics grant: %t, %v", elevated, err)
	}
	writer := connect(writerRole)
	defer func() { _ = writer.Close(context.Background()) }()
	tx, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `insert into public.events values (1, now(), null, '{}')`); err != nil {
		t.Fatal(err)
	}
	var at time.Time
	if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	snapshot, err := reader.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Rollback(context.Background()) }()
	var hiddenState, hiddenBackend bool
	var otherHidden int64
	if err := snapshot.QueryRow(ctx, `select writer.state is null, writer.backend_type is null,
		(select count(*) from pg_stat_activity
		 where datname = current_database() and pid <> $1 and backend_type is null)
		from pg_stat_activity writer where writer.pid = $1`, writer.PgConn().PID()).Scan(&hiddenState, &hiddenBackend, &otherHidden); err != nil || !hiddenState || !hiddenBackend {
		t.Fatalf("writer session must be hidden from the reader: state %t, backend %t, %v", hiddenState, hiddenBackend, err)
	}
	got, err := readOutboxPopulation(ctx, snapshot, reportWindow{From: at.Add(-time.Minute), To: at})
	if err != nil || got.Unsent != 0 || got.HiddenTransactions != otherHidden+1 {
		t.Fatalf("writer's hidden session must add one to %d other hidden sessions: %+v, %v", otherHidden, got, err)
	}
}

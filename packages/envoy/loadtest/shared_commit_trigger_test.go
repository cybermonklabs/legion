package main

import (
	"context"
	"testing"
	"time"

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
		create table public.check_results (id uuid primary key, observed text, negative_control text)`); err != nil {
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

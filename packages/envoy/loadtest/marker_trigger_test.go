package main

import (
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestCommitTriggerExtractsTheFirstCompleteMarker(t *testing.T) {
	server := os.Getenv("LEGION_TEST_PG_DSN")
	if server == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("the marker trigger target requires its PostgreSQL service")
		}
		testdb.SkipOutsideCI(t, "LEGION_TEST_PG_DSN must name a PostgreSQL test server")
	}
	ctx := t.Context()
	dsn := testdb.DatabaseOn(t, server, "", "loadtest_marker")
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("cannot connect to the marker trigger fixture database")
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `create table public.events (id bigint primary key, type text not null, payload jsonb not null)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `create table public.doc_updates (artifact_id uuid not null, version bigint not null, update bytea not null, primary key (artifact_id, version))`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `create table public.check_results (id uuid primary key, observed text not null, negative_control text not null)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, commitTriggerSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `insert into public.events values
		(1, 'comment.created', '{"body":"before lgm00000004217x after lgm00000004318x"}'),
		(2, 'issue.updated', '{"body":"no marker here: lgm00000004219"}'),
		(3, 'comment.created', '{"body":"prefix lgm00000004399x"}'),
		(6, 'issue.updated', '{"changed":["rank"],"title":"lgm00000004223x moved"}'),
		(7, 'issue.updated', '{"changed":["title"],"title":"lgm00000004224x named"}'),
		(8, 'issue.updated', '{"changed":["title","rank"],"title":"lgm00000004225x named and moved"}'),
		(9, 'issue.updated', '{"changed":[],"title":"lgm00000004226x moved to its own place"}'),
		(10, 'issue.closed', '{"changed":["status","closed_at"],"title":"lgm00000004227x closed"}'),
		(11, 'issue.updated', '{"title":"lgm00000004228x of a server that names no changes"}')`); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `insert into public.events values
		(4, 'result.recorded', '{"check_block_id":"lgm10x","result_id":"00000000-0000-4000-8000-000000000004"}'),
		(5, 'result.recorded', '{"check_block_id":"lgm11x","result_id":"00000000-0000-4000-8000-000000000005"}');
		insert into public.check_results values
		('00000000-0000-4000-8000-000000000004', 'observed lgm00000004220x', 'control lgm00000004221x'),
		('00000000-0000-4000-8000-000000000005', 'observed without a marker', 'control lgm00000004222x')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `select event_id, type, marker from public.loadtest_event_commits order by event_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type extracted struct {
		id     int64
		kind   string
		marker string
	}
	var got []extracted
	for rows.Next() {
		var row extracted
		if err := rows.Scan(&row.id, &row.kind, &row.marker); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []extracted{
		{1, "comment.created", "lgm00000004217x"}, {3, "comment.created", "lgm00000004399x"},
		{4, "result.recorded", "lgm00000004220x"}, {5, "result.recorded", "lgm00000004222x"},
		{7, "issue.updated", "lgm00000004224x"}, {8, "issue.updated", "lgm00000004225x"}, {11, "issue.updated", "lgm00000004228x"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("trigger extracted %+v, want %+v", got, want)
	}
}

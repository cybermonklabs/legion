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
	if _, err := conn.Exec(ctx, `create table public.events (id bigint primary key, type text not null, payload jsonb not null);
		create table public.doc_updates (artifact_id uuid not null, version bigint not null, update bytea not null, primary key (artifact_id, version))`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `create table public.doc_updates (artifact_id uuid not null, version bigint not null, update bytea not null, primary key (artifact_id, version))`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, commitTriggerSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `insert into public.events values
		(1, 'comment.created', '{"body":"before lgm00000004217x after lgm00000004318x"}'),
		(2, 'issue.updated', '{"body":"no marker here: lgm00000004219"}'),
		(3, 'comment.created', '{"body":"prefix lgm00000004399x"}')`); err != nil {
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
	want := []extracted{{1, "comment.created", "lgm00000004217x"}, {3, "comment.created", "lgm00000004399x"}}
	if !slices.Equal(got, want) {
		t.Errorf("trigger extracted %+v, want %+v", got, want)
	}
}

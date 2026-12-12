package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestFillDocumentSearchLocksEachRoomBeforeItWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := store.OpenMigratedForTest(t)
	storetest.CopiesActing(t, database)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ACME', 'ACME', 'owner@example.com')`); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 120)
	for index := range ids {
		ids[index] = fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into artifacts (id, project_key, slug, name, kind, created_by)
			select id, 'ACME', 'notes-' || position, 'Notes ' || position, 'doc', '{}'::jsonb
			from unnest($1::uuid[]) with ordinality as document(id, position)`, ids); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, 1, 'Searchable text', '[]'::jsonb from unnest($1::uuid[]) as document(id)`, ids); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from document_search`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update document_search_backfill set artifact_id = '00000000-0000-0000-0000-000000000000', done = false`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	trace := &storetest.StatementRecorder{}
	filling := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = trace
	})
	var pid uint32
	if err := filling.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, ids[29]); err != nil {
		t.Fatal(err)
	}
	type result struct {
		written int64
		err     error
	}
	finished := make(chan result, 1)
	go func() {
		written, err := filling.FillDocumentSearch(ctx)
		finished <- result{written, err}
	}()
	if result, early := storetest.WaitForQueuedBehind(t, holder, pid, finished); early {
		t.Fatalf("the fill ended before waiting for room 30: %+v", result)
	}
	for index, id := range ids[:50] {
		var held bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_locks
			where database = (select oid from pg_database where datname = current_database())
			  and pid = $1 and locktype = 'advisory' and objsubid = 1 and objid = hashtext($2)::oid and granted)`, pid, id).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held != (index < 29) {
			t.Errorf("room %d held=%t, want %t", index+1, held, index < 29)
		}
	}
	var written, locks, limit int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from document_search),
		(select count(*) from pg_locks where pid = $1 and not fastpath and granted),
		current_setting('max_locks_per_transaction')::int`, pid).Scan(&written, &locks, &limit); err != nil {
		t.Fatal(err)
	}
	if written != 0 || locks > limit {
		t.Fatalf("waiting fill wrote %d rows and holds %d shared entries (limit %d)", written, locks, limit)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the search fill after room 30 is released", finished)
	if got.err != nil || got.written != 120 {
		t.Fatalf("fill wrote %d (%v), want 120", got.written, got.err)
	}
	var done bool
	if err := database.Pool.QueryRow(ctx, `select done from document_search_backfill`).Scan(&done); err != nil || !done {
		t.Fatalf("done=%t (%v), want true", done, err)
	}
	stage, batches := 0, 0
	for _, sql := range trace.Statements() {
		switch {
		case strings.Contains(sql, "with progress as materialized"):
			if stage != 0 {
				t.Fatalf("a batch started at stage %d", stage)
			}
			stage = 1
		case strings.Contains(sql, "pg_advisory_xact_lock"):
			if stage != 1 {
				t.Fatalf("room locks at stage %d, want after the id read", stage)
			}
			stage = 2
		case strings.Contains(sql, "insert into document_search"):
			if stage != 2 {
				t.Fatalf("search write at stage %d, want after all room locks", stage)
			}
			stage = 0
			batches++
		}
	}
	if batches != 4 || stage != 0 || store.DocumentSearchFillBatch != 50 {
		t.Fatalf("batches=%d stage=%d size=%d, want three nonempty batches and the final empty batch of size 50", batches, stage, store.DocumentSearchFillBatch)
	}
}

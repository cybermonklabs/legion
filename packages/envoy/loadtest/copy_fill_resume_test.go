package main

import (
	"errors"
	"maps"
	"os"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func fillFixtureExec(t *testing.T, db *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func prepareFillFixture(t *testing.T, db *store.Store) {
	t.Helper()
	p := copyProgress{pool: db.Pool, copyID: "fixture"}
	if err := p.ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.mark(t.Context(), db.Pool, copyStepRebuild, "", 0, nil); err != nil {
		t.Fatal(err)
	}
	writeFillCompatibilityBaseline(t, db)
}

func fillRowVersions(t *testing.T, db *store.Store) map[string]string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select kind||':'||id,xmin::text from public.search_items`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var key, version string
	if _, err := pgx.ForEachRow(rows, []any{&key, &version}, func() error { got[key] = version; return nil }); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCopySearchFillResumesCommittedBatches(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	fillFixtureExec(t, db, `create function public.stop_loadtest_fill() returns trigger language plpgsql as $$ begin
		if new.kind='comment' and new.id='30000000-0000-4000-8000-000000000002' then raise exception using errcode='P0001'; end if; return new; end $$;
		create trigger stop_loadtest_fill before insert on public.search_items for each row execute function public.stop_loadtest_fill()`)
	err := runCopySearchFill(t.Context(), db, "fixture", t.TempDir())
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
		t.Fatalf("stop: %v", err)
	}
	held := fillRowVersions(t, db)
	if len(held) == 0 || len(held) >= 10 {
		t.Fatalf("stopped with %d rows", len(held))
	}
	if err := requireCopySearchFill(t.Context(), db.Pool, "fixture"); err == nil {
		t.Fatal("partial cursor passed the ready guard")
	}
	steps, err := readCopySteps(t.Context(), db.Pool, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range steps.Steps {
		if step.Step == copyStepSearchFill {
			t.Fatal("partial fill appears as completed")
		}
	}
	fillFixtureExec(t, db, `drop trigger stop_loadtest_fill on public.search_items`)
	if err := runCopySearchFill(t.Context(), db, "fixture", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	after := fillRowVersions(t, db)
	for key, version := range held {
		if after[key] != version {
			t.Errorf("resumed fill rewrote %s", key)
		}
	}
	if len(after) != 10 {
		t.Fatalf("resumed with %d rows", len(after))
	}
	if err := runCopySearchFill(t.Context(), db, "fixture", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(after, fillRowVersions(t, db)) {
		t.Fatal("successful check rewrote rows")
	}
}

func TestCopySearchFillCommitsRowsWithItsCursor(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	fillFixtureExec(t, db, copySearchFillDDL, pgx.QueryExecModeSimpleProtocol)
	fillFixtureExec(t, db, `create function loadtest_fills.stop_cursor() returns trigger language plpgsql as $$ begin raise exception using errcode='P0001'; end $$;
		create trigger stop_cursor before update on loadtest_fills.search_items_fill for each row execute function loadtest_fills.stop_cursor()`)
	err := runCopySearchFill(t.Context(), db, "fixture", t.TempDir())
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
		t.Fatalf("cursor failure: %v", err)
	}
	if rows := fillRowVersions(t, db); len(rows) != 0 {
		t.Fatalf("failed cursor left %d rows", len(rows))
	}
	if err := requireCopySearchFill(t.Context(), db.Pool, "fixture"); err == nil {
		t.Fatal("failed cursor recorded success")
	}
	fillFixtureExec(t, db, `drop trigger stop_cursor on loadtest_fills.search_items_fill; drop function loadtest_fills.stop_cursor()`)
	if err := runCopySearchFill(t.Context(), db, "fixture", t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

func TestCopySearchFillLeavesOtherQueuesForTheirWorkers(t *testing.T) {
	t.Parallel()
	db := openFillCompatibilityDatabase(t, "f860341")
	prepareFillFixture(t, db)
	beforeTerms := fillCompatibilityRows(t, db, "search_term_queue", "id")
	beforeEmbeddings := fillCompatibilityRows(t, db, "embeddings", "kind,id")
	fillFixtureExec(t, db, `insert into public.search_items_queue(kind,item_id) values ('message','not-an-item'),('comment','not-an-item')`)
	if err := runCopySearchFill(t.Context(), db, "fixture", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if got := fillCompatibilityRows(t, db, "search_term_queue", "id"); !equalFillRows(got, beforeTerms) {
		t.Fatal("fill consumed the term worker's queue")
	}
	if got := fillCompatibilityRows(t, db, "embeddings", "kind,id"); !equalFillRows(got, beforeEmbeddings) {
		t.Fatal("fill changed embeddings")
	}
	var remaining int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from public.search_items_queue where item_id='not-an-item'`).Scan(&remaining); err != nil || remaining != 2 {
		t.Fatalf("unwritten queue entries: %d, %v", remaining, err)
	}
	var duplicates int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from public.search_items_queue q join public.search_items s on s.kind=q.kind and s.id=q.item_id`).Scan(&duplicates); err != nil || duplicates != 0 {
		t.Fatalf("server would repeat %d items: %v", duplicates, err)
	}
}

func equalFillRows(a, b []any) bool {
	return reflect.DeepEqual(a, b)
}

func TestCopySearchFillMatchesWorkerOnPrivateDeletedAndEmptyItems(t *testing.T) {
	for _, commit := range []string{"0840161", "f860341"} {
		t.Run(commit, func(t *testing.T) {
			db := openFillCompatibilityDatabase(t, commit)
			fillFixtureExec(t, db, `update public.projects set visibility='private';
			update public.comments set body='',deleted_at='2026-12-02',deleted_by=author where id='30000000-0000-4000-8000-000000000001';
			update public.messages set body='',deleted_at='2026-12-02',deleted_by=author where id='50000000-0000-4000-8000-000000000001';
			update public.asks set question='',options='[]',answer=null,state='open' where id='40000000-0000-4000-8000-000000000001';
			insert into public.artifact_versions(id,artifact_id,number,markdown,created_at) values ('20000000-0000-4000-8000-000000000013','10000000-0000-4000-8000-000000000001',3,'','2026-12-02');
			insert into public.artifact_deletions(artifact_id,deleted_at,deleted_by,delete_count) values ('10000000-0000-4000-8000-000000000002','2026-12-02','{"kind":"user","id":"fixture@example.invalid"}',1) on conflict(artifact_id) do update set deleted_at=excluded.deleted_at,deleted_by=excluded.deleted_by;
			insert into public.artifacts(id,project_key,slug,name,kind,created_by) values ('10000000-0000-4000-8000-000000000099','FILL','without-text','Without text','doc','{"kind":"user","id":"fixture@example.invalid"}');
			insert into public.artifact_versions(artifact_id,number,markdown) values ('10000000-0000-4000-8000-000000000099',1,null)`)
			sql, err := os.ReadFile("testdata/fillcompat/worker-f860341.sql")
			if err != nil {
				t.Fatal(err)
			}
			fillFixtureExec(t, db, `insert into public.search_items(kind,id,project_key,issue_key,author,written_at,node_kind,node_id,name,text,search) `+string(sql))
			want := fillCompatibilityRows(t, db, "search_items", "kind,id")
			words := fillCompatibilityRows(t, db, "search_word_counts", "to_jsonb(t)::text")
			terms := fillCompatibilityRows(t, db, "search_items_bm25_terms", "to_jsonb(t)::text")
			if len(want) != 10 {
				t.Fatalf("edge worker wrote %d rows", len(want))
			}
			fillFixtureExec(t, db, `truncate public.search_items,public.search_word_counts cascade; update public.search_word_projects set items=0,listed=false`)
			prepareFillFixture(t, db)
			if err := runCopySearchFill(t.Context(), db, "fixture", t.TempDir()); err != nil {
				t.Fatal(err)
			}
			for _, pair := range [][2][]any{{fillCompatibilityRows(t, db, "search_items", "kind,id"), want}, {fillCompatibilityRows(t, db, "search_word_counts", "to_jsonb(t)::text"), words}, {fillCompatibilityRows(t, db, "search_items_bm25_terms", "to_jsonb(t)::text"), terms}} {
				if !equalFillRows(pair[0], pair[1]) {
					t.Fatalf("edge rows differ: got %v, want %v", pair[0], pair[1])
				}
			}
		})
	}
}

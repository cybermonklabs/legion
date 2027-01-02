package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestMeasureFillWorkers(t *testing.T) {
	const items = 50000
	db := openFillCompatibilityDatabase(t, "f860341")
	fillFixtureExec(t, db, `begin;
				set local session_replication_role=replica;
				insert into public.issues(key,project_key,number,title,created_by,rank,created_at)
				select 'FILL-'||n,'FILL',n,(select string_agg('w'||(hashint8(n::bigint*1009+w)&8191),' ') from generate_series(1,10) w),'{"kind":"user","id":"fixture@example.invalid"}',lpad(n::text,8,'0'),'2026-12-01' from generate_series(3,$1::int) n;
				insert into public.artifacts(id,issue_key,project_key,slug,name,kind,is_primary,created_by,ref_key)
				select md5('document'||n)::uuid,'FILL-'||n,'FILL','survey-'||n,'Survey.md','doc',true,'{"kind":"user","id":"fixture@example.invalid"}','FILL-'||n||'/survey-'||n from generate_series(3,$1::int) n;
				insert into public.artifact_versions(id,artifact_id,number,markdown,created_at)
				select md5('version'||n)::uuid,md5('document'||n)::uuid,1,(select string_agg('w'||(hashint8(n::bigint*1009+w)&8191),' ') from generate_series(1,900) w),'2026-12-01' from generate_series(3,$1::int) n;
				insert into public.document_search(artifact_id,number,created_at,search)
				select md5('document'||n)::uuid,1,'2026-12-01','orchard'::tsvector from generate_series(3,$1::int) n;
				insert into public.comments(id,issue_key,author,body)
				select md5('comment'||n)::uuid,'FILL-'||n,'{"kind":"user","id":"fixture@example.invalid"}',(select string_agg('w'||(hashint8(n::bigint*1009+w)&8191),' ') from generate_series(1,120) w) from generate_series(3,$1::int) n;
				insert into public.asks(id,issue_key,author,question)
				select md5('ask'||n)::uuid,'FILL-'||n,'{"kind":"user","id":"fixture@example.invalid"}',(select string_agg('w'||(hashint8(n::bigint*1009+w)&8191),' ') from generate_series(1,60) w) from generate_series(3,$1::int) n;
				insert into public.messages(id,issue_key,author,body)
				select md5('message'||n)::uuid,'FILL-'||n,'{"kind":"user","id":"fixture@example.invalid"}',(select string_agg('w'||(hashint8(n::bigint*1009+w)&8191),' ') from generate_series(1,120) w) from generate_series(3,$1::int) n;
				commit`, pgx.QueryExecModeSimpleProtocol, items/5)
	prepareFillFixture(t, db)
	baseline := fmt.Sprintf(`{"multiple":1,"search_sources":{"issue":%d,"document":%d,"comment":%d,"ask":%d,"message":%d}}`, items/5, items/5, items/5, items/5, items/5)
	fillFixtureExec(t, db, `update public.loadtest_copy_progress set record=$1 where copy_id='fixture' and step='census'`, baseline)

	t.Logf("pool max conns %d", db.Pool.Config().MaxConns)
	fillFixtureExec(t, db, `create table public.kept_progress as table public.loadtest_copy_progress; create table public.kept_queue as table public.search_items_queue; analyze`, pgx.QueryExecModeSimpleProtocol)
	run := func(sessions int) {
		waits := map[string]int{}
		ctx, stop := context.WithCancel(t.Context())
		sampled := make(chan struct{})
		samples := 0
		go func() {
			defer close(sampled)
			for ctx.Err() == nil {
				rows, err := db.Pool.Query(ctx, `select case when query like 'update loadtest_fills.search_items_kinds%' then 'kinds row' else 'other' end || ' ' || state || ' ' || coalesce(wait_event_type || ':' || wait_event, 'CPU'), count(*)
					from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() and backend_type = 'client backend' and state <> 'idle' group by 1`)
				if err != nil {
					return
				}
				var wait string
				var n int
				if _, err := pgx.ForEachRow(rows, []any{&wait, &n}, func() error { waits[wait] += n; return nil }); err != nil {
					return
				}
				samples++
				time.Sleep(50 * time.Millisecond)
			}
		}()
		began := time.Now()
		err := runCopySearchFill(t.Context(), db, copyOptions{CopyID: "fixture", FillWorkers: sessions}, t.TempDir())
		took := time.Since(began)
		stop()
		<-sampled
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("MEASURED sessions=%d fill=%.1f s samples=%d waits=%v", sessions, took.Seconds(), samples, waits)
	}
	run(1)
	for _, table := range fillWordTables {
		fillFixtureExec(t, db, `create table public.one_`+table+` as table public.`+table)
	}
	fillFixtureExec(t, db, `truncate search_items, search_word_counts, search_word_projects, search_items_bm25_terms, search_items_queue, loadtest_copy_progress;
		insert into public.loadtest_copy_progress select * from public.kept_progress; insert into public.search_items_queue select * from public.kept_queue;
		drop schema if exists loadtest_fills cascade; analyze`, pgx.QueryExecModeSimpleProtocol)
	run(16)
	for _, table := range fillWordTables {
		var one, many, differ int
		if err := db.Pool.QueryRow(t.Context(), `with a as (select to_jsonb(t)::text as r from public.one_`+table+` t), b as (select to_jsonb(t)::text as r from public.`+table+` t)
			select (select count(*) from a), (select count(*) from b), (select count(*) from (select r from a except all select r from b) x) + (select count(*) from (select r from b except all select r from a) y)`).Scan(&one, &many, &differ); err != nil {
			t.Fatal(err)
		}
		t.Errorf("MEASURED %s one=%d sixteen=%d rows that differ=%d", table, one, many, differ)
	}
}

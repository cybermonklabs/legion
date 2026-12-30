package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZReviewPinsCost(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "CST", 1)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const documents, numbers, reviews = 1000, 60, 49
	exec(`alter table artifact_reviews drop constraint artifact_reviews_artifact_id_fkey`)
	exec(`set session_replication_role = 'replica'`)
	exec(`insert into artifact_versions (id, artifact_id, number, markdown, authors)
		select md5('v' || d || '-' || n)::uuid, md5('d' || d)::uuid, n, repeat(md5(d || '-' || n), 256), '[]' from generate_series(1, $1::integer) d, generate_series(1, $2::integer) n`, documents, numbers)
	exec(`insert into artifact_versions (id, artifact_id, number, markdown, authors)
		select md5(md5('v' || d || '-' || n)::uuid::text || ':1')::uuid, md5(md5('d' || d)::uuid::text || ':1')::uuid, n, repeat(md5('r' || d || '-' || n), 256), '[]' from generate_series(1, $1::integer) d, generate_series(1, $2::integer) n`, documents, numbers)
	exec(`insert into artifact_reviews (artifact_id, version, state, kind, actor, event_seq, carries_version, content_sha256, content_sha256_source)
		select md5('d' || d)::uuid, n, 'approved', 'person', '{"kind":"user","id":"alice"}', n, null, artifact_version_text_sha256(md5('d' || d)::uuid, n), 'backfill'
		from generate_series(1, $1::integer) d, generate_series(1, $2::integer) n`, documents, reviews)
	exec(`reset session_replication_role`)
	exec(`analyze artifact_versions`)
	exec(`analyze artifact_reviews`)
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	mp := &copyMultiplier{db: database, progress: copyProgress{pool: database.Pool, copyID: "cost"}, rec: &copyRecord{Multiple: 2}, meta: meta, writeWorkers: 1}
	if err := mp.progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := mp.maps(ctx, []string{"artifact_reviews"}); err != nil {
		t.Fatal(err)
	}
	exec(`insert into loadtest_copy.uuid_set select md5('d' || d)::uuid from generate_series(1, $1::integer) d`, documents)
	exec(`analyze loadtest_copy.uuid_set`)
	exec(`analyze loadtest_copy.src_artifact_reviews`)
	if err := mp.writeTexts(ctx, newLogger("copy"), copyOptions{}, []string{"artifact_reviews"}); err != nil {
		t.Fatal(err)
	}
	if err := mp.pauseQuietTriggers(ctx); err != nil {
		t.Fatal(err)
	}
	scans := func() (seq, idx int64) {
		t.Helper()
		exec(`select pg_stat_force_next_flush()`)
		time.Sleep(1500 * time.Millisecond)
		exec(`select pg_stat_clear_snapshot()`)
		if err := conn.QueryRow(ctx, `select seq_scan, idx_scan from pg_stat_user_tables where relname = 'artifact_versions'`).Scan(&seq, &idx); err != nil {
			t.Fatal(err)
		}
		return seq, idx
	}
	seq, idx := scans()
	began := time.Now()
	if err := mp.replicate(ctx, newLogger("copy"), "artifact_reviews", 1); err != nil {
		t.Fatal(err)
	}
	took := time.Since(began)
	seqAfter, idxAfter := scans()
	var written, own int
	if err := conn.QueryRow(ctx, `select count(*), count(*) filter (where content_sha256 = artifact_version_text_sha256(artifact_id, version) and content_sha256_source = 'backfill')
		from artifact_reviews where artifact_id in (select md5(md5('d' || d)::uuid::text || ':1')::uuid from generate_series(1, $1::integer) d)`, documents).Scan(&written, &own); err != nil {
		t.Fatal(err)
	}
	began = time.Now()
	var matched int
	if err := conn.QueryRow(ctx, `select count(*) from artifact_reviews t where t.content_sha256 = artifact_version_text_sha256(t.artifact_id, t.version)`).Scan(&matched); err != nil {
		t.Fatal(err)
	}
	t.Errorf("COST: one call for each of %d matching reviews takes %s", matched, time.Since(began))
	t.Errorf("COST: %d versions, %d reviews replicated in %s by one connection, %d of them pin their own text; artifact_versions read whole %d times, by an index %d times",
		2*documents*numbers, written, took, own, seqAfter-seq, idxAfter-idx)
}

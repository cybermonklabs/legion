package store

import (
	"context"
	"testing"
)

func TestMeaningVectorsTrackIssueEmbedding(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(query string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'issue' and id = 'LABL-1' and project_key = 'LABL' and author_kind = 'user'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'test', 'hash', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`)
	if got := count(); got != 1 {
		t.Fatalf("inserted embedding has %d meaning vectors, want 1", got)
	}
	exec(`delete from embeddings where kind = 'issue' and id = 'LABL-1'`)
	if got := count(); got != 0 {
		t.Fatalf("deleted embedding has %d meaning vectors, want 0", got)
	}
	exec(`alter table embeddings disable trigger meaning_vectors_insert`)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'test', 'hash', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`)
	if got := count(); got != 0 {
		t.Fatalf("control: disabled trigger produced %d vectors, want 0", got)
	}
}

func TestMeaningVectorsFillRequiresBackup(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`alter table embeddings disable trigger meaning_vectors_insert`)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
	      values ('issue', 'LABL-1', 'test', 'hash', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`)
	exec(`alter table embeddings enable trigger meaning_vectors_insert`)
	exec(`update meaning_vectors_fill set done = false, paused = true, requires_backup = true, backup_ref = null`)
	exec(`select public.meaning_vectors_fill_batch(200)`)
	var pausedRows int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'issue' and id = 'LABL-1'`).Scan(&pausedRows); err != nil || pausedRows != 0 {
		t.Fatalf("paused fill wrote %d vectors: %v", pausedRows, err)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set paused = false`); err == nil {
		t.Fatal("unpausing without a backup succeeded")
	}
	exec(`update meaning_vectors_fill set backup_ref = 'test backup', paused = false`)
	for range 10 {
		exec(`select public.meaning_vectors_fill_batch(200)`)
	}
	var done bool
	var count int
	if err := db.Pool.QueryRow(ctx, `select done, (select count(*) from meaning_vectors where kind = 'issue' and id = 'LABL-1') from meaning_vectors_fill`).Scan(&done, &count); err != nil {
		t.Fatal(err)
	}
	if !done || count != 1 {
		t.Fatalf("fill done=%t, issue vectors=%d; want done and one vector", done, count)
	}
}

func TestMeaningVectorsFollowEmbeddingTruncate(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const insert = `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'test', 'hash', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`
	exec(insert)
	exec(`truncate embeddings`)
	if n := count(); n != 0 {
		t.Fatalf("truncate left %d vectors", n)
	}
	exec(insert)
	exec(`alter table embeddings disable trigger meaning_vectors_truncate`)
	exec(`truncate embeddings`)
	if n := count(); n != 1 {
		t.Fatalf("control: disabled truncate trigger left %d vectors, want 1", n)
	}
}

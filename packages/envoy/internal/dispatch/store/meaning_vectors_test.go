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
	exec(storedVectors("issue", "0.01", "test", "LABL-1"))
	if got := count(); got != 1 {
		t.Fatalf("stored embedding has %d meaning vectors, want 1", got)
	}
	exec(`delete from embeddings where kind = 'issue' and id = 'LABL-1'`)
	if got := count(); got != 0 {
		t.Fatalf("deleted embedding has %d meaning vectors, want 0", got)
	}
	exec(storedVectors("issue", "0.01", "test", "LABL-1"))
	exec(`alter table embeddings disable trigger meaning_vectors_delete`)
	exec(`delete from embeddings where kind = 'issue' and id = 'LABL-1'`)
	if got := count(); got != 1 {
		t.Fatalf("control: with its trigger disabled a deleted embedding has %d meaning vectors, want 1", got)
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
	const insert = `insert into embeddings_given (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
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

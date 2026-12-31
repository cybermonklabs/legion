package embedqueue

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestCommitEmbeddingsStoresAtMostAChunkPerTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	rows := 2*commitChunkRows + 1
	seedManyIssues(t, database, "CHNK", rows, func(i int) string { return fmt.Sprintf("A chunked issue %d", i) })
	deps, _ := takeTestQueue(t, legacyQueueDeps(t, Deps{Store: database, Embedder: &fakeEmbedder{}}))
	pending, _, err := scanPending(ctx, deps, nil, scanStart)
	if err != nil || len(pending) != rows {
		t.Fatalf("scanPending = %d rows, %v; want %d rows", len(pending), err, rows)
	}
	mustExec(t, database.Pool, `create table commit_chunk_vectors (at bigint generated always as identity, xid xid8 not null)`)
	mustExec(t, database.Pool, `create function record_commit_chunk_vector() returns trigger language plpgsql as $$
		begin
		  insert into commit_chunk_vectors (xid) values (pg_current_xact_id());
		  return null;
		end $$`)
	mustExec(t, database.Pool, `create trigger record_commit_chunk_vector after insert or update of embedding on embeddings
		for each row when (new.embedding is not null) execute function record_commit_chunk_vector()`)
	succeeded, permanent, err := commitEmbeddings(ctx, deps, pending, fakeVectors(len(pending)))
	if err != nil || len(permanent) != 0 || succeeded != rows {
		t.Fatalf("commitEmbeddings = %d, %d permanent, %v; want all %d stored", succeeded, len(permanent), err, rows)
	}
	transactions, err := database.Pool.Query(ctx, `select count(*) from commit_chunk_vectors group by xid order by min(at)`)
	if err != nil {
		t.Fatal(err)
	}
	var stored []int
	for transactions.Next() {
		var n int
		if err := transactions.Scan(&n); err != nil {
			t.Fatal(err)
		}
		stored = append(stored, n)
	}
	if err := transactions.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []int{commitChunkRows, commitChunkRows, 1}; !slices.Equal(stored, want) {
		t.Fatalf("the store's transactions stored %v vectors each, want %v", stored, want)
	}
	if n := pendingCount(t, database); n != 0 {
		t.Fatalf("%d rows still queued after the store, want none", n)
	}
}

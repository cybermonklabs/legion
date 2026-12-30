package embedqueue

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	stored := witnessVectorRowsOfEachTransaction(t, database)
	succeeded, permanent, err := commitEmbeddings(ctx, deps, pending, fakeVectors(len(pending)))
	if err != nil || len(permanent) != 0 || succeeded != rows {
		t.Fatalf("commitEmbeddings = %d, %d permanent, %v; want all %d stored", succeeded, len(permanent), err, rows)
	}
	if got, want := stored(), []int{commitChunkRows, commitChunkRows, 1}; !slices.Equal(got, want) {
		t.Fatalf("the store's transactions stored %v vectors each, want %v", got, want)
	}
	if n := pendingCount(t, database); n != 0 {
		t.Fatalf("%d rows still queued after the store, want none", n)
	}
}

func TestSettlingAQueuedTextRestoresAtMostAChunkPerTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustExec(t, database.Pool, kepttriggers.DropSQL)
	activateTestQueue(t, database)
	rows := 2*commitChunkRows + 1
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
		select 'document_block', 'restored-' || n || '#b1', 'The text between', `+contentHash("'The text between'")+`,
			`+contentHash("'The text of ' || n")+`, $1, $2::vector from generate_series(1, $3::int) n`,
		configuredIdentity, embed.Literal(oneVector()), rows)
	mustExec(t, database.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash)
		select 'document_block', 'restored-' || n || '#b1', 'The text of ' || n, `+contentHash("'The text of ' || n")+`
		from generate_series(1, $1::int) n`, rows)
	model := newPlaceEmbedder(configuredIdentity)
	deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: model})
	restored := witnessVectorRowsOfEachTransaction(t, database)
	if n, failed, blocked, _, err := ProcessBatch(t.Context(), deps); err != nil || n != rows || failed != 0 || blocked || len(model.calls) != 0 {
		t.Fatalf("the take settled %d, failed %d, blocked %t in %d model calls: %v; want all %d settled in none", n, failed, blocked, len(model.calls), err, rows)
	}
	if got, want := restored(), []int{commitChunkRows, commitChunkRows, 1}; !slices.Equal(got, want) {
		t.Fatalf("the settling transactions restored %v vector rows each, want %v", got, want)
	}
	if n := pendingCount(t, database); n != 0 {
		t.Fatalf("%d rows still queued after they were settled, want none", n)
	}
}

func TestTheRecountRestoresAtMostAChunkOfWindowsPerTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustExec(t, database.Pool, kepttriggers.DropSQL)
	stop := headCoverageWorker(t, database, nil)()
	waitForHeadCoverage(t, database)
	stop()
	rows := 2*commitChunkRows + 1
	for i := range rows {
		id := fmt.Sprintf("recounted-%d#b1", i)
		headWindowVector(t, database.Pool, id, configuredIdentity, "The stored text", "2025-01-01")
		mustExec(t, database.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers)
			values ('document_block', $1, 'The stored text', `+contentHash("'The stored text'")+`, array['new-block'])`, id)
	}
	restored := witnessVectorRowsOfEachTransaction(t, database)
	if active, err := (CountsDeps{Store: database}).recountUpkeep(t.Context()); err != nil || !active {
		t.Fatalf("recount: active %t, %v", active, err)
	}
	if got, want := restored(), []int{commitChunkRows, commitChunkRows, 1}; !slices.Equal(got, want) {
		t.Fatalf("the recount's transactions restored %v vector rows each, want %v", got, want)
	}
	if n := pendingCount(t, database); n != 0 {
		t.Fatalf("%d windows still queued after the recount settled them, want none", n)
	}
}

func witnessVectorRowsOfEachTransaction(t *testing.T, database *store.Store) (written func() []int) {
	t.Helper()
	mustExec(t, database.Pool, `create table written_vector_rows (at bigint generated always as identity, xid xid8 not null);
		create function witness_written_vector_row() returns trigger language plpgsql as $$
		begin
		  insert into written_vector_rows (xid) values (pg_current_xact_id());
		  return null;
		end $$;
		create trigger witness_written_vector_row after insert or update on embeddings
		for each row when (new.embedding is not null) execute function witness_written_vector_row()`)
	return func() []int {
		t.Helper()
		found, err := database.Pool.Query(t.Context(), `select count(*)::int from written_vector_rows group by xid order by min(at)`)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := pgx.CollectRows(found, pgx.RowTo[int])
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
}

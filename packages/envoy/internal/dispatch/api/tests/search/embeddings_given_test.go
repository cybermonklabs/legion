//go:build testhooks

package search_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// giveEmbeddings is storetest.GiveEmbeddings for a fixture that can run twice on one database.
func giveEmbeddings(t testing.TB, database *store.Store) {
	t.Helper()
	var given bool
	if err := database.Pool.QueryRow(t.Context(), `select to_regclass('public.embeddings_given') is not null`).Scan(&given); err != nil {
		t.Fatalf("read whether embeddings_given stands: %v", err)
	}
	if !given {
		storetest.GiveEmbeddings(t, database)
	}
}

// fillMainsEmbeddings makes mains.embeddings, which main's frozen statements read: the texts with their vectors in one
// table, and main's graphs of them. Its vectors have the type of the copies. PostgreSQL then measures a distance under
// main's statement with the function that the head's statement uses, and the two distances are equal to the last digit.
func fillMainsEmbeddings(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			set local maintenance_work_mem = '128MB';
			set local max_parallel_maintenance_workers = 0;
			create schema mains;
			create table mains.embeddings (like public.embeddings including all, embedding public.halfvec(1536))
				with (autovacuum_enabled = false, toast.autovacuum_enabled = false);
			insert into mains.embeddings
			select e.*, v.embedding from public.embeddings e
			  left join (select distinct on (kind, id) kind, id, embedding from public.meaning_vectors order by kind, id) v
			    on v.kind = e.kind and v.id = e.id;
			create index embeddings_cosine_issue on mains.embeddings using hnsw (embedding public.halfvec_cosine_ops) where kind = 'issue';
			create index embeddings_cosine_ask_part on mains.embeddings using hnsw (embedding public.halfvec_cosine_ops) where kind = 'ask_part';
			create index embeddings_cosine_message_block on mains.embeddings using hnsw (embedding public.halfvec_cosine_ops) where kind = 'message_block'`)
		return err
	}); err != nil {
		t.Fatalf("fill mains.embeddings: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `vacuum analyze public.embeddings, mains.embeddings`); err != nil {
		t.Fatalf("vacuum the two tables of embeddings: %v", err)
	}
}

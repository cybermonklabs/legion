package storetest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// WitnessVectorWrites records every later insert and update of a row of embeddings in the table
// vector_writes: the row's kind and id, whether it holds a vector, and the writing transaction. The
// column at orders them.
func WitnessVectorWrites(t testing.TB, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create table vector_writes (at bigint generated always as identity, kind text not null, id text not null,
			embedded boolean not null, transaction xid8 not null default pg_current_xact_id());
		create function witness_vector_write() returns trigger language plpgsql as $$
		begin
		  insert into public.vector_writes (kind, id, embedded) values (new.kind, new.id, new.embedding is not null);
		  return null;
		end $$;
		create trigger witness_vector_write after insert or update on embeddings
		for each row execute function witness_vector_write()`); err != nil {
		t.Fatalf("witness the writes of embeddings: %v", err)
	}
}

package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorOwnerMetadataDoesNotOverwriteConcurrentEmbedding(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "metadata only", true: "overwrite control"}[control], func(t *testing.T) {
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			const id = "11111111-1111-4111-8111-111111111111"
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, id)
			exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				values ('document_block', $1, 'test', 'hash', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'first', now())`, id+"#b1")
			if control {
				// This deliberately unsafe pair updates a vector in place and lets the owner
				// write an embedding read from its old statement snapshot over that update.
				exec(`create or replace function public.meaning_vectors_sync(p_kind text, p_id text) returns void
				language plpgsql as $$
				begin
				  insert into public.meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
				  select a.project_key, e.kind, e.id, a.id::text, a.created_by->>'kind', e.model, e.embedding::public.halfvec(1536)
				    from public.embeddings e join public.artifacts a on a.id::text = split_part(e.id, '#', 1)
				   where e.kind = p_kind and e.id = p_id
				  on conflict (project_key, kind, id) do update set model = excluded.model, embedding = excluded.embedding;
				end $$`)
				exec(`create or replace function public.meaning_vectors_sync_owner(p_kind text, p_owner text) returns void
				language plpgsql as $$
				begin
				  update public.meaning_vectors v
				     set author_kind = a.created_by->>'kind', model = e.model, embedding = e.embedding::public.halfvec(1536)
				    from public.embeddings e, public.artifacts a
				   where v.kind = p_kind and v.owner_id = p_owner and e.kind = v.kind and e.id = v.id
				     and a.id::text = p_owner;
				end $$`)
			}
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			owner, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Rollback(context.Background())
			var writerPID, ownerPID int
			if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
				t.Fatal(err)
			}
			if err := owner.QueryRow(ctx, `select pg_backend_pid()`).Scan(&ownerPID); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Exec(ctx, `update embeddings set model='second',
				embedding=('[' || array_to_string(array_fill(0.02::real, array[1536]), ',') || ']')::vector
				where kind='document_block' and id=$1`, id+"#b1"); err != nil {
				t.Fatal(err)
			}
			ownerDone := make(chan error, 1)
			go func() {
				_, err := owner.Exec(ctx, `update artifacts set created_by='{"kind":"agent","id":"bob"}' where id=$1::uuid`, id)
				ownerDone <- err
			}()
			testwait.Until(t, "owner update to wait for the embedding writer", func() (bool, bool) {
				select {
				case err := <-ownerDone:
					t.Fatalf("owner update returned before waiting for writer: %v", err)
				default:
				}
				var blocked bool
				if err := db.Pool.QueryRow(ctx, `select $2::int = any(pg_blocking_pids($1::int))`, ownerPID, writerPID).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				return blocked, blocked
			})
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "owner update to finish", ownerDone); err != nil {
				t.Fatal(err)
			}
			if err := owner.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var model, author string
			var newVector bool
			if err := db.Pool.QueryRow(ctx, `select model, author_kind,
				embedding = ('[' || array_to_string(array_fill(0.02::real, array[1536]), ',') || ']')::halfvec(1536)
				from meaning_vectors where kind='document_block' and owner_id=$1`, id).Scan(&model, &author, &newVector); err != nil {
				t.Fatal(err)
			}
			wantModel, wantNewVector := "second", true
			if control {
				wantModel, wantNewVector = "first", false
			}
			if model != wantModel || newVector != wantNewVector || author != "agent" {
				t.Fatalf("control=%t: model=%q new vector=%t author=%q; want model=%q new vector=%t author=agent", control, model, newVector, author, wantModel, wantNewVector)
			}
		})
	}
}

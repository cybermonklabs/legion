package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMeaningVectorOwnerMetadataDoesNotOverwriteConcurrentEmbedding(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "queue only", true: "overwrite control"}[control], func(t *testing.T) {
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
				exec(`create or replace function public.meaning_vectors_sync(p_kind text, p_id text, p_label text) returns void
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
				exec(`drop trigger meaning_vectors_artifact_changed on artifacts;
					create trigger meaning_vectors_artifact_changed after update of created_by on artifacts
					for each row execute function meaning_vectors_owner_changed()`)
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
			ownerReceived := false
			defer func() {
				if !ownerReceived {
					_ = writer.Rollback(context.Background())
					<-ownerDone
				}
			}()
			if control {
				testwait.Until(t, "unsafe owner update to wait for the embedding writer", func() (bool, bool) {
					select {
					case err := <-ownerDone:
						ownerReceived = true
						t.Fatalf("unsafe owner update returned before waiting for writer: %v", err)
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
				ownerErr := testwait.Receive(t, "unsafe owner update", ownerDone)
				ownerReceived = true
				if ownerErr != nil {
					t.Fatal(ownerErr)
				}
				if err := owner.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				ownerErr := testwait.Until(t, "owner update to finish without waiting for the embedding writer", func() (error, bool) {
					select {
					case err := <-ownerDone:
						ownerReceived = true
						return err, true
					default:
					}
					var blocked bool
					if err := db.Pool.QueryRow(ctx, `select $2::int = any(pg_blocking_pids($1::int))`, ownerPID, writerPID).Scan(&blocked); err != nil {
						t.Fatal(err)
					}
					if blocked {
						t.Fatal("owner update waited on an embedding writer")
					}
					return nil, false
				})
				if ownerErr != nil {
					t.Fatal(ownerErr)
				}
				if err := owner.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := writer.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
					t.Fatal(err)
				}
			}
			var model, author string
			var newVector bool
			if err := db.Pool.QueryRow(ctx, `select model, author_kind,
				embedding = ('[' || array_to_string(array_fill(0.02::real, array[1536]), ',') || ']')::halfvec(1536)
				from meaning_vectors where kind='document_block' and owner_id=$1`, id).Scan(&model, &author, &newVector); err != nil {
				t.Fatal(err)
			}
			wantModel, wantNewVector, wantAuthor := "second", true, "user"
			if control {
				wantModel, wantNewVector, wantAuthor = "first", false, "agent"
			}
			if model != wantModel || newVector != wantNewVector || author != wantAuthor {
				t.Fatalf("control=%t: model=%q new vector=%t author=%q; want model=%q new vector=%t author=%q", control, model, newVector, author, wantModel, wantNewVector, wantAuthor)
			}
		})
	}
}

// TestAKeyMoveWaitsForTheEmbeddingWriterAndThenMovesItsWindowsKey repeats the repair until its queue is empty. One pass can
// leave the entry for a later one: a claim takes no entry seen after the start of the oldest open transaction, and
// PostgreSQL lets an idle connection catch up in one that shows the start of its last statement.
func TestAKeyMoveWaitsForTheEmbeddingWriterAndThenMovesItsWindowsKey(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	const id = "11111111-1111-4111-8111-111111111111"
	changeRow(t, db, `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@d.example')`)
	changeRow(t, db, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, id)
	changeRow(t, db, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('document_block', $1, 'test', 'hash', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'first', now())`, id+"#b1")

	writer, writerPID := beginRowSecurityTransaction(t, ctx, db, pgx.TxOptions{})
	if _, err := writer.Exec(ctx, `update embeddings set model = 'second',
		embedding = ('[' || array_to_string(array_fill(0.02::real, array[1536]), ',') || ']')::vector
		where kind = 'document_block' and id = $1`, id+"#b1"); err != nil {
		t.Fatal(err)
	}
	mover, moverPID := beginRowSecurityTransaction(t, ctx, db, pgx.TxOptions{})
	moved := startRowSecurityStatement(t, ctx, mover, `update artifacts set project_key = 'MVTO', created_by = '{"kind":"agent","id":"bob"}' where id = $1::uuid`, id)
	if err, early := awaitBlockedBy(t, db, writerPID, moverPID, moved); early {
		t.Fatalf("the key move did not wait for the embedding writer: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the key move after the embedding writer commits", moved); err != nil {
		t.Fatal(err)
	}
	if err := mover.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if queued := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where kind = 'document_block' and owner_id = $1`, id); queued != 1 {
		t.Fatalf("the key move queued %d repairs of its document, want 1", queued)
	}
	finishRepairs(t, ctx, db)

	var held, label string
	if err := db.Pool.QueryRow(ctx, `select subject_project, project_key from embeddings where kind = 'document_block' and id = $1`, id+"#b1").Scan(&held, &label); err != nil {
		t.Fatal(err)
	}
	if held != "MVTO" || label != "LABL" {
		t.Errorf("the window's key names the project %q and its label %q, want MVTO and LABL: no move writes the label", held, label)
	}
	var copies string
	if err := db.Pool.QueryRow(ctx, `select coalesce(string_agg(concat_ws(' ', project_key, model, author_kind,
			case when embedding = ('[' || array_to_string(array_fill(0.02::real, array[1536]), ',') || ']')::halfvec(1536) then 'new' else 'other' end, 'vector'), ', ' order by project_key), 'none')
		from meaning_vectors where kind = 'document_block' and owner_id = $1`, id).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	if want := "MVTO second agent new vector"; copies != want {
		t.Errorf("the vector copies under the moved document are %q, want %q", copies, want)
	}
}

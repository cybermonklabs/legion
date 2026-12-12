package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorOwnerMetadataDoesNotOverwriteConcurrentEmbedding(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "metadata only", true: "overwrite control"}[control], func(t *testing.T) {
			db := openLabelTestStore(t)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			const id = "11111111-1111-4111-8111-111111111111"
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, id)
			exec(`insert into document_search (artifact_id, number, created_at, search) values ($1::uuid, 1, clock_timestamp(), ''::tsvector)`, id)
			exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				values ('document_block', $1, 'test', 'hash', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'first', now())`, id+"#b1")
			if control {
				var definition string
				if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_sync_owner(text,text)'::regprocedure)`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				const marker = "     set project_key = v_metadata.project_key, author_kind = v_metadata.author_kind, written_at = v_metadata.written_at"
				if strings.Count(definition, marker) != 1 {
					t.Fatal("control cannot locate metadata update")
				}
				definition = strings.Replace(definition, marker, "     set model = (select e.model from public.embeddings e where e.kind=v.kind and e.id=v.id), project_key = v_metadata.project_key, author_kind = v_metadata.author_kind, written_at = v_metadata.written_at", 1)
				exec(definition)
				if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_sync(text,text)'::regprocedure)`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				const deleteOld = "  delete from public.meaning_vectors v using public.embeddings e\n   where v.project_key = v_project and v.kind = p_kind and v.id = p_id\n     and e.kind = p_kind and e.id = p_id\n     and (v.model, v.embedding) is distinct from (e.model, e.embedding::public.halfvec(1536));\n"
				const missingOnly = "     and not exists (select 1 from public.meaning_vectors v where v.project_key = o.project_key and v.kind = e.kind and v.id = e.id)\n"
				const noConflict = "  on conflict (project_key, kind, id) do nothing;"
				if strings.Count(definition, deleteOld) != 1 || strings.Count(definition, missingOnly) != 1 || strings.Count(definition, noConflict) != 1 {
					t.Fatal("control cannot locate vector replacement statements")
				}
				definition = strings.Replace(definition, deleteOld, "", 1)
				definition = strings.Replace(definition, missingOnly, "", 1)
				definition = strings.Replace(definition, noConflict, "  on conflict (project_key, kind, id) do update set model = excluded.model, embedding = excluded.embedding;", 1)
				exec(definition)
			}
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			doc, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer doc.Rollback(context.Background())
			var writerPID, docPID int
			if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
				t.Fatal(err)
			}
			if err := doc.QueryRow(ctx, `select pg_backend_pid()`).Scan(&docPID); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Exec(ctx, `update embeddings set model='second' where kind='document_block' and id=$1`, id+"#b1"); err != nil {
				t.Fatal(err)
			}
			docDone := make(chan error, 1)
			go func() {
				_, err := doc.Exec(ctx, `update document_search set created_at=clock_timestamp() where artifact_id=$1::uuid`, id)
				docDone <- err
			}()
			testwait.Eventually(t, "document update to wait for the embedding writer", func() bool {
				var blocked bool
				return db.Pool.QueryRow(ctx, `select $2::int = any(pg_blocking_pids($1::int))`, docPID, writerPID).Scan(&blocked) == nil && blocked
			})
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-docDone; err != nil {
				t.Fatal(err)
			}
			if err := doc.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var model string
			if err := db.Pool.QueryRow(ctx, `select model from meaning_vectors where kind='document_block' and owner_id=$1`, id).Scan(&model); err != nil {
				t.Fatal(err)
			}
			want := "second"
			if control {
				want = "first"
			}
			if model != want {
				t.Fatalf("control=%t: model=%q, want %q", control, model, want)
			}
			if !control {
				if _, err := db.ReconcileRecentMeaningVectorMetadata(ctx); err != nil {
					t.Fatal(err)
				}
				var matches bool
				if err := db.Pool.QueryRow(ctx, `select v.written_at=ds.created_at from meaning_vectors v
					join document_search ds on ds.artifact_id::text=v.owner_id
					where v.kind='document_block' and v.owner_id=$1`, id).Scan(&matches); err != nil || !matches {
					t.Fatalf("reconciled timestamp matches=%t error=%v", matches, err)
				}
			}
		})
	}
}

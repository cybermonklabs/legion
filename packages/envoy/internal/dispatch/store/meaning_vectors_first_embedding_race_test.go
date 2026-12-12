package store

import (
	"context"
	"testing"
)

// The minute pass repairs a vector copied while its owner's timestamp was uncommitted.
func TestMeaningVectorFirstEmbeddingFollowsConcurrentOwner(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "overlap", true: "owner commits first"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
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
			owner, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Rollback(ctx)
			if _, err := owner.Exec(ctx, `update document_search set created_at=clock_timestamp() where artifact_id=$1::uuid`, id); err != nil {
				t.Fatal(err)
			}
			if control {
				if err := owner.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('document_block',$1,'test','hash','hash',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'test',now())`, id+"#b1")
			if !control {
				if err := owner.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			var matches bool
			if err := db.Pool.QueryRow(ctx, `select v.written_at=ds.created_at from meaning_vectors v join document_search ds on ds.artifact_id::text=v.owner_id where v.kind='document_block' and v.owner_id=$1`, id).Scan(&matches); err != nil {
				t.Fatal(err)
			}
			if control {
				if !matches {
					t.Fatal("control: owner committed first but its timestamp was not copied")
				}
				return
			}
			if matches {
				t.Fatal("control: without reconciliation the race did not leave a stale timestamp")
			}
			updated, err := db.ReconcileRecentMeaningVectorMetadata(ctx)
			if err != nil || updated != 1 {
				t.Fatalf("reconciliation updated %d rows: %v", updated, err)
			}
			if err := db.Pool.QueryRow(ctx, `select v.written_at=ds.created_at from meaning_vectors v join document_search ds on ds.artifact_id::text=v.owner_id where v.kind='document_block' and v.owner_id=$1`, id).Scan(&matches); err != nil || !matches {
				t.Fatalf("after reconciliation timestamp matches=%t error=%v", matches, err)
			}
		})
	}
}

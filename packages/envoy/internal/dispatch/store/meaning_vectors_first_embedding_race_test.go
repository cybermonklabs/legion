package store

import (
	"context"
	"testing"
)

// Event appends change issues.updated_at but must not touch the stored vector or its graph.
func TestMeaningVectorIgnoresIssueUpdatedAt(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "production", true: "volatile metadata control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('issue','LABL-1','test','hash','hash',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'test',now())`); err != nil {
				t.Fatal(err)
			}
			if control {
				if _, err := db.Pool.Exec(ctx, `create function public.test_volatile_vector_metadata() returns trigger language plpgsql as $$
					begin update meaning_vectors set author_kind=author_kind where kind='issue' and id=new.key; return new; end $$;
					create trigger test_volatile_vector_metadata after update of updated_at on issues for each row execute function public.test_volatile_vector_metadata()`); err != nil {
					t.Fatal(err)
				}
			}
			var before, after string
			if err := db.Pool.QueryRow(ctx, `select ctid::text from meaning_vectors where project_key='LABL' and kind='issue' and id='LABL-1'`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `update issues set updated_at=clock_timestamp() where key='LABL-1'`); err != nil {
				t.Fatal(err)
			}
			if err := db.Pool.QueryRow(ctx, `select ctid::text from meaning_vectors where project_key='LABL' and kind='issue' and id='LABL-1'`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if (before != after) != control {
				t.Fatalf("control=%t: vector tuple changed from %s to %s", control, before, after)
			}
			var events int
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_deletions where project_key='LABL'`).Scan(&events); err != nil {
				t.Fatal(err)
			}
			if (events != 0) != control {
				t.Fatalf("control=%t: update recorded %d deletion events", control, events)
			}
		})
	}
}

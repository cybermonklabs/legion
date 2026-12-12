package store

import (
	"context"
	"strings"
	"testing"
)

func TestMeaningVectorStalenessDoesNotRewriteGraphRow(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "source hash only", true: "vector update control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			exec := func(sql string) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('issue','LABL-1','first','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'test',now())`)
			if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
				t.Fatal(err)
			}
			readTID := func() string {
				t.Helper()
				var tid string
				if err := db.Pool.QueryRow(ctx, `select ctid::text from meaning_vectors where project_key='LABL' and kind='issue' and id='LABL-1'`).Scan(&tid); err != nil {
					t.Fatal(err)
				}
				return tid
			}
			countCurrent := func() int {
				t.Helper()
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, `set local enable_seqscan=off`); err != nil {
					t.Fatal(err)
				}
				const candidates = `select kind,id from meaning_vectors where project_key='LABL'
					order by subvector(embedding,1,1024)::halfvec(1024) <=>
					 ('[' || array_to_string(array_fill(0.01::real,array[1024]),',') || ']')::halfvec(1024) limit 10`
				plan, err := tx.Query(ctx, `explain `+candidates)
				if err != nil {
					t.Fatal(err)
				}
				var usesIndex bool
				for plan.Next() {
					var line string
					if err := plan.Scan(&line); err != nil {
						t.Fatal(err)
					}
					usesIndex = usesIndex || strings.Contains(line, "meaning_vectors_p_labl_hnsw")
				}
				if err := plan.Err(); err != nil {
					t.Fatal(err)
				}
				plan.Close()
				if !usesIndex {
					t.Fatal("control: candidate query did not use the partition HNSW")
				}
				var n int
				if err := tx.QueryRow(ctx, `with candidates as materialized (`+candidates+`)
					select count(*) from candidates c join embeddings e using(kind,id) where e.embedded_hash=e.content_hash`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			before := readTID()
			if n := countCurrent(); n != 1 {
				t.Fatalf("fresh candidate count=%d, want 1", n)
			}
			exec(`update embeddings set text_snapshot='second',content_hash='v2' where kind='issue' and id='LABL-1'`)
			if control {
				exec(`update meaning_vectors set author_kind='session' where project_key='LABL' and kind='issue' and id='LABL-1'`)
			}
			after := readTID()
			if (before != after) != control {
				t.Fatalf("control=%t: vector tuple changed from %s to %s", control, before, after)
			}
			if n := countCurrent(); n != 0 {
				t.Fatalf("stale candidate count=%d, want 0 after source hash check", n)
			}
			var events int
			wantEvents := 0
			if control {
				wantEvents = 1
			}
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_deletions where project_key='LABL'`).Scan(&events); err != nil || events != wantEvents {
				t.Fatalf("control=%t: hash-only update and metadata control generated %d deletion events: %v; want %d", control, events, err, wantEvents)
			}
			exec(`update embeddings set embedding=('[' || array_to_string(array_fill(0.02::real,array[1536]),',') || ']')::vector,
				embedded_hash=content_hash, embedded_at=clock_timestamp() where kind='issue' and id='LABL-1'`)
			if n := countCurrent(); n != 1 {
				t.Fatalf("re-embedded candidate count=%d, want 1", n)
			}
			if readTID() == after {
				t.Fatal("re-embed did not replace the stored vector row")
			}
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_deletions where project_key='LABL'`).Scan(&events); err != nil || events != wantEvents+1 {
				t.Fatalf("re-embed generated %d deletion events: %v; want %d", events, err, wantEvents+1)
			}
		})
	}
}

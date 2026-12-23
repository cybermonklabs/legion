package store

import (
	"context"
	"errors"
	"testing"
)

// If this test fails because it is brittle, delete it.
func TestMeaningVectorFillAdvancesOneKindAtATime(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	for _, sql := range []string{
		`insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
		 values ('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'test',now())`,
		`truncate meaning_vectors`,
		`update meaning_vectors_fill set kind='comment_block', id='zzzz', done=false, paused=false, requires_backup=false`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	batch, err := db.FillMeaningVectorsBatch(ctx)
	if err != nil || batch.Written != 0 || batch.Done {
		t.Fatalf("empty comment phase: batch=%+v error=%v", batch, err)
	}
	var kind, id string
	if err := db.Pool.QueryRow(ctx, `select kind,id from meaning_vectors_fill`).Scan(&kind, &id); err != nil || kind != "document_block" || id != "" {
		t.Fatalf("next phase: kind=%q id=%q error=%v; want document_block and empty cursor", kind, id, err)
	}
	for range 10 {
		batch, err = db.FillMeaningVectorsBatch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if batch.Done {
			break
		}
	}
	var n int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind='issue' and id='LABL-1'`).Scan(&n); err != nil || !batch.Done || n != 1 {
		t.Fatalf("control after later phases: done=%t rows=%d error=%v", batch.Done, n, err)
	}
}

func TestMeaningVectorFillReportsPausedAndMissingProgress(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = false, paused = true`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FillMeaningVectorsBatch(ctx); !errors.Is(err, ErrMeaningVectorsFillPaused) {
		t.Fatalf("paused batch: %v, want retry sentinel", err)
	}
	if done, err := db.MeaningVectorsFillDone(ctx); err != nil || done {
		t.Fatalf("paused progress: done=%t, error=%v", done, err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from meaning_vectors_fill`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FillMeaningVectorsBatch(ctx); !errors.Is(err, ErrMeaningVectorsFillProgressGone) {
		t.Fatalf("batch with no progress: %v, want missing-progress sentinel", err)
	}
	if _, err := db.MeaningVectorsFillDone(ctx); !errors.Is(err, ErrMeaningVectorsFillProgressGone) {
		t.Fatalf("done read with no progress: %v, want missing-progress sentinel", err)
	}
}

package store

import (
	"context"
	"testing"
	"time"
)

func TestMeaningVectorMetadataReconcileIsBoundedAndSkipsLocked(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	for _, sql := range []string{
		`insert into issues (key,project_key,number,title,created_by,rank)
		 select 'LABL-' || n, 'LABL', n, 'Issue', '{"kind":"user","id":"alice"}'::jsonb, lpad(n::text,8,'0')
		 from generate_series(2,202) n`,
		`insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,written_at,model,embedding)
		 select 'LABL','issue',key,key,'session',updated_at,'test',
		        ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536)
		 from issues where project_key='LABL' and number between 2 and 202`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var stale int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where author_kind='session'`).Scan(&stale); err != nil || stale != 201 {
		t.Fatalf("control before repair: stale=%d error=%v", stale, err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,written_at,copied_at,model,embedding)
		select 'LABL','issue',key,key,'session',updated_at,statement_timestamp()-interval '6 minutes','test',
		       ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536)
		  from issues where key='LABL-1'`); err != nil {
		t.Fatal(err)
	}
	locked, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback(ctx)
	if _, err := locked.Exec(ctx, `select 1 from meaning_vectors where project_key='LABL' and kind='issue' and id='LABL-2' for update`); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	n, err := db.ReconcileRecentMeaningVectorMetadata(bounded)
	if err != nil || n != 200 {
		t.Fatalf("locked first pass repaired %d rows: %v; want 200", n, err)
	}
	if err := locked.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	n, err = db.ReconcileRecentMeaningVectorMetadata(ctx)
	if err != nil || n != 1 {
		t.Fatalf("control after unlock repaired %d rows: %v; want 1", n, err)
	}
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where author_kind='session'`).Scan(&stale); err != nil || stale != 1 {
		t.Fatalf("after repair stale=%d error=%v; want only the six-minute-old row", stale, err)
	}
}

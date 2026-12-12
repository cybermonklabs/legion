package store

import (
	"context"
	"testing"
)

func TestMeaningVectorTruncateClearsDeletionCounts(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	insert := `insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
		values ('LABL','issue','LABL-1','LABL-1','user','test',
		 ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536))`
	count := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_deletions`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	exec(insert)
	exec(`delete from meaning_vectors where project_key='LABL' and id='LABL-1'`)
	if n := count(); n != 1 {
		t.Fatalf("control before truncate: count=%d, want 1", n)
	}
	exec(`truncate meaning_vectors`)
	if n := count(); n != 0 {
		t.Fatalf("truncate left %d deletion events", n)
	}
	exec(`alter table meaning_vectors disable trigger meaning_vectors_reset_counts`)
	exec(insert)
	exec(`delete from meaning_vectors where project_key='LABL' and id='LABL-1'`)
	exec(`truncate meaning_vectors`)
	if n := count(); n != 1 {
		t.Fatalf("disabled reset control count=%d, want 1", n)
	}
}

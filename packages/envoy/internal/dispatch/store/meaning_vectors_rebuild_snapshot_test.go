package store

import (
	"context"
	"testing"
)

func TestMeaningVectorRebuildKeepsPreCutoffUncommittedDelete(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
		select 'LABL','issue','LABL-' || n,'LABL-' || n,'user','test',
		       ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536)
		from generate_series(1,3) n`); err != nil {
		t.Fatal(err)
	}
	older, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer older.Rollback(ctx)
	if _, err := older.Exec(ctx, `delete from meaning_vectors where project_key='LABL' and id='LABL-1'`); err != nil {
		t.Fatal(err)
	}
	var earlierID int64
	if err := older.QueryRow(ctx, `select id from meaning_vectors_deletions where project_key='LABL'`).Scan(&earlierID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from meaning_vectors where project_key='LABL' and id in ('LABL-2','LABL-3')`); err != nil {
		t.Fatal(err)
	}
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	before, err := meaningVectorDeletions(ctx, conn.Conn(), "LABL")
	if err != nil || before.count != 2 || earlierID > before.cutoff {
		t.Fatalf("control snapshot=%+v earlier_id=%d error=%v", before, earlierID, err)
	}
	if err := older.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := completeMeaningVectorBuild(ctx, conn.Conn(), "LABL", before, true); err != nil {
		t.Fatal(err)
	}
	var recordedCutoff, pastCutoff, total int64
	if err := conn.QueryRow(ctx, `select m.rebuild_cutoff, count(d.id) filter (where d.id>m.rebuild_cutoff), count(d.id)
		from meaning_vectors_index_maintenance m left join meaning_vectors_deletions d on d.project_key=m.project_key
		where m.project_key='LABL' group by m.rebuild_cutoff`).Scan(&recordedCutoff, &pastCutoff, &total); err != nil ||
		recordedCutoff != before.cutoff || pastCutoff != 0 || total != 1 {
		t.Fatalf("recorded cutoff=%d past=%d total=%d error=%v; want %d,0,1", recordedCutoff, pastCutoff, total, err, before.cutoff)
	}
	var remaining int
	var id int64
	if err := conn.QueryRow(ctx, `select count(*),min(id) from meaning_vectors_deletions where project_key='LABL'`).Scan(&remaining, &id); err != nil || remaining != 1 || id != earlierID {
		t.Fatalf("after snapshot cleanup: count=%d id=%d want one event %d; error=%v", remaining, id, earlierID, err)
	}
	if _, err := conn.Exec(ctx, `delete from meaning_vectors_deletions where project_key='LABL' and id<=$1`, before.cutoff); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `select count(*) from meaning_vectors_deletions where project_key='LABL'`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("control: cutoff-only cleanup did not lose the event: count=%d error=%v", remaining, err)
	}
}

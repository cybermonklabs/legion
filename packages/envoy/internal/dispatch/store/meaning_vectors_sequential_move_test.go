package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

func TestMeaningVectorReembedMovesExistingVectorToNamedPartition(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	keylesstest.DropConstraints(t, db.Pool)
	ctx := context.Background()
	execFixture(t, ctx, db, "create destination", `insert into projects(key,name,default_assignee) values ('MVTO','Destination','alice@example.test')`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "seed first vector", `insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
		values('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now())`)
	execFixture(t, ctx, db, "move owner", `update issues set project_key='MVTO' where key='LABL-1'`)
	execFixture(t, ctx, db, "re-embed after move", `update embeddings set model='second',embedded_hash=content_hash,
		embedding=('[' || array_to_string(array_fill(0.02::real,array[1536]),',') || ']')::vector where kind='issue' and id='LABL-1'`)
	assertCurrent := func(stage string) {
		t.Helper()
		var count int
		var matches bool
		if err := db.Pool.QueryRow(ctx, `select count(*),coalesce(bool_and(v.project_key='MVTO' and v.model=e.model and v.embedding=e.embedding::halfvec(1536)),false)
			from meaning_vectors v join embeddings e on e.kind=v.kind and e.id=v.id where v.kind='issue' and v.id='LABL-1'`).Scan(&count, &matches); err != nil {
			t.Fatal(err)
		}
		if count != 1 || !matches {
			t.Errorf("%s: rows=%d match destination source=%t; want one matching row", stage, count, matches)
		}
	}
	assertCurrent("before repair")
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
		t.Fatal(err)
	}
	assertCurrent("after repair")
}

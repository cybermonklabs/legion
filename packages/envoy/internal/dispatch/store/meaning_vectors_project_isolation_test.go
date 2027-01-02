package store

import (
	"context"
	"strings"
	"testing"
)

// TestMeaningVectorIndexPrunesOtherProjects: a nearest-first read of one project's issues walks that
// project's issue graph and touches no other project's partition, though another project holds the
// nearest issue. The control, the same read with no project, finds that one.
func TestMeaningVectorIndexPrunesOtherProjects(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into projects (key,name,default_assignee) values ('OTHR','Other','alice@example.test')`)
	exec(`insert into issues (key,project_key,number,title,created_by,rank) values ('OTHR-1','OTHR',1,'Other','{"kind":"user","id":"alice"}','A')`)
	exec(`insert into embeddings_given (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
		values ('issue','LABL-1','test','v1','v1', ('[0,1,' || array_to_string(array_fill(0::real,array[1534]),',') || ']')::vector,'test',now())`)
	exec(`insert into embeddings_given (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
		values ('issue','OTHR-1','test','v1','v1', ('[1,0,' || array_to_string(array_fill(0::real,array[1534]),',') || ']')::vector,'test',now())`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local enable_seqscan=off; set local enable_sort=off`); err != nil {
		t.Fatal(err)
	}
	const order = ` order by embedding_prefix <=>
		('[1,0,' || array_to_string(array_fill(0::real,array[1022]),',') || ']')::halfvec(1024) limit 1`
	const scoped = `select id from meaning_vectors where project_key='LABL' and kind='issue'`
	var id string
	if err := tx.QueryRow(ctx, scoped+order).Scan(&id); err != nil || id != "LABL-1" {
		t.Fatalf("scoped result=%q error=%v", id, err)
	}
	plan, err := tx.Query(ctx, `explain `+scoped+order)
	if err != nil {
		t.Fatal(err)
	}
	var sawLABL, sawOther bool
	for plan.Next() {
		var line string
		if err := plan.Scan(&line); err != nil {
			t.Fatal(err)
		}
		sawLABL = sawLABL || strings.Contains(line, MeaningGraphName("meaning_vectors_p_labl", "issue"))
		sawOther = sawOther || strings.Contains(line, "meaning_vectors_p_othr")
	}
	if err := plan.Err(); err != nil {
		t.Fatal(err)
	}
	plan.Close()
	if !sawLABL || sawOther {
		t.Fatalf("scoped plan: LABL index=%t other partition=%t", sawLABL, sawOther)
	}
	if err := tx.QueryRow(ctx, `select id from meaning_vectors where kind='issue'`+order).Scan(&id); err != nil || id != "OTHR-1" {
		t.Fatalf("unscoped control=%q error=%v; want closer OTHR-1", id, err)
	}
}

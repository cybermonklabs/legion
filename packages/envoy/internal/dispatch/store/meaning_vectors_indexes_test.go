package store

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// An index before the fill completes makes the fill pay HNSW maintenance row by row.
func TestMeaningVectorIndexesWaitForFillAndRepairLeftovers(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	builder, ok := any(db).(interface {
		BuildMeaningVectorIndexes(context.Context) ([]string, error)
	})
	if !ok {
		t.Fatal("meaning vector index builder is missing")
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
	      values ('issue', 'LABL-1', 'test', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank)
	      values ('LABL-2', 'LABL', 2, 'Another', '{"kind":"user","id":"alice"}', '00000002')`)
	exec(`update embeddings set embedding = ('[' || array_to_string(array_fill(0.02::real, array[1536]), ',') || ']')::vector,
	      model = 'test', embedded_at = now() where kind = 'issue' and id = 'LABL-2'`)
	exec(`insert into projects (key,name,default_assignee) values ('SMAL','Smaller','alice@example.test')`)
	exec(`insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,written_at,model,embedding)
		values ('ZUNK','issue','ZUNK-1','ZUNK-1','user',now(),'test',
		('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536))`)
	exec(`update meaning_vectors_fill set done = false, paused = true, requires_backup = true`)
	if built, err := builder.BuildMeaningVectorIndexes(ctx); err != nil || len(built) != 0 {
		t.Fatalf("before fill: built %v, error %v", built, err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("index before fill = %t (%v), want absent", exists, err)
	}
	status, err := db.MeaningVectorIndexStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	missing := slices.IndexFunc(status, func(s MeaningVectorPartitionStatus) bool { return s.ProjectKey == "LABL" && !s.Ready })
	if missing < 0 {
		t.Fatalf("unbuilt LABL partition not reported: %+v", status)
	}
	exec(`update meaning_vectors_fill set backup_ref = 'test backup', paused = false, done = true`)
	if _, err := db.Pool.Exec(ctx, `create unique index concurrently meaning_vectors_p_labl_hnsw on meaning_vectors_p_labl (author_kind)`); err == nil {
		t.Fatal("control: duplicate user authors did not produce an invalid index")
	}
	built, err := builder.BuildMeaningVectorIndexes(ctx)
	if err != nil {
		t.Fatalf("build after fill and invalid leftover: %v", err)
	}
	if slices.Contains(built, "meaning_vectors_default_hnsw") ||
		slices.Index(built, "meaning_vectors_p_smal_hnsw") < 0 ||
		slices.Index(built, "meaning_vectors_p_labl_hnsw") < 0 ||
		slices.Index(built, "meaning_vectors_p_smal_hnsw") > slices.Index(built, "meaning_vectors_p_labl_hnsw") {
		t.Fatalf("default was built or smaller named partition was not first: %v", built)
	}
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_default_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("default HNSW exists=%t error=%v; want none", exists, err)
	}
	status, err = db.MeaningVectorIndexStatus(ctx)
	if err != nil || !slices.ContainsFunc(status, func(s MeaningVectorPartitionStatus) bool {
		return s.Partition == "meaning_vectors_default" && !s.Ready && s.DefaultRows != nil && *s.DefaultRows == 1
	}) {
		t.Fatalf("default partition row count was not reported: %+v, error %v", status, err)
	}
	var valid bool
	var definition string
	var predicate *string
	if err := db.Pool.QueryRow(ctx, `select i.indisvalid and i.indisready and i.indislive, pg_get_indexdef(i.indexrelid), pg_get_expr(i.indpred,i.indrelid)
		from pg_index i where i.indexrelid = 'meaning_vectors_p_labl_hnsw'::regclass`).Scan(&valid, &definition, &predicate); err != nil {
		t.Fatal(err)
	}
	if !valid {
		t.Fatalf("the replacement index is invalid: %s", definition)
	}
	if predicate != nil {
		t.Fatalf("project HNSW unexpectedly has a row predicate: %s", *predicate)
	}
	for _, want := range []string{"USING hnsw", "subvector(embedding, 1, 1024)", "halfvec_cosine_ops", "m='48'", "ef_construction='400'"} {
		if !strings.Contains(definition, want) {
			t.Errorf("index definition %q does not contain %q", definition, want)
		}
	}
	status, err = db.MeaningVectorIndexStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(status, func(s MeaningVectorPartitionStatus) bool { return s.ProjectKey == "LABL" && s.Ready }) {
		t.Fatalf("built LABL partition not reported ready: %+v", status)
	}
	exec(`insert into projects (key, name, default_assignee) values ('LATE', 'Later', 'alice@d.example')`)
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_late_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("new project's index before the next pass = %t (%v), want absent", exists, err)
	}
	status, err = db.MeaningVectorIndexStatus(ctx)
	if err != nil || !slices.ContainsFunc(status, func(s MeaningVectorPartitionStatus) bool { return s.ProjectKey == "LATE" && !s.Ready }) {
		t.Fatalf("new project's missing index status = %+v, error %v", status, err)
	}
	built, err = builder.BuildMeaningVectorIndexes(ctx)
	if err != nil || !slices.Contains(built, "meaning_vectors_p_late_hnsw") {
		t.Fatalf("new project's next pass built %v, error %v", built, err)
	}
	status, err = db.MeaningVectorIndexStatus(ctx)
	if err != nil || !slices.ContainsFunc(status, func(s MeaningVectorPartitionStatus) bool { return s.ProjectKey == "LATE" && s.Ready }) {
		t.Fatalf("new project's ready index status = %+v, error %v", status, err)
	}
}

func TestMeaningVectorIndexStatusRefusesNoPartitions(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	status, err := db.MeaningVectorIndexStatus(ctx)
	if err != nil || len(status) == 0 {
		t.Fatalf("control: expected partitions, got %+v, %v", status, err)
	}
	for _, sql := range []string{
		`alter table meaning_vectors detach partition meaning_vectors_p_labl`,
		`alter table meaning_vectors detach partition meaning_vectors_default`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if status, err := db.MeaningVectorIndexStatus(ctx); err == nil {
		t.Fatalf("missing partitions read as status %+v, want an error", status)
	}
	if built, err := db.BuildMeaningVectorIndexes(ctx); err == nil {
		t.Fatalf("builder reported success with no partitions: %v", built)
	}
}

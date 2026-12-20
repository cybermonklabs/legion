package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// An index before the fill completes makes the fill pay HNSW maintenance row by row.
func TestMeaningVectorIndexesWaitForFillAndRepairLeftovers(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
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
	exec(`insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
		values ('ZUNK','issue','ZUNK-1','ZUNK-1','user','test',
		('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536))`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	exec(`update meaning_vectors_fill set done = false, paused = true, requires_backup = true`)
	if built, err := db.BuildMeaningVectorIndexes(ctx); err != nil || len(built) != 0 {
		t.Fatalf("before fill: built %v, error %v", built, err)
	}
	var exists bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_labl_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("index before fill = %t (%v), want absent", exists, err)
	}
	exec(`update meaning_vectors_fill set done = true`)
	if built, err := db.BuildMeaningVectorIndexes(ctx); err != nil || len(built) != 0 {
		t.Fatalf("paused after fill: built %v, error %v", built, err)
	}
	var pausedIndex bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_smal') is not null, to_regclass('meaning_vectors_p_labl_hnsw') is not null`).Scan(&exists, &pausedIndex); err != nil || !exists || pausedIndex {
		t.Fatalf("paused pass: partition=%t index=%t error=%v", exists, pausedIndex, err)
	}
	exec(`update meaning_vectors_fill set backup_ref = 'test backup', paused = false, done = true`)
	if _, err := db.Pool.Exec(ctx, `create unique index concurrently meaning_vectors_p_labl_hnsw on meaning_vectors_p_labl (author_kind)`); err == nil {
		t.Fatal("control: duplicate user authors did not produce an invalid index")
	}
	built, err := db.BuildMeaningVectorIndexes(ctx)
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
	var defaultRows int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_default`).Scan(&defaultRows); err != nil || defaultRows != 1 {
		t.Fatalf("default partition rows=%d error=%v, want 1", defaultRows, err)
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
	for _, want := range []string{"USING hnsw", "(embedding_prefix halfvec_cosine_ops)", "m='48'", "ef_construction='400'"} {
		if !strings.Contains(definition, want) {
			t.Errorf("index definition %q does not contain %q", definition, want)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('LATE', 'Later', 'alice@d.example')`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `select to_regclass('meaning_vectors_p_late_hnsw') is not null`).Scan(&exists); err != nil || exists {
		t.Fatalf("new project's index before the next pass = %t (%v), want absent", exists, err)
	}
	built, err = db.BuildMeaningVectorIndexes(ctx)
	if err != nil || !slices.Contains(built, "meaning_vectors_p_late_hnsw") {
		t.Fatalf("new project's next pass built %v, error %v", built, err)
	}
}

// Each project's partition gets its owner seek index whatever the fill's state: from the attach on
// a new partition, and on one without it, or with an INVALID leftover of it, from the index pass,
// which builds it while the fill is paused, builds no graph then, and drops the leftover before it
// builds again. Until the partition has it, the meaning vectors are not settled.
func TestMeaningVectorIndexesBuildEachPartitionsOwnerSeekIndexBeforeTheFill(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	const seek = "meaning_vectors_p_labl" + meaningVectorOwnerSeekSuffix
	readable := func(name string) bool {
		t.Helper()
		var valid bool
		var definition string
		err := db.Pool.QueryRow(ctx, `select `+searchIndexReadable+`, pg_get_indexdef(i.indexrelid)
			from pg_index i where i.indexrelid = to_regclass($1)`, name).Scan(&valid, &definition)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		if valid && !strings.Contains(definition, "(kind, owner_id, id)") {
			t.Fatalf("%s is %s, want a btree of (kind, owner_id, id)", name, definition)
		}
		return valid
	}
	settled := func() bool {
		t.Helper()
		settled, err := db.MeaningVectorWorkSettled(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return settled
	}
	if !readable(seek) {
		t.Fatalf("the attach left %s without a readable owner seek index", "meaning_vectors_p_labl")
	}
	exec(`update meaning_vectors_fill set done = false, paused = true, requires_backup = true`)
	if !settled() {
		t.Fatal("a paused fill with every partition's seek index built is not settled")
	}
	exec(`drop index ` + seek)
	if settled() {
		t.Fatal("a partition without its seek index is settled")
	}
	built, err := db.BuildMeaningVectorIndexes(ctx)
	if err != nil || !slices.Equal(built, []string{seek}) {
		t.Fatalf("the pass with the fill paused built %v, error %v; want %s alone", built, err, seek)
	}
	if !readable(seek) || !settled() {
		t.Fatalf("after the pass %s readable=%t, settled=%t; want both", seek, readable(seek), settled())
	}
	exec(`insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LABL', 'issue', 'LABL-' || n, 'LABL-' || n, 'user', 'test',
		       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536)
		  from generate_series(7, 8) n`)
	exec(`drop index ` + seek)
	if _, err := db.Pool.Exec(ctx, `create unique index concurrently `+seek+` on meaning_vectors_p_labl (author_kind)`); err == nil {
		t.Fatal("control: duplicate user authors did not produce an invalid index")
	}
	if readable(seek) {
		t.Fatalf("control: the failed build left %s readable", seek)
	}
	built, err = db.BuildMeaningVectorIndexes(ctx)
	if err != nil || !slices.Equal(built, []string{seek}) {
		t.Fatalf("the pass over an INVALID leftover built %v, error %v; want %s alone", built, err, seek)
	}
	if !readable(seek) {
		t.Fatalf("the pass left %s not readable", seek)
	}
	exec(`insert into projects (key, name, default_assignee) values ('LATE', 'Later', 'alice@d.example')`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if !readable("meaning_vectors_p_late" + meaningVectorOwnerSeekSuffix) {
		t.Fatal("the attach of a new partition left it without a readable owner seek index")
	}
}

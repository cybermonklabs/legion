package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// indexedAsksPredicate is meaning_vectors_owner_changed's lookup of the asks an artifact owns,
// written so asks_artifact_id and asks_block_artifact_id can answer it (migration 20261215213326).
const indexedAsksPredicate = `(k.artifact_id = v_artifact or (k.artifact_id is null and k.block_artifact_id = v_artifact))`

// A removal of an artifact reads, of asks, only the rows of the asks that name it. 200 asks name
// another owner; the removed document is named by none. With sequential scans priced out, as
// they are on a table the size of production's, the removal fetches no row of asks. The control
// puts back the predicate of migration 20261212052520, `coalesce(k.artifact_id,
// k.block_artifact_id) = v_artifact`, which no index holds: the removal then reads every ask.
func TestArtifactRemovalReadsOnlyTheAsksThatNameIt(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "indexed predicate", true: "control with the coalesce predicate"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			const document = "11111111-1111-4111-8111-111111111111"
			for _, statement := range []string{
				`insert into artifacts (id, project_key, slug, name, kind, created_by)
				 values ('` + document + `', 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`,
				`insert into asks (issue_key, author, question)
				 select 'LABL-1', '{"kind":"user","id":"alice"}', 'Question ' || g from generate_series(1, 200) g`,
				`analyze asks`,
			} {
				if _, err := db.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if control {
				var definition string
				if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_owner_changed()'::regprocedure)`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				if strings.Count(definition, indexedAsksPredicate) != 1 {
					t.Fatalf("meaning_vectors_owner_changed does not hold the indexed predicate once:\n%s", definition)
				}
				legacy := strings.Replace(definition, indexedAsksPredicate, `coalesce(k.artifact_id, k.block_artifact_id) = v_artifact`, 1)
				if _, err := db.Pool.Exec(ctx, legacy); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			read := func() int64 {
				t.Helper()
				var n int64
				if err := tx.QueryRow(ctx, `select coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0)
					from pg_stat_xact_user_tables where relid = 'public.asks'::regclass`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
				t.Fatal(err)
			}
			before := read()
			if _, err := tx.Exec(ctx, `delete from artifacts where id = '`+document+`'`); err != nil {
				t.Fatal(err)
			}
			fetched := read() - before
			t.Logf("the removal read %d rows of asks", fetched)
			if !control && fetched != 0 {
				t.Fatalf("the removal of a document no ask names read %d rows of asks, want none", fetched)
			}
			if control && fetched < 200 {
				t.Fatalf("control: the removal read %d rows of asks, want every one of the 200", fetched)
			}
		})
	}
}

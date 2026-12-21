package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// indexedAsksPredicate is meaning_vectors_owner_changed's lookup of the asks an artifact owns,
// written so asks_artifact_id and asks_block_artifact_id can answer it (migration 20261215213326).
const indexedAsksPredicate = `(k.artifact_id = v_artifact or (k.artifact_id is null and k.block_artifact_id = v_artifact))`

// A move of an artifact to another project reads, of asks, only the rows of the asks that name it.
// A removal reads none since migration 20261221014948: meaning_vectors_owner_changed returns at once
// on a delete, whose own trigger deletes the owner's copies (meaning_vectors_owner_hidden). 200 asks
// name another owner; the moved document is named by none. With sequential scans priced out, as
// they are on a table the size of production's, and merge joins too, whose ordered read of asks
// would fetch rows the predicate then drops, the move fetches no row of asks under either plan of
// the trigger's lookup (explaintest.PlanCacheModes), each run in a savepoint of one transaction.
// The control puts back the predicate of migration 20261212052520,
// `coalesce(k.artifact_id, k.block_artifact_id) = v_artifact`, which no index holds: the move then
// reads every ask under both plans.
func TestArtifactMoveReadsOnlyTheAsksThatNameIt(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "indexed predicate", true: "control with the coalesce predicate"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			const document = "11111111-1111-4111-8111-111111111111"
			for _, statement := range []string{
				`insert into projects (key, name, default_assignee) values ('MVTO', 'Moved to', 'alice@d.example')`,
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
			exec := func(statement string) {
				t.Helper()
				if _, err := tx.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			read := func() int64 {
				t.Helper()
				var n int64
				if err := tx.QueryRow(ctx, `select coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0)
					from pg_stat_xact_user_tables where relid = 'public.asks'::regclass`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			exec(`set local enable_seqscan = off`)
			exec(`set local enable_mergejoin = off`)
			for _, mode := range explaintest.PlanCacheModes {
				exec(`savepoint move`)
				exec(`set local plan_cache_mode = ` + mode)
				before := read()
				exec(`update artifacts set project_key = 'MVTO' where id = '` + document + `'`)
				fetched := read() - before
				exec(`rollback to savepoint move`)
				t.Logf("under %s the move read %d rows of asks", mode, fetched)
				if !control && fetched != 0 {
					t.Errorf("under %s the move of a document no ask names read %d rows of asks, want none", mode, fetched)
				}
				if control && fetched < 200 {
					t.Errorf("control: under %s the move read %d rows of asks, want every one of the 200", mode, fetched)
				}
			}
		})
	}
}

package store

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const indexedAsksPredicate = `(k.artifact_id = v_artifact or (k.artifact_id is null and k.block_artifact_id = v_artifact))`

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
			exec(`set local enable_seqscan = off`)
			exec(`set local enable_mergejoin = off`)
			for _, mode := range explaintest.PlanCacheModes {
				move, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				exec(`set local plan_cache_mode = ` + mode)
				before := rowsReadOf(t, ctx, tx, "asks")
				exec(`update artifacts set project_key = 'MVTO' where id = '` + document + `'`)
				fetched := rowsReadOf(t, ctx, tx, "asks") - before
				if err := move.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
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

package api

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const copiedDeletionOther = "00000000-0000-4000-8000-000000000039"

func seedCopiedDeletionMarks(t *testing.T, database *store.Store) {
	t.Helper()
	seedCopiedTriggerSources(t, database)
	copiedProjectExec(t, database.Pool, `insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by)
		values ($1::uuid,'BETA-1','BETA','other-mark','Other mark','doc','{}')`, copiedDeletionOther)
	for _, id := range []string{copiedFixtureArtifact, copiedDeletionOther} {
		copiedProjectExec(t, database.Pool, deletedMarkStatement, id, `{"kind":"user","id":"owner@example.com"}`)
	}
	copiedProjectExec(t, database.Pool, clearedMarkStatement, copiedDeletionOther)
	copiedProjectExec(t, database.Pool, `update projects set visibility='private' where key='ACME'`)
}

func copiedDeletionIDs(t *testing.T, ctx context.Context, tx pgx.Tx, predicate string) []string {
	t.Helper()
	var ids []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(artifact_id::text order by artifact_id),'{}'::text[])
		from artifact_deletions where `+predicate).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

func testCopiedDeletionMarkVisibility(t *testing.T, database *store.Store, counter *ruleProjectCounter, held bool) {
	t.Helper()
	for _, viewer := range []model.Viewer{
		{Person: "owner@example.com", Open: true, AnyPrivate: true, Sees: []string{"ACME"}},
		{Person: "outsider@example.com", Open: true, AnyPrivate: true},
		{Person: "limited@example.com", Restricted: true, AnyPrivate: true, Sees: []string{"ACME"}},
		{},
	} {
		ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
			copiedProjectExec(t, tx, `set local role none`)
			want := copiedDeletionIDs(t, ctx, tx, `public.dispatch_artifact_visible(artifact_id)`)
			copiedProjectExec(t, tx, `set local role dispatch_app`)
			if counter != nil {
				counter.reset(t)
			}
			got := copiedDeletionIDs(t, ctx, tx, `true`)
			if !slices.Equal(got, want) {
				t.Fatalf("deletion marks for %+v = %v, want current-base rows %v", viewer, got, want)
			}
			if counter != nil && held {
				ruleProjectNoRowCalls(t, counter.counts(t))
			}
		})
	}
}

func testDeletionMarkCopies(t *testing.T) {
	database := storetest.Open(t)
	seedCopiedDeletionMarks(t, database)
	copyOf := func(id string) string {
		return copiedProjectValue(t, database.Pool, `select rule_project from artifact_deletions where artifact_id=$1::uuid`, id)
	}
	if copyOf(copiedFixtureArtifact) != "ACME" || copyOf(copiedDeletionOther) != "BETA" {
		t.Fatal("mark insertion or restore did not retain its document's project")
	}
	copiedProjectExec(t, database.Pool, `update artifacts set project_key='BETA' where id=$1::uuid`, copiedFixtureArtifact)
	if got := copyOf(copiedFixtureArtifact); got != "ACME" {
		t.Fatalf("a document's own project replaced its issue's project: %q", got)
	}
	copiedProjectExec(t, database.Pool, `update issues set project_key='BETA' where key='ACME-1'`)
	if got := copyOf(copiedFixtureArtifact); got != "BETA" {
		t.Fatalf("the issue source change left mark copy %q, want BETA", got)
	}

	holder := copiedProjectTx(t, database)
	defer holder.Rollback(t.Context())
	copiedProjectExec(t, holder, `select from artifacts where id=$1::uuid for update`, copiedFixtureArtifact)
	restoring := copiedProjectTx(t, database)
	defer restoring.Rollback(t.Context())
	copiedProjectExec(t, restoring, `set local lock_timeout='1s'`)
	copiedProjectExec(t, restoring, clearedMarkStatement, copiedFixtureArtifact)
	var retained bool
	if err := restoring.QueryRow(t.Context(), `select deleted_at is null and deleted_by is null and delete_count=1 and rule_project='BETA'
		from artifact_deletions where artifact_id=$1::uuid`, copiedFixtureArtifact).Scan(&retained); err != nil || !retained {
		t.Fatalf("restore changed the retained count/copy or reread its locked source: retained=%t error=%v", retained, err)
	}
	if err := restoring.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	copiedProjectExec(t, database.Pool, deletedMarkStatement, copiedFixtureArtifact, `{"kind":"user","id":"owner@example.com"}`)
	if got := copiedProjectValue(t, database.Pool, `select delete_count::text from artifact_deletions where artifact_id=$1::uuid`, copiedFixtureArtifact); got != "2" {
		t.Fatalf("a second delete retained count %q, want 2", got)
	}

	copiedProjectExec(t, database.Pool, `delete from artifact_deletions where artifact_id=$1::uuid`, copiedDeletionOther)
	copiedProjectExec(t, database.Pool, `update artifacts set issue_key=null,project_key='ACME' where id=$1::uuid`, copiedDeletionOther)
	copiedProjectExec(t, database.Pool, `update artifact_deletions set artifact_id=$1::uuid where artifact_id=$2::uuid`, copiedDeletionOther, copiedFixtureArtifact)
	if got := copyOf(copiedDeletionOther); got != "ACME" {
		t.Fatalf("a changed governing key left copy %q", got)
	}
	for _, wrong := range []struct {
		statement string
		state     string
	}{
		{`insert into artifact_deletions(artifact_id) values ('00000000-0000-4000-8000-000000000099')`, "23503"},
		{`update artifact_deletions set deleted_at=null where artifact_id='` + copiedDeletionOther + `'`, "23514"},
	} {
		_, err := database.Pool.Exec(t.Context(), wrong.statement)
		if got := copiedProjectSQLState(err); got != wrong.state {
			t.Fatalf("%s: SQLSTATE %q, want %s: %v", wrong.statement, got, wrong.state, err)
		}
	}
	copiedProjectExec(t, database.Pool, `delete from artifacts where id=$1::uuid`, copiedDeletionOther)
	if got := copiedProjectValue(t, database.Pool, `select count(*)::text from artifact_deletions where artifact_id=$1::uuid`, copiedDeletionOther); got != "0" {
		t.Fatalf("the governing document's cascade retained %s mark rows", got)
	}

	t.Run("an_insert_holds_only_key_share_on_its_document", func(t *testing.T) {
		locked := storetest.Open(t)
		seedCopiedTriggerSources(t, locked)
		inserting := copiedProjectTx(t, locked)
		defer inserting.Rollback(t.Context())
		copiedProjectExec(t, inserting, deletedMarkStatement, copiedFixtureArtifact, `{"kind":"user","id":"owner@example.com"}`)
		probe := copiedProjectTx(t, locked)
		defer probe.Rollback(t.Context())
		copiedProjectExec(t, probe, `select from artifacts where id=$1::uuid for no key update nowait`, copiedFixtureArtifact)
		_, err := probe.Exec(t.Context(), `select from artifacts where id=$1::uuid for update nowait`, copiedFixtureArtifact)
		if copiedProjectSQLState(err) != "55P03" {
			t.Fatalf("the mark's source lookup did not hold key share: %v", err)
		}
	})

	t.Run("missing_upkeep_is_detected", func(t *testing.T) {
		control := storetest.Open(t)
		seedCopiedTriggerSources(t, control)
		copiedProjectExec(t, control.Pool, `alter table artifact_deletions disable trigger a_rule_project_copy`)
		copiedProjectExec(t, control.Pool, deletedMarkStatement, copiedFixtureArtifact, `{"kind":"user","id":"owner@example.com"}`)
		var wrong bool
		if err := control.Pool.QueryRow(t.Context(), `select rule_project is distinct from public.dispatch_rule_project_of_document(artifact_id)
			from artifact_deletions where artifact_id=$1::uuid`, copiedFixtureArtifact).Scan(&wrong); err != nil || !wrong {
			t.Fatalf("removing mark upkeep did not produce a detected source mismatch: wrong=%t error=%v", wrong, err)
		}
	})
}

func testDeletionMarkPolicyCalls(t *testing.T) {
	database := storetest.Open(t)
	seedCopiedDeletionMarks(t, database)
	counter := newRuleProjectCounter(t, database)
	testCopiedDeletionMarkVisibility(t, database, counter, true)
	copiedProjectExec(t, database.Pool, `alter table artifact_deletions disable trigger a_rule_project_copy`)
	copiedProjectExec(t, database.Pool, `update artifact_deletions set rule_project=null where artifact_id=$1::uuid`, copiedFixtureArtifact)
	copiedProjectExec(t, database.Pool, `alter table artifact_deletions enable trigger a_rule_project_copy`)
	testCopiedDeletionMarkVisibility(t, database, counter, false)
	copiedProjectExec(t, database.Pool, `update rule_project_reading set reading=false where singleton`)
	testCopiedDeletionMarkVisibility(t, database, counter, false)
	copiedProjectExec(t, database.Pool, `update artifact_deletions set rule_project='ACME' where artifact_id=$1::uuid`, copiedFixtureArtifact)
	copiedProjectExec(t, database.Pool, `update rule_project_reading set reading=true where singleton`)
	copiedProjectExec(t, database.Pool, `drop policy viewer_project on artifact_deletions`)
	ruleProjectAs(t, database, model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"ACME"}}, func(ctx context.Context, tx pgx.Tx) {
		counter.reset(t)
		if got := copiedDeletionIDs(t, ctx, tx, `true`); len(got) != 2 {
			t.Fatalf("the base-policy control read %v, want both retained marks", got)
		}
		if counts := counter.counts(t); counts["dispatch_artifact_visible"] == 0 || len(ruleProjectHeldProjectCalls(counts)) == 0 {
			t.Fatalf("removing the copied read did not violate the held-project call budget: %v", counts)
		}
	})
}

func testDeletionMarkFill(t *testing.T) {
	database := storetest.OpenCopiesOff(t)
	seedCopiedDeletionMarks(t, database)
	w := newRuleProjectFillWorld(t, database)
	w.age()
	interrupted := errors.New("stop after the first deletion mark batch")
	fill := w.fill(1)
	fill.Step = func(_ context.Context, step store.RuleProjectFillStep, table string) error {
		if step == store.RuleProjectFillBatched && table == "artifact_deletions" {
			if got := w.number(`select count(*) from artifact_deletions where rule_project is not null`); got != 1 {
				t.Fatalf("the half-fill holds %d copied marks, want 1", got)
			}
			if st := w.state(); st.Reading {
				t.Fatal("the half-filled marks enabled copied reads")
			}
			testCopiedDeletionMarkVisibility(t, database, nil, false)
			return interrupted
		}
		return nil
	}
	if _, err := fill.Run(t.Context(), database); !errors.Is(err, interrupted) {
		t.Fatalf("the half-fill ended with %v, want its interruption", err)
	}
	w.run(w.fill(1))
	w.requireActing("after resuming the mark fill")
	if got := w.number(`select count(*) from artifact_deletions where rule_project is not null`); got != 2 {
		t.Fatalf("the complete fill holds %d copied marks, want 2", got)
	}
	copiedProjectExec(t, database.Pool, `alter table artifact_deletions disable trigger a_rule_project_copy`)
	copiedProjectExec(t, database.Pool, `update artifact_deletions set rule_project=null where artifact_id=$1::uuid`, copiedFixtureArtifact)
	copiedProjectExec(t, database.Pool, `alter table artifact_deletions enable trigger a_rule_project_copy`)
	repair := w.fill(1)
	repair.Step = func(_ context.Context, step store.RuleProjectFillStep, _ string) error {
		if step == store.RuleProjectFillWalking || step == store.RuleProjectFillBatched {
			if st := w.state(); !st.Reading {
				t.Fatal("an ordinary empty-copy repair disabled completed copied reads")
			}
		}
		return nil
	}
	w.run(repair)
	if got := copiedProjectValue(t, database.Pool, `select rule_project from artifact_deletions where artifact_id=$1::uuid`, copiedFixtureArtifact); got != "ACME" {
		t.Fatalf("the start pass left mark copy %q, want ACME", got)
	}
	testCopiedDeletionMarkVisibility(t, database, nil, false)
}

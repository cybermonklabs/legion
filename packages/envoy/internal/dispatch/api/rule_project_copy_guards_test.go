package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestACopyOnlyUpdateWritesNothingElse(t *testing.T) {
	t.Parallel()
	testRuleProjectCopyOnlyEffects(t)
	t.Run("a_cascade_then_an_ordinary_write_bumps_as_the_base", func(t *testing.T) {
		database := storetest.Open(t)
		seedCopiedProjectOwners(t, database)
		const comment = "00000000-0000-4000-8000-000000000021"
		copiedProjectExec(t, database.Pool, `insert into comments(id,issue_key,author,body) values ($1::uuid,'ACME-1','{}','a comment')`, comment)
		before := copiedProjectValue(t, database.Pool, `select seq::text from comment_watermarks where issue_key='ACME-1'`)
		copiedProjectExec(t, database.Pool, `update issues set project_key='BETA' where key='ACME-1'`)
		if got := copiedProjectValue(t, database.Pool, `select seq::text from comment_watermarks where issue_key='ACME-1'`); got != before {
			t.Fatalf("copy cascade bumped watermark: %s -> %s", before, got)
		}
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		copiedProjectExec(t, tx, `update issues set project_key='ACME' where key='ACME-1'`)
		copiedProjectExec(t, tx, `update comments set body=body where id=$1::uuid`, comment)
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := copiedProjectValue(t, database.Pool, `select (seq-$1::bigint)::text from comment_watermarks where issue_key='ACME-1'`, before); got != "2" {
			t.Fatalf("ordinary update watermark delta=%q, want 2", got)
		}
	})
	t.Run("the_marker_accepts_a_large_legal_row_identity", func(t *testing.T) {
		database := storetest.Open(t)
		seedCopiedProjectOwners(t, database)
		copiedProjectExec(t, database.Pool, `insert into workflow_nodes(kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event)
			values ('step','large-marker','step','project','live',jsonb_build_object('issue','ACME-1'),now(),'{}',0)`)
		copiedProjectExec(t, database.Pool, `insert into rule_project_own_updates(xact,table_name,row_key)
			select pg_current_xact_id(),'workflow_nodes',string_agg(md5(n::text),'') from generate_series(1,512) n`)
		if got := copiedProjectValue(t, database.Pool, `select octet_length(row_key)::text from rule_project_own_updates where table_name='workflow_nodes' order by octet_length(row_key) desc limit 1`); got != "16384" {
			t.Fatalf("marker length=%q", got)
		}
		copiedProjectExec(t, database.Pool, `update issues set project_key='BETA' where key='ACME-1'`)
		if got := copiedProjectValue(t, database.Pool, `select rule_project from workflow_nodes where id='large-marker'`); got != "BETA" {
			t.Fatal(got)
		}
	})
	t.Run("the_fill_alone_skips_the_cascade", func(t *testing.T) {
		database := storetest.OpenCopiesOff(t)
		seedCopiedProjectOwners(t, database)
		copiedProjectExec(t, database.Pool, `insert into workflow_nodes(kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event)
			values ('step','filled-node','step','project','live',jsonb_build_object('issue','ACME-1'),now(),'{}',0)`)
		copiedProjectExec(t, database.Pool, `insert into workflow_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event)
			values ('step','filled-node','state','value','live',now(),'{}',0)`)
		w := newRuleProjectFillWorld(t, database)
		w.age()
		fill := w.fill(1)
		seen := false
		fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
			if step == store.RuleProjectFillBatchStarting && table == "workflow_tuples" && !seen {
				seen = true
				if got := copiedProjectValue(t, database.Pool, `select from_rule_project from workflow_tuples where from_id='filled-node'`); got != "" {
					t.Fatalf("node batch cascaded into its tuples: %q", got)
				}
			}
			return nil
		}
		w.run(fill)
		if !seen {
			t.Fatal("the workflow tuple walk was not visited")
		}
		if got := copiedProjectValue(t, database.Pool, `select from_rule_project from workflow_tuples where from_id='filled-node'`); got != "ACME" {
			t.Fatal(got)
		}
	})
}

func TestAnOwnerForgedCopyRestoredToOldKeepsTheBaseNoopEffect(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCopiedProjectOwners(t, database)
	copiedProjectExec(t, database.Pool, `insert into comments(id,issue_key,author,body)
		values ('00000000-0000-4000-8000-000000000022','ACME-1','{}','a comment')`)
	before := copiedProjectValue(t, database.Pool, `select seq::text from comment_watermarks where issue_key='ACME-1'`)
	copiedProjectExec(t, database.Pool, `update comments set rule_project='BETA' where id='00000000-0000-4000-8000-000000000022'`)
	if got := copiedProjectValue(t, database.Pool, `select rule_project from comments where id='00000000-0000-4000-8000-000000000022'`); got != "ACME" {
		t.Fatal(got)
	}
	if got := copiedProjectValue(t, database.Pool, `select (seq-$1::bigint)::text from comment_watermarks where issue_key='ACME-1'`, before); got != "2" {
		t.Fatalf("restored owner write suppressed the base no-op effect: delta=%q", got)
	}
}

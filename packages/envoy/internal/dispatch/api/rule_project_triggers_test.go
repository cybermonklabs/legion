package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func copiedProjectSQLState(err error) string {
	var refusal *pgconn.PgError
	if errors.As(err, &refusal) {
		return refusal.Code
	}
	return ""
}

func copiedProjectExec(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func copiedProjectValue(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, sql string, args ...any) string {
	t.Helper()
	var value *string
	if err := q.QueryRow(t.Context(), sql, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if value == nil {
		return ""
	}
	return *value
}

func seedCopiedProjectOwners(t *testing.T, database *store.Store) {
	t.Helper()
	w := newRuleProjectFillWorld(t, database)
	w.project("ACME")
	w.project("BETA")
	w.issue("ACME-1", "ACME", 1)
	w.issue("BETA-1", "BETA", 101)
}

func init() {
	ruleProjectSourceInventories["runtime_copy_and_source_rules"] = testCopiedProjectRuntime
}

func testCopiedProjectRuntime(t *testing.T, inventory *ruleProjectInventory) {
	t.Run("deletion_marks_follow_their_document", testDeletionMarkCopies)
	t.Run("an_ask_pointer_restore_matches_the_base", func(t *testing.T) {
		testCopiedAskPointerRestore(t, inventory)
	})
	t.Run("an_insert_that_names_no_copy_holds_its_project", func(t *testing.T) {
		database := storetest.Open(t)
		seedCopiedProjectOwners(t, database)
		copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('other','source','issue','ACME-1')`)
		if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id='source'`); got != "ACME" {
			t.Fatalf("copy=%q", got)
		}
	})
	t.Run("a_written_copy_is_set_again", func(t *testing.T) {
		database := storetest.Open(t)
		seedCopiedProjectOwners(t, database)
		copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('other','source','issue','ACME-1')`)
		for _, role := range []string{"none", "dispatch_app"} {
			t.Run(role, func(t *testing.T) {
				tx, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(t.Context())
				copiedProjectExec(t, tx, `select set_config('role',$1,true)`, role)
				copiedProjectExec(t, tx, `select set_config('dispatch.viewer_open','true',true),set_config('dispatch.viewer_private','false',true),set_config('dispatch.viewer_sees','',true),set_config('dispatch.viewer_person','owner@example.com',true),set_config('dispatch.viewer_session','',true),set_config('dispatch.viewer_credential','',true)`)
				copiedProjectExec(t, tx, `update refs set to_rule_project='BETA' where from_id='source'`)
				if got := copiedProjectValue(t, tx, `select to_rule_project from refs where from_id='source'`); got != "ACME" {
					t.Fatalf("copy=%q", got)
				}
				probe, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer probe.Rollback(t.Context())
				_, err = probe.Exec(t.Context(), `select from issues where key='ACME-1' for update nowait`)
				if role == "dispatch_app" && err != nil {
					t.Fatalf("request copy-only write locked source: %v", err)
				}
				if role == "none" && copiedProjectSQLState(err) != "55P03" {
					t.Fatalf("owner canonical lookup: %v", err)
				}
			})
		}
	})
	t.Run("an_unchanged_owner_copy_takes_no_lookup", func(t *testing.T) {
		database := storetest.Open(t)
		seedCopiedProjectOwners(t, database)
		copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('other','source','issue','ACME-1')`)
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		copiedProjectExec(t, tx, `update refs set to_rule_project=to_rule_project where from_id='source'`)
		probe, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer probe.Rollback(t.Context())
		copiedProjectExec(t, probe, `select from issues where key='ACME-1' for update nowait`)
	})
	t.Run("a_link_before_its_target", func(t *testing.T) {
		database := storetest.Open(t)
		seedCopiedProjectOwners(t, database)
		copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('other','source','issue','ACME-2')`)
		if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id='source'`); got != "" {
			t.Fatal(got)
		}
		newRuleProjectFillWorld(t, database).issue("ACME-2", "ACME", 2)
		if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id='source'`); got != "ACME" {
			t.Fatal(got)
		}
		copiedProjectExec(t, database.Pool, `update issues set project_key='BETA' where key='ACME-2'`)
		if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id='source'`); got != "BETA" {
			t.Fatal(got)
		}
		copiedProjectExec(t, database.Pool, `delete from issues where key='ACME-2'`)
		if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id='source'`); got != "" {
			t.Fatal(got)
		}
	})
	t.Run("a_source_insert_skips_a_locked_dependent", func(t *testing.T) {
		database := storetest.Open(t)
		seedCopiedProjectOwners(t, database)
		copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('other','source','issue','ACME-2')`)
		holder, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(t.Context())
		copiedProjectExec(t, holder, `select from refs where from_id='source' for update`)
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		copiedProjectExec(t, tx, `set local lock_timeout='1s'`)
		copiedProjectExec(t, tx, `insert into issues(key,project_key,number,title,created_by,rank) values ('ACME-2','ACME',2,'second','{}','a0002')`)
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := holder.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id='source'`); got != "" {
			t.Fatalf("locked dependent=%q", got)
		}
		newRuleProjectFillWorld(t, database).run(store.RuleProjectFill{Batch: 1})
		if got := copiedProjectValue(t, database.Pool, `select to_rule_project from refs where from_id='source'`); got != "ACME" {
			t.Fatal(got)
		}
	})
	t.Run("a_graph_node_delete_is_refused", func(t *testing.T) {
		testCopiedProjectNodeRefusals(t, "delete from graph_nodes where kind='issue' and id='ACME-1'")
	})
	t.Run("a_graph_node_project_move_is_refused", func(t *testing.T) {
		for _, value := range []string{"'BETA'", "null"} {
			t.Run(value, func(t *testing.T) {
				testCopiedProjectNodeRefusals(t, "update graph_nodes set project_key="+value+" where kind='issue' and id='ACME-1'")
			})
		}
	})
	t.Run("a_graph_node_identity_change_is_refused", func(t *testing.T) {
		testCopiedProjectNodeRefusals(t, "update graph_nodes set id='ACME-2' where kind='issue' and id='ACME-1'")
	})
	t.Run("a_graph_node_truncate_is_refused", func(t *testing.T) { testCopiedProjectNodeRefusals(t, "truncate graph_nodes cascade") })
	t.Run("a_no_key_update_in_flight_keeps_the_copy", func(t *testing.T) {
		for _, level := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead, pgx.Serializable} {
			t.Run(string(level), func(t *testing.T) {
				database := storetest.Open(t)
				seedCopiedProjectOwners(t, database)
				holder, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(t.Context())
				copiedProjectExec(t, holder, `select from issues where key='ACME-1' for no key update`)
				tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(t.Context())
				copiedProjectExec(t, tx, `set local lock_timeout='1s'`)
				_, err = tx.Exec(t.Context(), `insert into refs(from_kind,from_id,to_kind,to_id) values ('other','source','issue','ACME-1')`)
				if level == pgx.ReadCommitted {
					if err != nil {
						t.Fatal(err)
					}
					if got := copiedProjectValue(t, tx, `select to_rule_project from refs where from_id='source'`); got != "ACME" {
						t.Fatal(got)
					}
				} else if copiedProjectSQLState(err) != "40001" {
					t.Fatalf("want 40001, got %v", err)
				}
			})
		}
	})
	t.Run("a_no_primary_key_row_moved_behind_the_cursor_is_filled", func(t *testing.T) {
		database := storetest.OpenCopiesOff(t)
		seedCopiedProjectOwners(t, database)
		newRuleProjectFillWorld(t, database).issue("AARD-1", "ACME", 2)
		copiedProjectExec(t, database.Pool, `insert into question_owner_revisions(issue_key,weight) values ('ACME-1',1),('BETA-1',2)`)
		w := newRuleProjectFillWorld(t, database)
		w.age()
		fill := w.fill(1)
		moved := false
		fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
			if moved || step != store.RuleProjectFillBatchStarting || table != "question_owner_revisions" {
				return nil
			}
			var walked bool
			if err := database.Pool.QueryRow(ctx, `select examined>0 from rule_project_fill where table_name='question_owner_revisions'`).Scan(&walked); err != nil {
				return err
			}
			if walked {
				_, err := database.Pool.Exec(ctx, `update question_owner_revisions set issue_key='AARD-1' where weight=2`)
				moved = true
				return err
			}
			return nil
		}
		w.run(fill)
		if !moved {
			t.Fatal("the row was not moved after the first batch")
		}
		if got := copiedProjectValue(t, database.Pool, `select rule_project from question_owner_revisions where weight=2`); got != "ACME" {
			t.Fatalf("moved row=%q", got)
		}
	})
}

func testCopiedProjectNodeRefusals(t *testing.T, statement string) {
	t.Helper()
	for _, acting := range []bool{false, true} {
		t.Run(fmt.Sprint(acting), func(t *testing.T) {
			database := storetest.OpenCopiesOff(t)
			seedCopiedProjectOwners(t, database)
			copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event,project_key) values ('issue','ACME-1','issue','project','live',now(),'{}',0,'ACME')`)
			if acting {
				copiedProjectExec(t, database.Pool, `update rule_project_earlier_mark set writing=true`)
			}
			_, err := database.Pool.Exec(t.Context(), statement)
			if acting {
				if copiedProjectSQLState(err) != "0A000" {
					t.Fatalf("want 0A000, got %v", err)
				}
				if strings.HasPrefix(statement, "truncate") && !strings.Contains(err.Error(), "graph nodes cannot be truncated") {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestEachFollowedColumnChangeLocksItsRow(t *testing.T) {
	t.Parallel()
	testCopiedFollowedColumns(t)
	testCopiedSourceLockNegativeControl(t)
	testRuleProjectGraphNodeFollowedLock(t)
	database := storetest.Open(t)
	seedCopiedProjectOwners(t, database)
	for _, column := range []string{"project_key", "key"} {
		t.Run("issues."+column, func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			value := "'BETA'"
			if column == "key" {
				value = "'ACME-2'"
				// The base refuses a key change while its stored projection still names the issue.
				copiedProjectExec(t, tx, `delete from issue_resolved where issue_key='ACME-1'`)
			}
			copiedProjectExec(t, tx, "update issues set "+column+"="+value+" where key='ACME-1'")
			probe, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer probe.Rollback(t.Context())
			_, err = probe.Exec(t.Context(), `select from issues where key='ACME-1' for key share nowait`)
			if copiedProjectSQLState(err) != "55P03" {
				t.Fatalf("want 55P03, got %v", err)
			}
		})
	}
}

func TestMessageAndResultCopiesKeepEveryProjectInput(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCopiedProjectOwners(t, database)
	const message = "00000000-0000-4000-8000-000000000011"
	const artifact = "00000000-0000-4000-8000-000000000012"
	const result = "00000000-0000-4000-8000-000000000013"
	copiedProjectExec(t, database.Pool, `insert into messages(id,author,body,target,source_project)
		values ($1::uuid,'{"kind":"user","id":"owner@example.com"}','a conversation','session:acme','ACME')`, message)
	copiedProjectExec(t, database.Pool, `insert into message_send_request_keys(message_id,send_request_key) values ($1::uuid,'request')`, message)
	copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event,parties)
		values ('message',$1,'message','parties','live',now(),'{}',0,'{person:owner@example.com,session:acme}')`, message)
	copiedProjectExec(t, database.Pool, `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event)
		values ('message',$1,'probe','value','value',now(),'{}',0)`, message)
	copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('other','probe','message',$1)`, message)
	var event int64
	if err := database.Pool.QueryRow(t.Context(), `insert into events(seq,type,actor,payload,notify)
		values (1,'message.created','{}',jsonb_build_object('message_id',$1::text,'session_id','acme'),false) returning id`, message).Scan(&event); err != nil {
		t.Fatal(err)
	}
	copiedProjectExec(t, database.Pool, `insert into event_write_ids(write_id,event_id,issue_key) values (gen_random_uuid(),$1,'ACME-1')`, event)
	for _, project := range []string{"ACME", "BETA"} {
		copiedProjectExec(t, database.Pool, `update messages set source_project=$1 where id=$2::uuid`, project, message)
		for _, query := range []string{
			`select source_rule_project from message_send_request_keys where send_request_key='request'`,
			`select source_rule_project from graph_nodes where kind='message'`,
			`select from_source_rule_project from graph_tuples where kind='probe'`,
			`select to_source_rule_project from refs where from_id='probe'`,
			`select source_rule_project from events where type='message.created'`,
			`select source_rule_project from event_write_ids where event_id=(select id from events where type='message.created')`,
		} {
			if got := copiedProjectValue(t, database.Pool, query); got != project {
				t.Fatalf("%s: %q, want %q", query, got, project)
			}
		}
		if got := copiedProjectValue(t, database.Pool, `select from_rule_project from graph_tuples where kind='probe'`); got != "" {
			t.Fatalf("conversation was made project-owned: %q", got)
		}
	}
	copiedProjectExec(t, database.Pool, `update graph_nodes set project_key='ACME' where kind='message'`)
	if got := copiedProjectValue(t, database.Pool, `select source_rule_project from graph_nodes where kind='message'`); got != "BETA" {
		t.Fatalf("inactive source fact=%q, want the message's BETA source", got)
	}
	copiedProjectExec(t, database.Pool, `insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by)
		values ($1::uuid,'ACME-1','ACME','verification','Verification','doc','{}')`, artifact)
	copiedProjectExec(t, database.Pool, `insert into check_results(id,issue_key,check_issue_key,check_artifact_id,check_block_id,check_version,check_sha256,role,commit_sha,verdict,actor)
		values ($1::uuid,'ACME-1','BETA-1',$2::uuid,'check',1,'digest','tester',repeat('0',40),'pass','{}')`, result, artifact)
	copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event,project_key)
		values ('result',$1,'result','project','live',now(),'{}',0,'BETA')`, result)
	copiedProjectExec(t, database.Pool, `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event)
		values ('result',$1,'result-probe','value','value',now(),'{}',0)`, result)
	for _, query := range []string{`select rule_project from graph_nodes where kind='result'`, `select from_rule_project from graph_tuples where kind='result-probe'`} {
		if got := copiedProjectValue(t, database.Pool, query); got != "ACME" {
			t.Fatalf("%s: %q", query, got)
		}
	}
	for _, query := range []string{`select check_rule_project from graph_nodes where kind='result'`, `select from_check_rule_project from graph_tuples where kind='result-probe'`} {
		if got := copiedProjectValue(t, database.Pool, query); got != "BETA" {
			t.Fatalf("%s: %q", query, got)
		}
	}
	copiedProjectExec(t, database.Pool, `update check_results set check_issue_key='ACME-1' where id=$1::uuid`, result)
	if got := copiedProjectValue(t, database.Pool, `select from_check_rule_project from graph_tuples where kind='result-probe'`); got != "ACME" {
		t.Fatal(got)
	}
	copiedProjectExec(t, database.Pool, `delete from check_results where id=$1::uuid`, result)
	if got := copiedProjectValue(t, database.Pool, `select from_rule_project from graph_tuples where kind='result-probe'`); got != "" {
		t.Fatal(got)
	}
	if got := copiedProjectValue(t, database.Pool, `select from_check_rule_project from graph_tuples where kind='result-probe'`); got != "" {
		t.Fatal(got)
	}
}

func init() {
	ruleProjectSourceInventories["an_insert_cascade_waits_for_no_locked_grandchild"] = func(t *testing.T, _ *ruleProjectInventory) {
		database := storetest.Open(t)
		seedCopiedProjectOwners(t, database)
		copiedProjectExec(t, database.Pool, `insert into workflow_nodes(kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event)
			values ('step','late-grandchild','step','project','live','{"issue":"ACME-2"}',now(),'{}',0)`)
		copiedProjectExec(t, database.Pool, `insert into workflow_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event)
			values ('step','late-grandchild','state','value','live',now(),'{}',0)`)
		holder, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(t.Context())
		copiedProjectExec(t, holder, `select from workflow_tuples where from_id='late-grandchild' for update`)
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		copiedProjectExec(t, tx, `set local lock_timeout='1s'`)
		copiedProjectExec(t, tx, `insert into issues(key,project_key,number,title,created_by,rank) values ('ACME-2','ACME',2,'late','{}','a0002')`)
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := copiedProjectValue(t, database.Pool, `select rule_project from workflow_nodes where id='late-grandchild'`); got != "ACME" {
			t.Fatal(got)
		}
		if got := copiedProjectValue(t, holder, `select from_rule_project from workflow_tuples where from_id='late-grandchild'`); got != "" {
			t.Fatalf("locked grandchild=%q", got)
		}
		if err := holder.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		newRuleProjectFillWorld(t, database).run(store.RuleProjectFill{Batch: 1})
		if got := copiedProjectValue(t, database.Pool, `select from_rule_project from workflow_tuples where from_id='late-grandchild'`); got != "ACME" {
			t.Fatal(got)
		}
	}
}

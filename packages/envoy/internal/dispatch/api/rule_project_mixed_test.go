package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func ruleProjectBaseIn(t *testing.T, tx pgx.Tx, base *ruleProjectBaseline, head *ruleProjectCatalog) {
	t.Helper()
	copiedProjectExec(t, tx, `set local role none`)
	for _, policy := range head.policies {
		if !base.policies[policy.table+"."+policy.name] {
			copiedProjectExec(t, tx, "drop policy "+pgx.Identifier{policy.name}.Sanitize()+" on public."+pgx.Identifier{policy.table}.Sanitize())
		}
	}
	for _, trigger := range head.triggers {
		if _, exists := base.triggers[trigger.key()]; !exists {
			copiedProjectExec(t, tx, "alter table public."+pgx.Identifier{trigger.table}.Sanitize()+" disable trigger "+pgx.Identifier{trigger.name}.Sanitize())
		}
	}
	for _, definition := range base.functions {
		copiedProjectExec(t, tx, definition)
	}
	copiedProjectExec(t, tx, `set local role dispatch_app`)
}

func ruleProjectParityRead(t *testing.T, database *store.Store, base *ruleProjectBaseline, statement string, viewers []model.Viewer) {
	t.Helper()
	head := readRuleProjectCatalog(t, database)
	for i, viewer := range viewers {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
				got := ruleProjectReadRows(t, tx, statement)
				ruleProjectBaseIn(t, tx, base, head)
				want := ruleProjectReadRows(t, tx, statement)
				ruleProjectSameRows(t, want, got)
			})
		})
	}
}

func ruleProjectParityWrite(t *testing.T, database *store.Store, base *ruleProjectBaseline, statement string, viewer model.Viewer) {
	t.Helper()
	head := readRuleProjectCatalog(t, database)
	ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
		copiedProjectExec(t, tx, `savepoint head_write`)
		got, gotErr := tx.Exec(ctx, statement)
		copiedProjectExec(t, tx, `rollback to savepoint head_write`)
		ruleProjectBaseIn(t, tx, base, head)
		want, wantErr := tx.Exec(ctx, statement)
		if copiedProjectSQLState(gotErr) != copiedProjectSQLState(wantErr) || (gotErr == nil) != (wantErr == nil) || got.RowsAffected() != want.RowsAffected() {
			t.Fatalf("write differs\n%s\nbase: %s %v\ncopy: %s %v", statement, want, wantErr, got, gotErr)
		}
	})
}

func ruleProjectMixedViewers() []model.Viewer {
	return []model.Viewer{
		{Person: "owner@example.com", Open: true, AnyPrivate: true, Sees: []string{"ACME", "BETA"}},
		{Person: "owner@example.com", Open: true, AnyPrivate: true, Sees: []string{"ACME"}},
		{Person: "owner@example.com", Open: true, AnyPrivate: true, Sees: []string{"BETA"}},
		{Person: "outsider@example.com", Open: true, AnyPrivate: true},
		{Person: "outsider@example.com", Open: true, AnyPrivate: true, Sees: []string{"ACME", "BETA"}},
		{Person: "owner@example.com", Open: false, AnyPrivate: true, Sees: []string{"ACME", "BETA"}},
		{Open: false, AnyPrivate: true},
		{Session: "fixture-session", Open: false, AnyPrivate: true, Sees: []string{"ACME"}},
		{Session: "fixture-session", Open: false, AnyPrivate: true, Sees: []string{"BETA"}},
	}
}

func ruleProjectMixedDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedCopiedTriggerSources(t, database)
	copiedProjectExec(t, database.Pool, `update projects set visibility='private',default_repo=case key when 'ACME' then 'acme/fixture' else 'acme/other' end`)
	copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event,project_key) values ('issue','BETA-1','issue','project','live',now(),'{}',0,'BETA')`)
	copiedProjectExec(t, database.Pool, `insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by) values ('00000000-0000-4000-8000-000000000041','BETA-1','BETA','fixture','Other','doc','{}')`)
	return database
}

func testRuleProjectMixedAnswers(t *testing.T) {
	base := readRuleProjectBaseline(t)
	t.Run("each_mixed_row_answers_as_the_base", func(t *testing.T) {
		for _, table := range []string{"issue_links", "graph_tuples", "refs", "priority_tuples", "pull_request_attribution_moves"} {
			t.Run(table, func(t *testing.T) {
				for _, direction := range []bool{false, true} {
					t.Run(fmt.Sprint(direction), func(t *testing.T) {
						database := ruleProjectMixedDatabase(t)
						left, right := "ACME-1", "BETA-1"
						if direction {
							left, right = right, left
						}
						switch table {
						case "issue_links":
							copiedProjectExec(t, database.Pool, `insert into issue_links(issue_key,target_key,kind) values ($1,$2,'blocked_by')`, left, right)
						case "graph_tuples", "priority_tuples":
							copiedProjectExec(t, database.Pool, "insert into "+table+`(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('issue',$1,'probe','issue',$2,now(),'{}',0)`, left, right)
							for _, end := range []string{"value", "supertag", "attribute", "component", "issue"} {
								fromKind, fromID, toKind, toID := "issue", left, end, "ACME/missing"
								if end == "issue" {
									toID = "MISSING-1"
								}
								if direction {
									fromKind, toKind = toKind, fromKind
									fromID, toID = toID, fromID
								}
								copiedProjectExec(t, database.Pool, "insert into "+table+`(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ($1,$2,$3,$4,$5,now(),'{}',0)`, fromKind, fromID, "probe-"+end, toKind, toID)
							}
						case "refs":
							from, to := copiedFixtureArtifact, "BETA-1/fixture"
							if direction {
								from, to = "00000000-0000-4000-8000-000000000041", "ACME-1/fixture"
							}
							copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('artifact',$1,'artifact',$2),('other','settings','component','ACME/missing'),('artifact',$1,'artifact','missing/address'),('artifact','00000000-0000-4000-8000-000000000099','issue','MISSING-1')`, from, to)
						case "pull_request_attribution_moves":
							copiedTriggerFixture(t, database, table)
							copiedProjectExec(t, database.Pool, `update pull_request_attribution_moves set from_key=$1,to_key=$2`, left, right)
						}
						fields := base.columns[table]
						var names []string
						for _, field := range fields {
							names = append(names, pgx.Identifier{field}.Sanitize())
						}
						statement := "select " + strings.Join(names, ",") + " from public." + pgx.Identifier{table}.Sanitize()
						for _, empty := range []int{0, 1, 2} {
							t.Run(fmt.Sprint(empty), func(t *testing.T) {
								if empty > 0 {
									columns := []string{"from_rule_project", "to_rule_project"}
									if table == "issue_links" {
										columns = []string{"rule_project", "target_rule_project"}
									}
									copiedProjectExec(t, database.Pool, "alter table "+table+" disable trigger user")
									copiedProjectExec(t, database.Pool, "update "+table+" set "+columns[empty-1]+"=null")
									copiedProjectExec(t, database.Pool, "alter table "+table+" enable trigger user")
								}
								ruleProjectParityRead(t, database, base, statement, ruleProjectMixedViewers())
								for _, viewer := range ruleProjectMixedViewers() {
									field := pgx.Identifier{fields[0]}.Sanitize()
									ruleProjectParityWrite(t, database, base, ruleProjectMixedInsert(table), viewer)
									ruleProjectParityWrite(t, database, base, "update "+table+" set "+field+"="+field, viewer)
									ruleProjectParityWrite(t, database, base, "delete from "+table, viewer)
								}
							})
						}
					})
				}
			})
		}
	})
	t.Run("every_source_project_is_a_conjunction", func(t *testing.T) { testRuleProjectSourceAnswers(t, base) })
	t.Run("both_native_result_issues_are_required", func(t *testing.T) { testRuleProjectResultAnswers(t, base) })
	t.Run("real_source_consumers_answer_as_the_base", func(t *testing.T) { testRuleProjectProducerInputAnswers(t, base) })
	t.Run("a_link_read_answers_as_the_base", func(t *testing.T) {
		database := ruleProjectMixedDatabase(t)
		copiedProjectExec(t, database.Pool, `update projects set default_repo='acme/fixture' where key='BETA'`)
		copiedProjectExec(t, database.Pool, `insert into pull_request_heads(repo,number,head_sha,state) values ('acme/fixture',3,repeat('0',40),'open')`)
		copiedProjectExec(t, database.Pool, `insert into pull_request_link_reads(repo,number,generation,due_at) values ('acme/fixture',1,nextval('pull_request_link_read_generations'),'infinity'),('acme/fixture',2,nextval('pull_request_link_read_generations'),'infinity'),('acme/fixture',3,nextval('pull_request_link_read_generations'),'infinity')`)
		ruleProjectParityRead(t, database, base, `select repo,number,generation,due_at from pull_request_link_reads`, ruleProjectMixedViewers())
		for _, viewer := range ruleProjectMixedViewers() {
			for _, statement := range []string{`insert into pull_request_link_reads(repo,number,generation,due_at) values ('acme/fixture',4,nextval('pull_request_link_read_generations'),'infinity')`, `update pull_request_link_reads set due_at='infinity'`, `delete from pull_request_link_reads`} {
				ruleProjectParityWrite(t, database, base, statement, viewer)
			}
		}
		t.Run("an_issue_copy_would_expose_a_hidden_project_to_a_repo_reader", func(t *testing.T) {
			copiedProjectExec(t, database.Pool, `alter table pull_request_link_reads add column exposed_issue_project text`)
			copiedProjectExec(t, database.Pool, `update pull_request_link_reads set exposed_issue_project='ACME' where number=1`)
			ruleProjectAs(t, database, model.Viewer{Open: false, AnyPrivate: true, Sees: []string{"BETA"}}, func(ctx context.Context, tx pgx.Tx) {
				var exposed string
				if err := tx.QueryRow(ctx, `select exposed_issue_project from pull_request_link_reads where number=1`).Scan(&exposed); err != nil {
					t.Fatal(err)
				}
				if exposed != "ACME" {
					t.Fatal("the issue-copy negative control did not expose the hidden head project")
				}
			})
		})
	})
}

func ruleProjectSourceDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := ruleProjectMixedDatabase(t)
	const message = "00000000-0000-4000-8000-000000000051"
	copiedProjectExec(t, database.Pool, `insert into messages(id,author,body,target,source_project) values ($1::uuid,'{"kind":"user","id":"owner@example.com"}','A private-source conversation','session:fixture-session','ACME')`, message)
	copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event,parties) values ('message',$1,'message','parties','live',now(),'{}',0,'{person:owner@example.com,session:fixture-session}')`, message)
	copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event,project_key) values ('message_block','message/'||$1||'#b','paragraph','parties','live',now(),'{}',0,'BETA')`, message)
	copiedProjectExec(t, database.Pool, `insert into message_blocks(message_id,block_id,position,type,text_sha256,excerpt,node_id,made_at,changed_at) values ($1::uuid,'b',0,'paragraph','hash','A message block','message/'||$1||'#b',now(),now())`, message)
	copiedProjectExec(t, database.Pool, `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('message',$1,'source-probe','value','x',now(),'{}',0),('message_block','message/'||$1||'#b','block-source-probe','value','x',now(),'{}',0)`, message)
	copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('message',$1,'issue','BETA-1'),('other','message-source','message',$1),('other','message-block-source','message_block','message/'||$1||'#b')`, message)
	copiedProjectExec(t, database.Pool, `insert into events(seq,type,actor,payload,notify) values (1,'message.created','{}',jsonb_build_object('message_id',$1::text,'session_id','fixture-session'),false)`, message)
	return database
}

func testRuleProjectSourceAnswers(t *testing.T, base *ruleProjectBaseline) {
	database := ruleProjectSourceDatabase(t)
	const message = "00000000-0000-4000-8000-000000000051"
	for _, statement := range []string{`select id from messages`, `select node_id from message_blocks`, `select kind,id from graph_nodes`, `select from_kind,from_id,to_kind,to_id from graph_tuples`, `select from_kind,from_id,to_kind,to_id from refs`, `select id,type from events`} {
		t.Run(statement, func(t *testing.T) { ruleProjectParityRead(t, database, base, statement, ruleProjectMixedViewers()) })
	}
	copiedProjectExec(t, database.Pool, `update messages set source_project=null where id=$1::uuid`, message)
	for _, statement := range []string{`select id from messages`, `select node_id from message_blocks`, `select kind,id from graph_nodes`, `select from_kind,from_id,to_kind,to_id from graph_tuples`, `select from_kind,from_id,to_kind,to_id from refs`, `select id,type from events`} {
		ruleProjectParityRead(t, database, base, statement, ruleProjectMixedViewers())
	}
	copiedProjectExec(t, database.Pool, `update messages set issue_key='BETA-1',source_project='ACME' where id=$1::uuid`, message)
	for _, statement := range []string{`select id from messages`, `select node_id from message_blocks`, `select kind,id from graph_nodes`, `select from_kind,from_id,to_kind,to_id from graph_tuples`, `select from_kind,from_id,to_kind,to_id from refs`, `select id,type from events`} {
		ruleProjectParityRead(t, database, base, statement, ruleProjectMixedViewers())
	}
	ruleProjectParityRead(t, database, base, `select id from messages`, ruleProjectMixedViewers())
	for _, payload := range []string{`{"artifact_id":"` + copiedFixtureArtifact + `"}`, `{"artifact_id":"00000000-0000-4000-8000-000000000041"}`, `{"artifact_id":"00000000-0000-4000-8000-000000000099"}`, `{"artifact_id":"malformed"}`, `{}`} {
		copiedProjectExec(t, database.Pool, `insert into events(seq,type,actor,payload,notify) values (1,'references.published','{}',$1::jsonb,false)`, payload)
	}
	copiedProjectExec(t, database.Pool, `insert into events(project_key,seq,type,actor,payload,notify) values ('BETA',1,'references.published','{}',jsonb_build_object('artifact_id',$1::text),false)`, copiedFixtureArtifact)
	ruleProjectParityRead(t, database, base, `select id,type from events`, ruleProjectMixedViewers())
}

func testRuleProjectResultAnswers(t *testing.T, base *ruleProjectBaseline) {
	database := ruleProjectMixedDatabase(t)
	copiedProjectExec(t, database.Pool, `update check_results set check_issue_key='BETA-1' where id=$1::uuid`, copiedFixtureResult)
	copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event,project_key) values ('result',$1,'result','project','live',now(),'{}',0,'ACME')`, copiedFixtureResult)
	copiedProjectExec(t, database.Pool, `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('result',$1,'result-probe','value','literal',now(),'{}',0),('issue','ACME-1','to-result-probe','result',$1,now(),'{}',0)`, copiedFixtureResult)
	copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('other','result-probe','result',$1)`, copiedFixtureResult)
	for _, table := range []string{"graph_nodes", "graph_tuples", "refs"} {
		var fields []string
		for _, field := range base.columns[table] {
			fields = append(fields, pgx.Identifier{field}.Sanitize())
		}
		slices.Sort(fields)
		ruleProjectParityRead(t, database, base, "select "+strings.Join(fields, ",")+" from "+table, ruleProjectMixedViewers())
	}
	counter := newRuleProjectCounter(t, database)
	for _, table := range []string{"graph_nodes", "graph_tuples", "refs"} {
		t.Run("a_partial_result_copy_"+table, func(t *testing.T) {
			columns := "check_rule_project=null"
			ends := int64(1)
			if table == "graph_tuples" {
				columns = "from_check_rule_project=null,to_check_rule_project=null"
				ends = 2
			}
			if table == "refs" {
				columns = "to_check_rule_project=null"
			}
			copiedProjectExec(t, database.Pool, "alter table "+table+" disable trigger user")
			copiedProjectExec(t, database.Pool, "update "+table+" set "+columns)
			copiedProjectExec(t, database.Pool, "alter table "+table+" enable trigger user")
			ruleProjectAs(t, database, model.Viewer{Person: "owner@example.com", Open: true, AnyPrivate: true, Sees: []string{"ACME"}}, func(ctx context.Context, tx pgx.Tx) {
				counter.reset(t)
				ruleProjectReadRows(t, tx, "select 1 from "+table)
				counts := counter.counts(t)
				if counts["dispatch_result_missing_visible"] != ends || counts["dispatch_issue_visible"] != ends || counts["dispatch_sees_project"] != ends {
					t.Fatalf("partial result looked up a held issue or skipped the missing check: %v", counts)
				}
			})
		})
	}
}

func ruleProjectMixedInsert(table string) string {
	switch table {
	case "issue_links":
		return `insert into issue_links(issue_key,target_key,kind) values ('ACME-1','BETA-1','duplicates')`
	case "graph_tuples", "priority_tuples":
		return "insert into " + table + `(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('issue','ACME-1','request-probe','issue','BETA-1',now(),'{}',0)`
	case "refs":
		return `insert into refs(from_kind,from_id,to_kind,to_id) values ('artifact','` + copiedFixtureArtifact + `','issue','BETA-1')`
	case "pull_request_attribution_moves":
		return `insert into pull_request_attribution_moves(repo,number,from_key,to_key,source) values ('acme/fixture',2,'ACME-1','BETA-1','probe')`
	}
	panic("no mixed link writer for " + table)
}

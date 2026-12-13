package api

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type ruleProjectOwnerCase struct {
	name, statement, baseStatement string
	args                           []any
	prepare                        []string
	nonProject                     bool
}

func ruleProjectOwnerCases() []ruleProjectOwnerCase {
	return []ruleProjectOwnerCase{
		{name: "dispatch_ask_matches", statement: `select id from dispatch_ask_matches(plainto_tsquery('english','fixture'),'')`},
		{name: "dispatch_comment_matches", statement: `select id from dispatch_comment_matches(plainto_tsquery('english','fixture'),'')`},
		{name: "dispatch_document_matches", statement: `select artifact_id from dispatch_document_matches(plainto_tsquery('english','fixture'),'')`},
		{name: "dispatch_issue_message_matches", statement: `select id from dispatch_issue_message_matches(plainto_tsquery('english','fixture'),'')`},
		{name: "dispatch_document_version_event", statement: `select id from dispatch_document_version_event($1::uuid,1)`, args: []any{copiedFixtureArtifact}},
		{name: "dispatch_issues_naming_blocker", statement: `select issue_key from dispatch_issues_naming_blocker('BETA-1','infinity')`},
		{name: "dispatch_issues_naming_parent", statement: `select issue_key from dispatch_issues_naming_parent('BETA-1','infinity')`},
		{name: "dispatch_post_created_event", statement: `select id from dispatch_post_created_event($1,'comment.created')
			union all select id from dispatch_post_created_event($2,'message.created')
			union all select id from dispatch_post_created_event($1,'issue.created')
			union all select id from dispatch_post_created_event('not-a-post','comment.created')`, args: []any{copiedFixtureComment, copiedFixtureMessage}},
		{name: "dispatch_open_approval_asks", statement: `select id from dispatch_open_approval_asks($1::text[])`, args: []any{[]string{copiedFixtureArtifact}}, prepare: []string{`update asks set kind='approval',approval=jsonb_build_object('artifact_id','` + copiedFixtureArtifact + `','name','Fixture','version',1,'requested_version',1) where id='` + copiedFixtureAsk + `'`}},
		{name: "dispatch_person_answer_events", statement: `select id from dispatch_person_answer_events('owner@example.com')`},
		{name: "dispatch_person_ask_replies", statement: `select id from dispatch_person_ask_replies('owner@example.com')`, prepare: []string{`update comments set author='{"kind":"user","id":"owner@example.com"}',ask_id='` + copiedFixtureAsk + `' where id='` + copiedFixtureComment + `'`}},
		{name: "dispatch_person_direct_roots", statement: `select id from dispatch_person_direct_roots('owner@example.com','fixture-session')`, nonProject: true, prepare: []string{`update messages set issue_key=null,source_project='ACME',author='{"kind":"user","id":"owner@example.com"}',target='session:fixture-session' where id='` + copiedFixtureMessage + `'`}},
		{name: "dispatch_person_words_to", statement: `select id from dispatch_person_words_to('topic','-infinity')`},
		{name: "dispatch_person_words_to_at_cut", statement: `select id from dispatch_person_words_to_at_cut('topic','-infinity','infinity')`},
		{name: "dispatch_session_last_event", statement: `select id from dispatch_session_last_event('fixture-session')`},
		{name: "dispatch_session_failed_deliveries", statement: `select id from dispatch_session_failed_deliveries('fixture-session','-infinity')`},
		{name: "dispatch_session_failed_deliveries_at_cut", statement: `select id from dispatch_session_failed_deliveries_at_cut('fixture-session','-infinity','infinity')`},
		{name: "dispatch_pull_request_head_of", statement: `select repo,number from dispatch_pull_request_head_of('acme/fixture',1)`},
		{name: "dispatch_pull_request_heads_at_commit", statement: `select repo,number from dispatch_pull_request_heads_at_commit('acme/fixture',repeat('0',40))`},
		{name: "dispatch_pull_request_heads_in_repo", statement: `select repo,number from dispatch_pull_request_heads_in_repo('acme/fixture')`},
		{name: "dispatch_pull_request_heads_merged_from", statement: `select repo,number from dispatch_pull_request_heads_merged_from('acme/fixture','feature')`, prepare: []string{`update pull_request_heads set head_ref='feature',state='merged',merged_at=now()`}},
		{name: "dispatch_issue_links_at_url", statement: `select url from dispatch_issue_links_at_url(array['https://example.com/fixture'])`},
		{name: "dispatch_decision_actor_relations", statement: `select kind,id from dispatch_decision_actor_relations('ask',$1,'authored_by')`, args: []any{copiedFixtureAsk}},
		{name: "dispatch_bm25_candidates", statement: `select list,kind,id,rank,written_at from dispatch_bm25_candidates('fixture','{}','','','','-infinity','infinity','{}','fixture',array['issue','document','comment','ask','message'],20,100,array[]::text[])`},
		{name: "dispatch_bm25_matches", statement: `select kind,id from dispatch_bm25_matches('fixture','{}','','','','-infinity','infinity','{}','fixture',array['issue','document','comment','ask','message'],20,100,array[]::text[])`},
		{name: "dispatch_bm25_item_matches", statement: `select kind,id from dispatch_bm25_item_matches('document',$1,'fixture','',true)`, args: []any{copiedFixtureArtifact}},
		{name: "dispatch_bm25_item_matches_for_projects", statement: `select kind,id from dispatch_bm25_item_matches_for_projects('document',$1,'fixture','',true,(select public.dispatch_viewer_projects()))`, baseStatement: `select kind,id from dispatch_bm25_item_matches('document',$1,'fixture','',true)`, args: []any{copiedFixtureArtifact}},
	}
}

func ruleProjectOwnerDatabase(t *testing.T, probe ruleProjectOwnerCase) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedCopiedTriggerSources(t, database)
	for _, statement := range []string{
		`insert into artifact_versions(artifact_id,number,markdown,authors) values ('` + copiedFixtureArtifact + `',1,'# Fixture\n\nA fixture document.','[]')`,
		`insert into events(issue_key,seq,type,actor,payload,notify,published_destinations) values ('ACME-1',2,'ask.answered','{"kind":"user","id":"owner@example.com"}','{"id":"` + copiedFixtureAsk + `"}',false,'{topic}')`,
		`insert into events(issue_key,seq,type,actor,payload,notify) values ('ACME-1',3,'artifact.version','{}','{"artifact_id":"` + copiedFixtureArtifact + `","version":{"number":1}}',false)`,
		`insert into events(issue_key,seq,type,actor,payload,notify) values ('ACME-1',4,'message.delivery','{"kind":"session","id":"fixture-session"}','{"state":"failed"}',false)`,
		`insert into events(issue_key,seq,type,actor,payload,notify) values
			('ACME-1',5,'issue.updated','{}','{"blocked_by":["BETA-1"],"parent":"BETA-1"}',false),
			('BETA-1',5,'issue.updated','{}','{"blocked_by":["BETA-1"],"parent":"BETA-1"}',false),
			('ACME-1',6,'comment.created','{}','{"id":"` + copiedFixtureComment + `"}',false),
			('BETA-1',6,'comment.created','{}','{"id":"` + copiedFixtureComment + `"}',false),
			('ACME-1',7,'message.created','{}','{"id":"` + copiedFixtureMessage + `"}',false),
			('BETA-1',7,'message.created','{}','{"id":"` + copiedFixtureMessage + `"}',false)`,
		`insert into issue_external_links(issue_key,url,kind) values ('ACME-1','https://example.com/fixture','source')`,
		`insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event,project_key) values ('ask','` + copiedFixtureAsk + `','ask','project','live',now(),'{}',0,'ACME')`,
		`insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('ask','` + copiedFixtureAsk + `','authored_by','person','owner@example.com',now(),'{}',0)`,
		`update projects set visibility='private' where key='BETA'`,
	} {
		copiedProjectExec(t, database.Pool, statement)
	}
	for _, statement := range probe.prepare {
		copiedProjectExec(t, database.Pool, statement)
	}
	drainSearchItems(t, t.Context(), database)
	return database
}

func ruleProjectOwnerNoProjectLookups(t *testing.T, counts map[string]int64, nonProject bool) {
	t.Helper()
	if nonProject {
		ruleProjectAllowPartyDecisions(t, counts, 1)
	}
	ruleProjectNoRowCalls(t, counts)
}

func testRuleProjectEachOwnerCalls(t *testing.T) {
	for _, probe := range ruleProjectOwnerCases() {
		t.Run(probe.name, func(t *testing.T) {
			database := ruleProjectOwnerDatabase(t, probe)
			counter := newRuleProjectCounter(t, database)
			ruleProjectAs(t, database, model.Viewer{Person: "owner@example.com", Session: "fixture-session", Open: true, AnyPrivate: true}, func(ctx context.Context, tx pgx.Tx) {
				counter.reset(t)
				if len(ruleProjectReadRows(t, tx, probe.statement, probe.args...)) == 0 {
					t.Fatal("the owner reader answered no seeded row")
				}
				ruleProjectOwnerNoProjectLookups(t, counter.counts(t), probe.nonProject)
			})
		})
	}
}

func testRuleProjectOwnerAnswers(t *testing.T) {
	base := readRuleProjectBaseline(t)
	for _, mode := range []string{"owner_reads_answer_as_the_base", "an_owner_read_of_an_empty_copy_reads_the_source"} {
		t.Run(mode, func(t *testing.T) {
			for _, probe := range ruleProjectOwnerCases() {
				t.Run(probe.name, func(t *testing.T) {
					database := ruleProjectOwnerDatabase(t, probe)
					if mode == "an_owner_read_of_an_empty_copy_reads_the_source" {
						base.empty(t, database)
					}
					counter := newRuleProjectCounter(t, database)
					head := readRuleProjectCatalog(t, database)
					ruleProjectAs(t, database, model.Viewer{Person: "owner@example.com", Session: "fixture-session", Open: true, AnyPrivate: true}, func(ctx context.Context, tx pgx.Tx) {
						counter.reset(t)
						got := ruleProjectReadRows(t, tx, probe.statement, probe.args...)
						if len(got) == 0 {
							t.Fatal("the owner reader answered no seeded row")
						}
						counts := counter.counts(t)
						if mode == "an_owner_read_of_an_empty_copy_reads_the_source" {
							var calls int64
							for name, n := range counts {
								if name != "dispatch_viewer_projects" {
									calls += n
								}
							}
							if calls == 0 {
								t.Fatal("empty-copy owner read did not exercise its source fallback")
							}
						} else {
							ruleProjectOwnerNoProjectLookups(t, counts, probe.nonProject)
						}
						ruleProjectBaseIn(t, tx, base, head)
						baseSQL := probe.statement
						if probe.baseStatement != "" {
							baseSQL = probe.baseStatement
						}
						want := ruleProjectReadRows(t, tx, baseSQL, probe.args...)
						ruleProjectSameRows(t, want, got)
					})
				})
			}
		})
	}
	t.Run("event_owner_reads_ignore_stale_copies_while_reading_is_off", func(t *testing.T) {
		for _, probe := range ruleProjectOwnerCases() {
			switch probe.name {
			case "dispatch_issues_naming_blocker", "dispatch_issues_naming_parent", "dispatch_post_created_event":
			default:
				continue
			}
			t.Run(probe.name, func(t *testing.T) {
				database := ruleProjectOwnerDatabase(t, probe)
				copiedProjectExec(t, database.Pool, `update rule_project_reading set reading=false`)
				copiedProjectExec(t, database.Pool, `alter table events disable trigger user`)
				copiedProjectExec(t, database.Pool, `update events set rule_project='BETA',source_rule_project='BETA'`)
				copiedProjectExec(t, database.Pool, `alter table events enable trigger user`)
				counter := newRuleProjectCounter(t, database)
				head := readRuleProjectCatalog(t, database)
				ruleProjectAs(t, database, model.Viewer{Person: "owner@example.com", Session: "fixture-session", Open: true, AnyPrivate: true}, func(ctx context.Context, tx pgx.Tx) {
					counter.reset(t)
					got := ruleProjectReadRows(t, tx, probe.statement, probe.args...)
					if len(got) == 0 {
						t.Fatal("reading-off owner read hid its seeded row")
					}
					if counter.counts(t)["dispatch_event_row_visible"] == 0 {
						t.Fatal("reading-off owner read did not use the base event rule")
					}
					ruleProjectBaseIn(t, tx, base, head)
					want := ruleProjectReadRows(t, tx, probe.statement, probe.args...)
					ruleProjectSameRows(t, want, got)
				})
			})
		}
	})
}

func testRuleProjectClosureCalls(t *testing.T) {
	world := newRLSWorld(t)
	original := model.Viewer{Person: rlsOwner, Open: true, AnyPrivate: true, Sees: []string{rlsHush}}
	prepared, projects := ruleProjectCountedClosureViewer(t, world.database, original)
	counter := newRuleProjectCounter(t, world.database)
	content := world.content[rlsHush]
	recorder := &statementRecorder{}
	request := storetest.Request(t, storetest.TracedStore(t, world.database, recorder))
	who := model.Actor{Kind: "user", ID: rlsOwner, Proven: true}
	target := refs.Target{Kind: "artifact", ID: content.guide}
	var originalAnswer refs.References
	var originalNodes map[refs.Target]refs.TargetNode
	var originalAdmissions []string
	var statements []recordedStatement
	var raw [][]string
	for i, viewer := range []model.Viewer{original, prepared} {
		ctx := store.WithViewer(context.WithValue(t.Context(), recordingKey{}, true), viewer)
		tx, err := request.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		var role string
		var requestRole bool
		if err := tx.QueryRow(ctx, `select current_user::text,public.dispatch_request_role()`).Scan(&role, &requestRole); err != nil {
			t.Fatal(err)
		}
		if role != "dispatch_app" || !requestRole {
			t.Fatalf("closure and loader ran as %s, request role=%v", role, requestRole)
		}
		admissions := ruleProjectReadRows(t, tx, `select key,public.dispatch_sees_project(key) from unnest($1::text[]) fixture(key)`, projects)
		var answer refs.References
		var nodes map[refs.Target]refs.TargetNode
		read := func() {
			answer, err = refs.Closure(ctx, tx, who, content.issue, text.Origins{})
			if err != nil {
				t.Fatal(err)
			}
			nodes, err = refs.TargetNodes(ctx, tx, who, []refs.Target{target}, text.Origins{})
			if err != nil {
				t.Fatal(err)
			}
		}
		counter.reset(t)
		if i == 0 {
			statements = readStatements(recorder.record(read))
		} else {
			read()
		}
		counts := counter.counts(t)
		if len(answer.Links)+len(answer.LinkedFrom) == 0 {
			t.Fatal("closure exercised no links")
		}
		if _, found := nodes[target]; !found {
			t.Fatal("the document loader did not read the existing project guide")
		}
		if i == 0 {
			if counts["dispatch_sees_project"] == 0 {
				t.Fatal("the sparse frame did not exercise the native public-project fallback")
			}
			originalAnswer, originalNodes, originalAdmissions = answer, nodes, admissions
			if len(statements) == 0 {
				t.Fatal("the closure and loader recorded no raw reads")
			}
			for _, statement := range statements {
				raw = append(raw, ruleProjectReadRows(t, tx, statement.SQL, statement.Args...))
			}
		} else {
			ruleProjectSameRows(t, originalAdmissions, admissions)
			if !reflect.DeepEqual(originalAnswer, answer) || !reflect.DeepEqual(originalNodes, nodes) {
				t.Fatalf("public-project preparation changed closure or loader answers\nclosure before: %+v\nclosure after: %+v\nloader before: %+v\nloader after: %+v", originalAnswer, answer, originalNodes, nodes)
			}
			for _, name := range []string{"dispatch_artifact_visible", "dispatch_issue_visible", "dispatch_artifact_row_visible", "dispatch_ref_visible", "dispatch_sees_project"} {
				if counts[name] != 0 {
					t.Errorf("closure and loader: %s=%d", name, counts[name])
				}
			}
			for j, statement := range statements {
				ruleProjectSameRows(t, raw[j], ruleProjectReadRows(t, tx, statement.SQL, statement.Args...))
			}
			t.Logf("closure links=%d linked_from=%d raw_reads=%d projects=%d calls=%v", len(answer.Links), len(answer.LinkedFrom), len(raw), len(projects), counts)
		}
		if err := tx.Rollback(context.WithoutCancel(ctx)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEveryCopiedOwnerReaderHasACallDrive(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{"dispatch_bm25_sql": true}
	for _, probe := range ruleProjectOwnerCases() {
		if seen[probe.name] {
			t.Fatalf("duplicate owner drive %s", probe.name)
		}
		seen[probe.name] = true
	}
	for _, name := range ownerFunctionsOfACopiedRow {
		if !seen[name] {
			t.Errorf("no runtime owner drive for %s", name)
		}
	}
	if len(seen) < 20 {
		t.Fatal(fmt.Sprintf("only %d owner readers were exercised", len(seen)))
	}
}

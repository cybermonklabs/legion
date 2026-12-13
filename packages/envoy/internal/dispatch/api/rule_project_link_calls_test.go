package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func testRuleProjectMixedCallCounts(t *testing.T) {
	for _, table := range []string{"issue_links", "graph_tuples", "refs", "priority_tuples", "pull_request_attribution_moves"} {
		t.Run(table, func(t *testing.T) {
			for _, empty := range []int{0, 1, 2, 3} {
				t.Run(fmt.Sprint(empty), func(t *testing.T) {
					database := ruleProjectMixedDatabase(t)
					fromColumn, toColumn := "from_rule_project", "to_rule_project"
					switch table {
					case "issue_links":
						fromColumn, toColumn = "rule_project", "target_rule_project"
						copiedProjectExec(t, database.Pool, `insert into issue_links(issue_key,target_key,kind) values ('ACME-1','BETA-1','blocked_by')`)
					case "graph_tuples", "priority_tuples":
						copiedProjectExec(t, database.Pool, "insert into "+table+`(from_kind,from_id,kind,to_kind,to_id,at,who,source_event) values ('issue','ACME-1','probe','issue','BETA-1',now(),'{}',0)`)
					case "refs":
						copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('artifact',$1,'issue','BETA-1')`, copiedFixtureArtifact)
					case "pull_request_attribution_moves":
						copiedTriggerFixture(t, database, table)
						copiedProjectExec(t, database.Pool, `update pull_request_attribution_moves set from_key='ACME-1',to_key='BETA-1'`)
					}
					predicate := ""
					if table == "graph_tuples" {
						predicate = " where kind='probe' and from_kind='issue' and from_id='ACME-1' and to_kind='issue' and to_id='BETA-1'"
					}
					copiedProjectExec(t, database.Pool, "alter table "+table+" disable trigger user")
					if empty&1 != 0 {
						copiedProjectExec(t, database.Pool, "update "+table+" set "+fromColumn+"=null"+predicate)
					}
					if empty&2 != 0 {
						copiedProjectExec(t, database.Pool, "update "+table+" set "+toColumn+"=null"+predicate)
					}
					copiedProjectExec(t, database.Pool, "alter table "+table+" enable trigger user")
					counter := newRuleProjectCounter(t, database)
					ruleProjectAs(t, database, model.Viewer{Person: "owner@example.com", Open: true, AnyPrivate: true, Sees: []string{"ACME", "BETA"}}, func(ctx context.Context, tx pgx.Tx) {
						counter.reset(t)
						rows := ruleProjectReadRows(t, tx, "select 1 from "+table+predicate)
						if len(rows) == 0 {
							t.Fatal("the mixed link was not read")
						}
						if table == "graph_tuples" && len(rows) != 1 {
							t.Fatalf("the mixed tuple drive read %d rows, want its one exact probe", len(rows))
						}
						counts := counter.counts(t)
						ends := int64(0)
						if empty&1 != 0 {
							ends++
						}
						if empty&2 != 0 {
							ends++
						}
						name := "dispatch_issue_visible"
						if table == "graph_tuples" {
							name = "dispatch_tuple_end_visible"
						}
						if table == "refs" {
							from, to := int64(0), int64(0)
							if empty&1 != 0 {
								from = 1
							}
							if empty&2 != 0 {
								to = 1
							}
							if counts["dispatch_ref_from_visible"] != from || counts["dispatch_ref_to_visible"] != to {
								t.Fatalf("from/to calls=%d/%d, want %d/%d", counts["dispatch_ref_from_visible"], counts["dispatch_ref_to_visible"], from, to)
							}
						} else if counts[name] != ends {
							t.Fatalf("%s=%d, want %d empty ends", name, counts[name], ends)
						}
						if counts["dispatch_ref_visible"] != 0 {
							t.Fatal("viewer evaluated both ends again")
						}
						if counts["dispatch_sees_project"] != ends {
							t.Fatalf("project lookups=%d, want %d for empty ends alone", counts["dispatch_sees_project"], ends)
						}
					})
				})
			}
		})
	}
}

func ruleProjectBlockAddressDatabase(t *testing.T, ownership string, matches int) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedCopiedProjectOwners(t, database)
	for n := range matches {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", 100+n)
		project, issue, session := "ACME", "", ""
		if n == 1 {
			project = "BETA"
		}
		if ownership == "issue" {
			issue = project + "-1"
		}
		if ownership == "session" {
			project = ""
			session = fmt.Sprintf("session-%d", n)
		}
		copiedProjectExec(t, database.Pool, `insert into artifacts(id,issue_key,project_key,session_id,slug,name,kind,created_by) values($1::uuid,nullif($2,''),nullif($3,''),nullif($4,''),'block-test','Block test','doc','{}')`, id, issue, project, session)
		copiedProjectExec(t, database.Pool, `insert into document_blocks(artifact_id,block_id,type,text_sha256,excerpt,changed_version,node_id,changed_at) values($1::uuid,'b','paragraph','hash','Block',1,'shared/address#b',now())`, id)
	}
	copiedProjectExec(t, database.Pool, `update projects set visibility='private'`)
	return database
}

func testRuleProjectBlockAddressCalls(t *testing.T) {
	for _, ownership := range []string{"issue", "project", "session"} {
		for matches := range 3 {
			t.Run(fmt.Sprintf("%s_%d", ownership, matches), func(t *testing.T) {
				database := ruleProjectBlockAddressDatabase(t, ownership, matches)
				counter := newRuleProjectCounter(t, database)
				for _, viewer := range append(ruleProjectMixedViewers(), model.Viewer{Session: "session-0", AnyPrivate: true}, model.Viewer{Session: "session-1", AnyPrivate: true}) {
					ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
						var want, got, off bool
						if err := tx.QueryRow(ctx, `select exists(select from document_blocks b where b.node_id='shared/address#b' and public.dispatch_artifact_visible(b.artifact_id))`).Scan(&want); err != nil {
							t.Fatal(err)
						}
						counter.reset(t)
						if err := tx.QueryRow(ctx, `select public.dispatch_block_address_visible('shared/address#b',(select public.dispatch_viewer_projects()))`).Scan(&got); err != nil {
							t.Fatal(err)
						}
						counts := counter.counts(t)
						if got != want {
							t.Fatalf("block address=%v, base=%v", got, want)
						}
						if counts["dispatch_artifact_visible"] != 0 || counts["dispatch_issue_visible"] != 0 || counts["dispatch_sees_project"] != 0 {
							t.Fatalf("block set form reread held projects: %v", counts)
						}
						if ownership != "session" && counts["dispatch_party_visible"] != 0 {
							t.Fatal("project document called party rule")
						}
						if ownership == "session" && counts["dispatch_party_visible"] > int64(matches) {
							t.Fatalf("party calls=%d, documents=%d", counts["dispatch_party_visible"], matches)
						}
						if err := tx.QueryRow(ctx, `select public.dispatch_block_address_visible('shared/address#b',null)`).Scan(&off); err != nil {
							t.Fatal(err)
						}
						if off != want {
							t.Fatalf("reading-off block=%v, base=%v", off, want)
						}
					})
				}
			})
		}
	}
	t.Run("two_session_documents_each_need_their_party_rule", func(t *testing.T) {
		database := ruleProjectBlockAddressDatabase(t, "session", 2)
		counter := newRuleProjectCounter(t, database)
		ruleProjectAs(t, database, model.Viewer{AnyPrivate: true}, func(ctx context.Context, tx pgx.Tx) {
			counter.reset(t)
			var visible bool
			if err := tx.QueryRow(ctx, `select dispatch_block_address_visible('shared/address#b',(select dispatch_viewer_projects()))`).Scan(&visible); err != nil {
				t.Fatal(err)
			}
			if visible {
				t.Fatal("unrelated viewer read a session document")
			}
			if got := counter.counts(t)["dispatch_party_visible"]; got != 2 {
				t.Fatalf("party calls=%d, want 2", got)
			}
		})
	})
}

func testRuleProjectRefInitPlanCalls(t *testing.T) {
	database := ruleProjectBlockAddressDatabase(t, "project", 2)
	counter := newRuleProjectCounter(t, database)
	var small int64
	for _, size := range []int{1, 7} {
		ruleProjectAs(t, database, model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"ACME"}}, func(ctx context.Context, tx pgx.Tx) {
			copiedProjectExec(t, tx, `set local role none`)
			copiedProjectExec(t, tx, `insert into refs(from_kind,from_id,to_kind,to_id) select 'other','source-'||n,'block','shared/address#b' from generate_series(1,$1::int)n`, size)
			var empty int
			if err := tx.QueryRow(ctx, `select count(*) from refs where to_rule_project is null`).Scan(&empty); err != nil {
				t.Fatal(err)
			}
			if empty != size {
				t.Fatalf("the multi-project address did not leave %d empty end copies", size)
			}
			copiedProjectExec(t, tx, `set local role dispatch_app`)
			counter.reset(t)
			if got := len(ruleProjectReadRows(t, tx, `select from_id from refs`)); got != size {
				t.Fatalf("rows=%d, want %d", got, size)
			}
			counts := counter.counts(t)
			calls := counts["dispatch_viewer_projects"]
			if calls == 0 {
				t.Fatal("the reference scan ran no viewer-set InitPlan")
			}
			if size == 1 {
				small = calls
			} else if calls != small {
				t.Fatalf("viewer-set calculations grew from %d to %d", small, calls)
			}
			if counts["dispatch_block_address_visible"] != int64(size) {
				t.Fatalf("block fallback calls=%d, want one per end", counts["dispatch_block_address_visible"])
			}
			for _, name := range []string{"dispatch_artifact_visible", "dispatch_issue_visible", "dispatch_sees_project"} {
				if counts[name] != 0 {
					t.Errorf("%s=%d for held document projects", name, counts[name])
				}
			}
		})
	}
}

func testRuleProjectSourceCallCounts(t *testing.T) {
	for _, table := range []string{"messages", "message_blocks", "graph_nodes", "graph_tuples", "refs", "events"} {
		t.Run(table, func(t *testing.T) {
			database := ruleProjectSourceDatabase(t)
			counter := newRuleProjectCounter(t, database)
			allowed := map[string]int64{}
			switch table {
			case "messages":
				allowed["dispatch_message_visible"] = 1
				allowed["dispatch_party_visible"] = 1
			case "message_blocks":
				allowed["dispatch_message_party_visible"] = 1
				allowed["dispatch_message_visible"] = 1
				allowed["dispatch_party_visible"] = 1
			case "refs":
				allowed["dispatch_message_party_visible"] = 3
				allowed["dispatch_message_visible"] = 3
				allowed["dispatch_party_visible"] = 3
			case "graph_tuples":
				allowed["dispatch_node_source_visible"] = 2
				allowed["dispatch_party_visible"] = 2
			case "graph_nodes":
				allowed["dispatch_node_source_visible"] = 1
				allowed["dispatch_party_visible"] = 2
			case "events":
				allowed["dispatch_session_content_visible"] = 1
			}
			allowed["party_session_inputs"] = allowed["dispatch_party_visible"]
			allowed["dispatch_session_visible"] = allowed["dispatch_party_visible"]
			allowed["dispatch_session_content_visible"] += allowed["dispatch_party_visible"]
			ruleProjectAs(t, database, model.Viewer{Person: "owner@example.com", Session: "fixture-session", Open: true, AnyPrivate: true, Sees: []string{"ACME", "BETA"}}, func(ctx context.Context, tx pgx.Tx) {
				counter.reset(t)
				statement := "select 1 from " + table
				if table == "graph_tuples" {
					statement += " where kind in ('source-probe','block-source-probe')"
				}
				rows := ruleProjectReadRows(t, tx, statement)
				if len(rows) == 0 {
					t.Fatal("no source-constrained row was read")
				}
				if table == "graph_tuples" && len(rows) != 2 {
					t.Fatalf("the source tuple drive read %d rows, want its two source probes", len(rows))
				}
				for name, calls := range counter.counts(t) {
					if name != "dispatch_viewer_projects" && calls != allowed[name] {
						t.Errorf("%s=%d, want %d non-project decisions", name, calls, allowed[name])
					}
				}
			})
		})
	}
}

func ruleProjectCountedClosureViewer(t *testing.T, database *store.Store, viewer model.Viewer) (model.Viewer, []string) {
	t.Helper()
	prepared := viewer
	prepared.Sees = nil
	var restricted, private, listed bool
	if err := database.Pool.QueryRow(t.Context(), access.VisibleProjectsSQL(), viewer.Person, false, true, viewer.Sees).
		Scan(&prepared.Sees, &restricted, &private, &listed); err != nil {
		t.Fatal(err)
	}
	if restricted != viewer.Restricted || !restricted != viewer.Open || private != viewer.AnyPrivate || listed != (len(viewer.Sees) > 0) {
		t.Fatalf("public-project preparation changed the reader's limits: restricted=%v private=%v listed=%v viewer=%+v", restricted, private, listed, viewer)
	}
	var projects []string
	var addedPublic, deniedPrivate int64
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(key order by key collate "C"),
		count(*) filter (where visibility='public' and not key=any($1::text[])),
		count(*) filter (where visibility='private' and not key=any($1::text[]))
		from projects`, viewer.Sees).Scan(&projects, &addedPublic, &deniedPrivate); err != nil {
		t.Fatal(err)
	}
	if addedPublic == 0 || deniedPrivate == 0 {
		t.Fatalf("public-project preparation has no public addition or private denial: public=%d denied=%d", addedPublic, deniedPrivate)
	}
	if len(prepared.Sees) != len(viewer.Sees)+int(addedPublic) {
		t.Fatalf("the materialized list has %d projects, want %d listed plus %d public projects", len(prepared.Sees), len(viewer.Sees), addedPublic)
	}
	const privateProjects = `select key from projects where visibility='private' and key=any($1::text[])`
	ruleProjectSameRows(t,
		ruleProjectReadRows(t, database.Pool, privateProjects, viewer.Sees),
		ruleProjectReadRows(t, database.Pool, privateProjects, prepared.Sees))
	return prepared, projects
}

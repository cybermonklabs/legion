package api

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const copiedSourceMessage = "00000000-0000-4000-8000-000000000151"

func copiedSourceOwner(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, kind, id string, project *string, parties []string) {
	t.Helper()
	copiedProjectExec(t, q, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event,project_key,parties)
		values ($1,$2,'message','parties','live',now(),'{}',0,$3,$4::text[])`, kind, id, project, parties)
}

func copiedSourceSeed(t *testing.T, database *store.Store) {
	t.Helper()
	seedCopiedProjectOwners(t, database)
	copiedProjectExec(t, database.Pool, `update projects set visibility='private'`)
	copiedProjectExec(t, database.Pool, `insert into messages(id,author,body,target,source_project)
		values ($1::uuid,'{"kind":"user","id":"owner@example.com"}','A conditional source','person:owner@example.com','ACME')`, copiedSourceMessage)
}

func copiedSourceDependents(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, ownerKind, ownerID string) {
	t.Helper()
	block := ownerKind + "/" + ownerID + "/extra#b"
	copiedSourceOwner(t, q, "message_block", block, new("ACME"), []string{"person:unrelated@example.com"})
	for _, end := range []struct{ kind, id string }{{"message", ownerID}, {"message_block", block}} {
		for _, direction := range []string{"from", "to"} {
			fromKind, fromID, toKind, toID := end.kind, end.id, "supertag", "source-cache-target"
			if direction == "to" {
				fromKind, fromID, toKind, toID = "supertag", "source-cache-source", end.kind, end.id
			}
			copiedProjectExec(t, q, `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
				values ($1,$2,$3,$4,$5,now(),'{}',0,true)`, fromKind, fromID, "source-cache-"+end.kind+"-"+direction, toKind, toID)
		}
	}
}

func copiedSourceFacts(t *testing.T, database *store.Store, source *string) {
	t.Helper()
	for _, statement := range []string{
		`select source_rule_project from graph_nodes where kind in ('message','message_block') order by kind,id`,
		`select from_source_rule_project from graph_tuples where from_kind in ('message','message_block') order by seq`,
		`select to_source_rule_project from graph_tuples where to_kind in ('message','message_block') order by seq`,
	} {
		rows, err := database.Pool.Query(t.Context(), statement)
		if err != nil {
			t.Fatal(err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[*string])
		if err != nil {
			t.Fatal(err)
		}
		if len(values) == 0 {
			t.Fatalf("no conditional facts: %s", statement)
		}
		for _, value := range values {
			if (value == nil) != (source == nil) || (value != nil && *value != *source) {
				t.Fatalf("%s: source fact=%v, message source=%v", statement, value, source)
			}
		}
	}
}

func testCopiedSourceFacts(t *testing.T) {
	for _, ownership := range []string{"absent", "party", "primary", "non_message_owner"} {
		t.Run(ownership, func(t *testing.T) {
			database := storetest.Open(t)
			copiedSourceSeed(t, database)
			ownerKind := "message"
			if ownership == "non_message_owner" || ownership == "absent" {
				ownerKind = "comment"
			}
			if ownership != "absent" {
				var project *string
				if ownership == "primary" {
					project = new("BETA")
				}
				copiedSourceOwner(t, database.Pool, ownerKind, copiedSourceMessage, project, []string{"person:owner@example.com"})
			}
			if ownerKind != "message" || ownership == "absent" {
				copiedSourceOwner(t, database.Pool, "message", copiedSourceMessage, nil, nil)
			}
			copiedSourceDependents(t, database.Pool, ownerKind, copiedSourceMessage)
			copiedSourceFacts(t, database, new("ACME"))
			for _, issue := range []any{"BETA-1", nil} {
				copiedProjectExec(t, database.Pool, `update messages set issue_key=$1 where id=$2::uuid`, issue, copiedSourceMessage)
				copiedSourceFacts(t, database, new("ACME"))
			}
			for _, source := range []*string{new("BETA"), nil, new("ACME")} {
				copiedProjectExec(t, database.Pool, `update messages set source_project=$1 where id=$2::uuid`, source, copiedSourceMessage)
				copiedSourceFacts(t, database, source)
			}
			copiedProjectExec(t, database.Pool, `delete from messages where id=$1::uuid`, copiedSourceMessage)
			copiedSourceFacts(t, database, nil)
			copiedProjectExec(t, database.Pool, `insert into messages(id,author,body,target,source_project)
				values ($1::uuid,'{}','Recreated source','person:owner@example.com','BETA')`, copiedSourceMessage)
			copiedSourceFacts(t, database, new("BETA"))
			w := newRuleProjectFillWorld(t, database)
			w.run(w.fill(7))
			copiedSourceFacts(t, database, new("BETA"))
		})
	}
}

func copiedSourceViewers() []model.Viewer {
	return append(ruleProjectMixedViewers(),
		model.Viewer{Person: "owner@example.com", AnyPrivate: true, Sees: []string{"ACME"}},
		model.Viewer{Person: "primary@example.com", AnyPrivate: true, Sees: []string{"BETA"}},
		model.Viewer{Person: "owner@example.com", AnyPrivate: true, Sees: []string{"ACME", "BETA"}},
		model.Viewer{Person: "neither@example.com", AnyPrivate: true},
		model.Viewer{Person: "owner@example.com", Restricted: true, AnyPrivate: true, Sees: []string{"ACME"}},
		model.Viewer{Person: "primary@example.com", Restricted: true, AnyPrivate: true, Sees: []string{"BETA"}},
		model.Viewer{Person: "neither@example.com", Restricted: true, AnyPrivate: true},
		model.Viewer{All: true, Open: true, AnyPrivate: true, Sees: []string{"ACME", "BETA"}},
		model.Viewer{Open: true},
	)
}

func copiedSourceAnswers(t *testing.T, database *store.Store, viewer model.Viewer) []string {
	t.Helper()
	var answer []string
	ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
		answer = ruleProjectReadRows(t, tx, `select 'node',kind,id from graph_nodes where kind in ('message','message_block','comment','ask')
			union all select 'tuple',kind,from_kind||'/'||from_id||'>'||to_kind||'/'||to_id from graph_tuples where kind like 'source-cache-%'
			order by 1,2,3`)
	})
	return answer
}

func copiedSourceCompare(t *testing.T, want, got *store.Store) {
	t.Helper()
	for index, viewer := range copiedSourceViewers() {
		if expected, actual := copiedSourceAnswers(t, want, viewer), copiedSourceAnswers(t, got, viewer); !slices.Equal(expected, actual) {
			t.Fatalf("viewer %d %+v: base=%v, copies=%v", index, viewer, expected, actual)
		}
	}
}

func testCopiedSourceLifetime(t *testing.T) {
	for _, ownerKind := range []string{"message", "comment"} {
		for _, transition := range []string{"null_to_project", "create", "delete", "recreate", "identity_kind", "identity_id", "parties", "parties_to_null", "null_to_parties", "empty_parties"} {
			t.Run(ownerKind+"/"+transition, func(t *testing.T) {
				base, head := openRuleProjectBase(t), storetest.Open(t)
				for _, database := range []*store.Store{base, head} {
					copiedSourceSeed(t, database)
					if transition != "create" {
						parties := []string{"person:owner@example.com"}
						if transition == "null_to_parties" {
							parties = nil
						}
						copiedSourceOwner(t, database.Pool, ownerKind, copiedSourceMessage, nil, parties)
					}
					if ownerKind != "message" {
						copiedSourceOwner(t, database.Pool, "message", copiedSourceMessage, nil, []string{"person:decoy@example.com"})
					}
				}
				t.Run("before_dependent_commit", func(t *testing.T) { copiedSourceCompare(t, base, head) })
				var transitions []pgx.Tx
				for _, database := range []*store.Store{base, head} {
					tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(context.Background())
					transitions = append(transitions, tx)
					var before int
					if err := tx.QueryRow(t.Context(), `select count(*) from graph_nodes where kind=$1 and id=$2`, ownerKind, copiedSourceMessage).Scan(&before); err != nil {
						t.Fatal(err)
					}
					wantBefore := 1
					if transition == "create" {
						wantBefore = 0
					}
					if before != wantBefore {
						t.Fatalf("transition snapshot holds %d owner nodes, want %d", before, wantBefore)
					}
					dependent := copiedProjectTx(t, database)
					copiedSourceDependents(t, dependent, ownerKind, copiedSourceMessage)
					copiedProjectCommit(t, dependent)
					var unseen int
					if err := tx.QueryRow(t.Context(), `select
						(select count(*) from graph_tuples where kind like 'source-cache-%') +
						(select count(*) from graph_nodes where kind='message_block')`).Scan(&unseen); err != nil {
						t.Fatal(err)
					}
					if unseen != 0 {
						t.Fatal("the transition transaction saw dependents committed after its snapshot")
					}
				}
				copiedSourceFacts(t, head, new("ACME"))
				w := newRuleProjectFillWorld(t, head)
				if w.number(`select count(*) from graph_tuples where kind like 'source-cache-%'`) != 4 ||
					w.number(`select count(*) from graph_nodes where kind='message_block'`) != 1 {
					t.Fatal("the concurrent writer did not commit both tuple directions and the dependent block node")
				}
				if got := w.number(`select count(*) from graph_tuples where kind like 'source-cache-%' and
					(case when from_kind in ('message','message_block') then from_rule_project else to_rule_project end) is not null`); got != 0 {
					t.Fatalf("concurrent tuple writer filled %d primary copies", got)
				}
				if got := w.number(`select count(*) from graph_nodes where kind='message_block' and rule_project is not null`); got != 0 {
					t.Fatal("concurrent block-node writer filled its primary copy")
				}
				t.Run("between_commits", func(t *testing.T) { copiedSourceCompare(t, base, head) })
				for _, tx := range transitions {
					switch transition {
					case "null_to_project":
						copiedProjectExec(t, tx, `update graph_nodes set project_key='BETA' where kind=$1 and id=$2`, ownerKind, copiedSourceMessage)
					case "create":
						copiedSourceOwner(t, tx, ownerKind, copiedSourceMessage, new("BETA"), nil)
					case "delete", "recreate":
						copiedProjectExec(t, tx, `delete from graph_nodes where kind=$1 and id=$2`, ownerKind, copiedSourceMessage)
						if transition == "recreate" {
							copiedSourceOwner(t, tx, ownerKind, copiedSourceMessage, nil, []string{"person:primary@example.com"})
						}
					case "identity_kind":
						copiedProjectExec(t, tx, `update graph_nodes set kind='ask' where kind=$1 and id=$2`, ownerKind, copiedSourceMessage)
					case "identity_id":
						copiedProjectExec(t, tx, `update graph_nodes set id=id||'-moved' where kind=$1 and id=$2`, ownerKind, copiedSourceMessage)
					case "parties":
						copiedProjectExec(t, tx, `update graph_nodes set parties='{person:primary@example.com}' where kind=$1 and id=$2`, ownerKind, copiedSourceMessage)
					case "parties_to_null":
						copiedProjectExec(t, tx, `update graph_nodes set parties=null where kind=$1 and id=$2`, ownerKind, copiedSourceMessage)
					case "null_to_parties":
						copiedProjectExec(t, tx, `update graph_nodes set parties='{person:owner@example.com}' where kind=$1 and id=$2`, ownerKind, copiedSourceMessage)
					case "empty_parties":
						copiedProjectExec(t, tx, `update graph_nodes set parties='{}' where kind=$1 and id=$2`, ownerKind, copiedSourceMessage)
					}
					copiedProjectCommit(t, tx)
				}
				copiedSourceFactsMatchMessages(t, head)
				t.Run("after_owner_commit", func(t *testing.T) { copiedSourceCompare(t, base, head) })
				w.run(w.fill(7))
				copiedSourceFactsMatchMessages(t, head)
				t.Run("after_empty_copy_repair", func(t *testing.T) { copiedSourceCompare(t, base, head) })
			})
		}
	}
}

func testCopiedSourceControls(t *testing.T) {
	base := readRuleProjectBaseline(t)
	for _, surface := range []string{"tuple_from", "tuple_to", "message_tuple_from", "message_tuple_to", "native_message", "block_node"} {
		for _, control := range []string{"source_authorizes_primary", "inactive_source_restricts_primary", "owner_or_party_bypass", "absent_owner_bypass"} {
			t.Run(surface+"/"+control, func(t *testing.T) {
				database := storetest.Open(t)
				copiedSourceSeed(t, database)
				primary := control == "source_authorizes_primary" || control == "inactive_source_restricts_primary"
				var project *string
				if primary {
					project = new("BETA")
				}
				copiedSourceOwner(t, database.Pool, "message", copiedSourceMessage, project, []string{"person:owner@example.com"})
				copiedSourceDependents(t, database.Pool, "message", copiedSourceMessage)
				table, predicate, source, branch := "graph_nodes", "kind='message'", "source_rule_project", "project_key"
				if surface == "block_node" {
					predicate, branch = "kind='message_block'", "rule_project"
				}
				if surface != "native_message" && surface != "block_node" {
					table = "graph_tuples"
					side := "from"
					if surface == "tuple_to" || surface == "message_tuple_to" {
						side = "to"
					}
					endKind := "message_block"
					if surface == "message_tuple_from" || surface == "message_tuple_to" {
						endKind = "message"
					}
					predicate, source, branch = side+"_kind='"+endKind+"'", side+"_source_rule_project", side+"_rule_project"
				}
				viewer := model.Viewer{Person: "owner@example.com", AnyPrivate: true, Sees: []string{"ACME"}}
				if control == "inactive_source_restricts_primary" {
					viewer = model.Viewer{Person: "primary@example.com", AnyPrivate: true, Sees: []string{"ACME", "BETA"}}
					copiedProjectExec(t, database.Pool, `insert into projects(key,name,default_assignee,visibility) values ('HIDDEN','Hidden','owner@example.com','private')`)
					copiedProjectExec(t, database.Pool, `update messages set source_project='HIDDEN' where id=$1::uuid`, copiedSourceMessage)
				}
				if control == "owner_or_party_bypass" {
					viewer = model.Viewer{Person: "outsider@example.com", AnyPrivate: true, Sees: []string{"ACME", "BETA"}}
				}
				if control == "absent_owner_bypass" {
					if surface == "native_message" {
						copiedProjectExec(t, database.Pool, `update graph_nodes set parties=null where kind='message' and id=$1`, copiedSourceMessage)
					} else {
						copiedProjectExec(t, database.Pool, `delete from graph_nodes where kind='message' and id=$1`, copiedSourceMessage)
					}
				}
				head := readRuleProjectCatalog(t, database)
				query := "select 1 from public." + table + " where " + predicate
				var correct, broken []string
				ruleProjectAs(t, database, viewer, func(ctx context.Context, tx pgx.Tx) {
					correct = ruleProjectReadRows(t, tx, query)
					copiedProjectExec(t, tx, `savepoint source_base`)
					ruleProjectBaseIn(t, tx, base, head)
					ruleProjectSameRows(t, ruleProjectReadRows(t, tx, query), correct)
					copiedProjectExec(t, tx, `rollback to savepoint source_base`)
					copiedProjectExec(t, tx, `set local role none`)
					expression := "(select public.dispatch_viewer_projects()) @> array[" + source + "]"
					if control == "inactive_source_restricts_primary" {
						expression = "(select public.dispatch_viewer_projects()) @> array[" + branch + "," + source + "]"
					}
					copiedProjectExec(t, tx, "alter policy viewer_project_gate on public."+table+" using ("+expression+") with check ("+expression+")")
					copiedProjectExec(t, tx, "alter policy viewer_project on public."+table+" using (true) with check (true)")
					copiedProjectExec(t, tx, `set local role dispatch_app`)
					broken = ruleProjectReadRows(t, tx, query)
				})
				wantCorrect, wantBroken := 0, 1
				if control == "inactive_source_restricts_primary" {
					wantCorrect, wantBroken = 1, 0
				}
				if len(correct) != wantCorrect || len(broken) != wantBroken {
					t.Fatalf("%s: correct=%v broken=%v; want %d then %d rows", fmt.Sprint(viewer), correct, broken, wantCorrect, wantBroken)
				}
			})
		}
	}
}

func testCopiedSourceFallbacks(t *testing.T) {
	for _, source := range []string{"held", "empty_cache", "null_source", "empty_source", "missing_message", "malformed_id", "wrong_owner_kind", "wrong_owner_id"} {
		t.Run(source, func(t *testing.T) {
			base, head := openRuleProjectBase(t), storetest.Open(t)
			for _, database := range []*store.Store{base, head} {
				copiedSourceSeed(t, database)
				id := copiedSourceMessage
				if source == "malformed_id" {
					id = "not-a-uuid-000000000151"
				}
				copiedSourceOwner(t, database.Pool, "message", id, nil, []string{"person:owner@example.com"})
				kind, ownerID := "message", id
				switch source {
				case "null_source":
					copiedProjectExec(t, database.Pool, `update messages set source_project=null where id=$1::uuid`, copiedSourceMessage)
				case "empty_source":
					copiedProjectExec(t, database.Pool, `update messages set source_project='' where id=$1::uuid`, copiedSourceMessage)
				case "missing_message":
					copiedProjectExec(t, database.Pool, `delete from messages where id=$1::uuid`, copiedSourceMessage)
				case "wrong_owner_kind":
					kind = "comment"
				case "wrong_owner_id":
					ownerID = "00000000-0000-4000-8000-000000000152"
				}
				copiedSourceDependents(t, database.Pool, kind, ownerID)
			}
			if source == "empty_cache" {
				copiedProjectExec(t, head.Pool, `alter table graph_nodes disable trigger a_rule_project_copy;
					alter table graph_tuples disable trigger a_rule_project_copy;
					update graph_nodes set source_rule_project=null;
					update graph_tuples set from_source_rule_project=null,to_source_rule_project=null;
					alter table graph_nodes enable trigger a_rule_project_copy;
					alter table graph_tuples enable trigger a_rule_project_copy`)
			}
			copiedSourceCompare(t, base, head)
			copiedProjectExec(t, head.Pool, `update rule_project_reading set reading=false`)
			copiedSourceCompare(t, base, head)
			for _, database := range []*store.Store{base, head} {
				copiedProjectExec(t, database.Pool, `update projects set visibility='public'`)
			}
			copiedSourceCompare(t, base, head)
		})
	}
}

func testCopiedSourceResolverCalls(t *testing.T) {
	for _, surface := range []string{"native_message", "block_node", "tuple_from", "tuple_to"} {
		for _, ownership := range []string{"party", "held_primary", "unheld_primary"} {
			t.Run(surface+"/"+ownership, func(t *testing.T) {
				database := storetest.Open(t)
				copiedSourceSeed(t, database)
				var project *string
				if ownership == "held_primary" {
					project = new("BETA")
				}
				copiedSourceOwner(t, database.Pool, "message", copiedSourceMessage, project, []string{"person:owner@example.com"})
				copiedSourceDependents(t, database.Pool, "message", copiedSourceMessage)
				if ownership == "unheld_primary" {
					copiedProjectExec(t, database.Pool, `update graph_nodes set project_key='BETA' where kind='message' and id=$1`, copiedSourceMessage)
				}
				table, predicate, primaryCopy := "graph_nodes", "kind='message'", "rule_project"
				if surface == "block_node" {
					predicate = "kind='message_block'"
				}
				if surface == "tuple_from" || surface == "tuple_to" {
					table = "graph_tuples"
					side := "from"
					if surface == "tuple_to" {
						side = "to"
					}
					predicate, primaryCopy = side+"_kind in ('message','message_block')", side+"_rule_project"
				}
				counter := newRuleProjectCounter(t, database)
				var viewerSets int64
				for _, size := range []int{1, 7} {
					if size == 7 {
						var nativeProject *string
						if ownership != "party" {
							nativeProject = new("BETA")
						}
						copiedProjectExec(t, database.Pool, `insert into messages(id,author,body,target,source_project)
							select ('00000000-0000-4000-8000-'||lpad(n::text,12,'0'))::uuid,'{}','A counted source','person:owner@example.com','ACME'
							from generate_series(152,157)n`)
						copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event,project_key,parties)
							select 'message','00000000-0000-4000-8000-'||lpad(n::text,12,'0'),'message','parties','live',now(),'{}',0,$1::text,'{person:owner@example.com}'
							from generate_series(152,157)n`, nativeProject)
						copiedProjectExec(t, database.Pool, `insert into graph_nodes(kind,id,supertag,visibility,state,made_at,made_by,source_event)
							select 'message_block','message/'||$1||'/extra#b'||n,'paragraph','parties','live',now(),'{}',0
							from generate_series(2,7)n`, copiedSourceMessage)
						copiedProjectExec(t, database.Pool, `insert into graph_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
							select from_kind,from_id,kind||'-'||n,to_kind,to_id,at,who,source_event,asserted
							from graph_tuples cross join generate_series(2,7)n where kind like 'source-cache-%'`)
					}
					ruleProjectAs(t, database, model.Viewer{Person: "owner@example.com", AnyPrivate: true, Sees: []string{"ACME", "BETA"}}, func(ctx context.Context, tx pgx.Tx) {
						counter.reset(t)
						rows := ruleProjectReadRows(t, tx, "select 1 from public."+table+" where "+predicate)
						ends := int64(len(rows))
						if ends == 0 {
							t.Fatal("the source-call seed returned no rows")
						}
						counts := counter.counts(t)
						wantResolvers := int64(0)
						if surface != "native_message" {
							var empty int64
							if err := tx.QueryRow(ctx, "select count(*) from public."+table+" where ("+predicate+") and "+primaryCopy+" is null").Scan(&empty); err != nil {
								t.Fatal(err)
							}
							wantResolvers = empty
						}
						if counts["dispatch_node_source_visible"] != wantResolvers {
							t.Fatalf("ownership resolver=%d, want %d decisions", counts["dispatch_node_source_visible"], wantResolvers)
						}
						for _, name := range []string{"dispatch_message_source_visible", "dispatch_tuple_end_visible", "dispatch_node_visible", "dispatch_sees_project"} {
							if counts[name] != 0 {
								t.Errorf("%s=%d looked up a held source or repeated the ownership decision", name, counts[name])
							}
						}
						wantParties := int64(0)
						if ownership == "party" {
							wantParties = ends
						}
						if counts["dispatch_party_visible"] != wantParties {
							t.Fatalf("party decisions=%d, want %d", counts["dispatch_party_visible"], wantParties)
						}
						if size == 1 {
							viewerSets = counts["dispatch_viewer_projects"]
							if viewerSets == 0 {
								t.Fatal("no statement viewer-project set was calculated")
							}
						} else if counts["dispatch_viewer_projects"] != viewerSets {
							t.Fatalf("viewer sets grew from %d to %d with row count", viewerSets, counts["dispatch_viewer_projects"])
						}
					})
				}
			})
		}
	}
}

func copiedSourceFactsMatchMessages(t *testing.T, database *store.Store) {
	t.Helper()
	var wrong int64
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from (
		select n.source_rule_project as held, (select m.source_project from messages m where m.id=dispatch_uuid_of(
			case n.kind when 'message' then n.id when 'message_block' then split_part(split_part(n.id,'#',1),'/',2) end)) as fact
		from graph_nodes n
		union all
		select n.from_source_rule_project, (select m.source_project from messages m where m.id=dispatch_uuid_of(
			case n.from_kind when 'message' then n.from_id when 'message_block' then split_part(split_part(n.from_id,'#',1),'/',2) end))
		from graph_tuples n
		union all
		select n.to_source_rule_project, (select m.source_project from messages m where m.id=dispatch_uuid_of(
			case n.to_kind when 'message' then n.to_id when 'message_block' then split_part(split_part(n.to_id,'#',1),'/',2) end))
		from graph_tuples n
	) facts where held is distinct from fact`).Scan(&wrong); err != nil {
		t.Fatal(err)
	}
	if wrong != 0 {
		t.Fatalf("%d conditional source fields differ from their underlying message facts", wrong)
	}
}

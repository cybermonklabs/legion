package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var copiedProjectActor = model.Actor{Kind: "user", ID: "alice"}

func copiedProjectNode(t *testing.T, w *ruleProjectFillWorld, node graphstore.Node) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(t.Context(), tx, []graphstore.Node{node}, nil)
	}); err != nil {
		t.Fatal(err)
	}
}

func copiedProjectTuple(t *testing.T, w *ruleProjectFillWorld, fromKind, fromID, toKind, toID string) int64 {
	t.Helper()
	return w.number(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ($1, $2, 'mentions', $3, $4, now(), '{}', 0, true) returning seq`, fromKind, fromID, toKind, toID)
}

func copiedProjectTx(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func copiedProjectCommit(t *testing.T, tx pgx.Tx) {
	t.Helper()
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func testRuleProjectGoWriters(t *testing.T) {
	t.Run("a_failed_try_keeps_graphstore_repairing", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.Open(t))
		w.project("ACME")
		w.issue("ACME-1", "ACME", 1)
		arrival := copiedProjectTx(t, w.database)
		defer arrival.Rollback(context.Background())
		copiedProjectExec(t, arrival, `insert into server_processes (instance, signing_keys, owner_lock_protocol)
			values ('00000000-0000-4000-8000-000000000071', '{}', 1)`)
		seq := copiedProjectTuple(t, w, "issue", "ACME-1", "issue", "ACME-1")
		if got := w.text(`select to_rule_project from graph_tuples where seq = $1`, seq); got != "" {
			t.Fatalf("tuple before its node holds %q", got)
		}
		copiedProjectNode(t, w, graphstore.IssueNode("ACME-1", "ACME", copiedProjectActor, time.Now().UTC()))
		tx := copiedProjectTx(t, w.database)
		defer tx.Rollback(context.Background())
		plan, err := refs.PlanReplace(t.Context(), tx, "artifact", "00000000-0000-4000-8000-000000000072", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.RunWrite(t.Context(), tx, func(b *store.WriteBatch) error { plan.Queue(b); return nil }); err != nil {
			t.Fatal(err)
		}
		copiedProjectExec(t, tx, `insert into refs (from_kind, from_id, to_kind, to_id)
			values ('artifact', '00000000-0000-4000-8000-000000000072', 'issue', 'ACME-1')`)
		if err := refs.Stamp(t.Context(), tx, "artifact", "00000000-0000-4000-8000-000000000072", 7101); err != nil {
			t.Fatal(err)
		}
		copiedProjectCommit(t, tx)
		if err := arrival.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := w.text(`select to_rule_project from graph_tuples where seq = $1`, seq); got != "ACME" {
			t.Fatalf("the failed gate try left tuple copy %q, want ACME before any fill", got)
		}
		if got := w.text(`select to_rule_project from refs where from_id = '00000000-0000-4000-8000-000000000072'`); got != "ACME" {
			t.Fatalf("the failed gate try left reference copy %q", got)
		}
	})

	t.Run("graphstore_takes_the_base_lock_while_writing_is_off", func(t *testing.T) {
		t.Parallel()
		for _, writing := range []bool{false, true} {
			t.Run(fmt.Sprint(writing), func(t *testing.T) {
				t.Parallel()
				testRuleProjectGraphNodeLock(t, writing)
			})
		}
	})

	t.Run("a_child_written_while_the_fill_repairs_its_parent", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
		issue := createInteractionIssue(t, handler, "ACME", "A moved document", "# Before\n")
		w := newRuleProjectFillWorld(t, database)
		w.project("BETA")
		w.register("00000000-0000-4000-8000-000000000074", 0, 0)
		w.exec(`update issues set project_key = 'BETA' where key = $1`, issue.Key)
		if got := w.text(`select rule_project from artifacts where id = $1::uuid`, issue.PrimaryArtifactID); got != "ACME" {
			t.Fatalf("the unfixed parent holds %q, want stale ACME", got)
		}
		w.exec(`delete from server_processes where instance = '00000000-0000-4000-8000-000000000074'`)
		w.age()
		visited := false
		fill := w.fill(7)
		fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, _ string) error {
			if step != store.RuleProjectFillSwitched {
				return nil
			}
			visited = true
			rows, err := database.Pool.Query(ctx, `select block_id from document_blocks where artifact_id = $1::uuid`, issue.PrimaryArtifactID)
			if err != nil {
				return err
			}
			existing, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "A newly indexed block."}},
			}, "alice")
			if answer.Code != http.StatusOK {
				return fmt.Errorf("write the child while reading is off: %d %s", answer.Code, answer.Body.String())
			}
			var written, wrong int
			if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where rule_project is distinct from 'BETA')
				from document_blocks where artifact_id = $1::uuid and not (block_id = any($2::text[]))`,
				issue.PrimaryArtifactID, existing).Scan(&written, &wrong); err != nil {
				return err
			}
			if written != 1 || wrong != 0 {
				return fmt.Errorf("the appended block must copy BETA before its stale parent is filled: written=%d wrong=%d", written, wrong)
			}
			return nil
		}
		w.run(fill)
		if !visited {
			t.Fatal("the full pass never reached its writing-on, reading-off seam")
		}
	})
}

func testRuleProjectGraphWriterRaces(t *testing.T) {
	t.Run("tuple_before_a_node_written_through_write_arms", func(t *testing.T) {
		t.Parallel()
		for _, uncaused := range []bool{false, true} {
			t.Run(fmt.Sprint(uncaused), func(t *testing.T) {
				t.Parallel()
				w := newRuleProjectFillWorld(t, storetest.Open(t))
				w.project("ACME")
				id := "00000000-0000-4000-8000-000000000075"
				seq := copiedProjectTuple(t, w, "ask", id, "value", "literal")
				node := graphstore.AskNode(id, "ACME", nil, copiedProjectActor, time.Now().UTC())
				tx := copiedProjectTx(t, w.database)
				defer tx.Rollback(context.Background())
				var arms string
				var args []any
				var err error
				if uncaused {
					var held graphstore.Uncaused
					arms, args, held, err = graphstore.WriteArmsUncaused(1, []graphstore.Node{node}, nil, nil)
					if err == nil {
						_, err = tx.Exec(t.Context(), `with `+arms+` select 1`, args...)
					}
					if err == nil {
						err = graphstore.Caused(t.Context(), tx, held, graphstore.NoEvent)
					}
				} else {
					arms, args, err = graphstore.WriteArms(1, []graphstore.Node{node}, nil, nil)
					if err == nil {
						_, err = tx.Exec(t.Context(), `with `+arms+` select 1`, args...)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				copiedProjectCommit(t, tx)
				if got := w.text(`select from_rule_project from graph_tuples where seq = $1`, seq); got != "ACME" {
					t.Fatalf("arm left copy %q before any fill", got)
				}
			})
		}
	})

	t.Run("the_repair_lookup_sees_the_inserted_node", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.Open(t))
		w.project("ACME")
		id := "00000000-0000-4000-8000-000000000076"
		seq := copiedProjectTuple(t, w, "ask", id, "value", "literal")
		w.exec(`create function check_repair_snapshot() returns trigger language plpgsql as $$
			begin
				if new.from_kind = 'ask' and new.from_id = '00000000-0000-4000-8000-000000000076'
				   and dispatch_rule_project_of_node(new.from_kind, new.from_id) is distinct from 'ACME' then
					raise exception 'the repair lookup cannot see its inserted node';
				end if;
				return new;
			end $$`)
		w.exec(`create trigger zz_check_repair_snapshot before update of from_rule_project on graph_tuples for each row execute function check_repair_snapshot()`)
		node := graphstore.AskNode(id, "ACME", nil, copiedProjectActor, time.Now().UTC())
		arms, args, err := graphstore.WriteArms(1, []graphstore.Node{node}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		w.exec(`with `+arms+` select 1`, args...)
		if got := w.text(`select from_rule_project from graph_tuples where seq = $1`, seq); got != "ACME" {
			t.Fatalf("the repair stored %q", got)
		}
	})

	t.Run("tuple_before_its_node", func(t *testing.T) {
		t.Parallel()
		w := newRuleProjectFillWorld(t, storetest.Open(t))
		w.project("ACME")
		id := "00000000-0000-4000-8000-000000000077"
		var seqs []int64
		for _, address := range []string{"comment/" + id + "#b", "comment/" + id + "/extra#b"} {
			for _, kind := range []string{"comment_block", "ask_block", "message_block"} {
				w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ($1, $2, 'block', 'project', 'live', '{}', '2026-01-01', '{}', 0)`, kind, address)
				seqs = append(seqs, copiedProjectTuple(t, w, kind, address, kind, address))
			}
		}
		node, _ := graphstore.CommentFacts(nil, id, copiedProjectActor, time.Now().UTC(), graphstore.NoEvent, "", "", "ACME", nil)
		copiedProjectNode(t, w, node)
		for _, seq := range seqs {
			if got := w.text(`select from_rule_project || '|' || to_rule_project from graph_tuples where seq = $1`, seq); got != "ACME|ACME" {
				t.Errorf("item-block tuple %d holds %q, want its address owner's project on both ends", seq, got)
			}
		}
		if wrong := w.number(`select count(*) from graph_nodes
			where kind in ('comment_block', 'ask_block', 'message_block')
			  and split_part(split_part(id, '#', 1), '/', 2) = $1
			  and rule_project is distinct from 'ACME'`, id); wrong != 0 {
			t.Fatalf("the node write left %d stored item-block nodes unrepaired", wrong)
		}
		testCopiedTupleReaders(t)
		testCopiedTupleSourceNodes(t)
	})

	t.Run("node_fill_against_tuple_insert", func(t *testing.T) {
		t.Parallel()
		t.Run("an_item_block", testCopiedBlockNodeFillRace)
		for _, nodeFirst := range []bool{false, true} {
			t.Run(fmt.Sprint(nodeFirst), func(t *testing.T) {
				t.Parallel()
				w := newRuleProjectFillWorld(t, storetest.Open(t))
				w.project("ACME")
				node := graphstore.IssueNode("ACME-1", "", copiedProjectActor, time.Now().UTC())
				copiedProjectNode(t, w, node)
				fill, tuple := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
				defer fill.Rollback(context.Background())
				defer tuple.Rollback(context.Background())
				insert := func() (int64, error) {
					var seq int64
					err := tuple.QueryRow(t.Context(), `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
						values ('issue', 'ACME-1', 'mentions', 'value', 'literal', now(), '{}', 0, true) returning seq`).Scan(&seq)
					return seq, err
				}
				var seq int64
				if nodeFirst {
					if _, err := graphstore.FillScopes(t.Context(), fill, []graphstore.Scope{{Kind: "issue", ID: "ACME-1", Project: "ACME"}}); err != nil {
						t.Fatal(err)
					}
					var err error
					seq, err = insert()
					if err != nil {
						t.Fatal(err)
					}
					copiedProjectCommit(t, tuple)
					copiedProjectCommit(t, fill)
					if got := w.text(`select from_rule_project from graph_tuples where seq = $1`, seq); got != "" {
						t.Fatalf("tuple did not skip the held node: %q", got)
					}
					w.run(w.fill(7))
				} else {
					var err error
					seq, err = insert()
					if err != nil {
						t.Fatal(err)
					}
					filled := make(chan error, 1)
					pid := fill.Conn().PgConn().PID()
					go func() {
						_, err := graphstore.FillScopes(t.Context(), fill, []graphstore.Scope{{Kind: "issue", ID: "ACME-1", Project: "ACME"}})
						if err == nil {
							err = fill.Commit(t.Context())
						}
						filled <- err
					}()
					if err, early := storetest.WaitForQueuedBehind(t, tuple, pid, filled); early {
						t.Fatalf("fill did not wait for the tuple's key share: %v", err)
					}
					copiedProjectCommit(t, tuple)
					if err := testwait.Receive(t, "the node fill after the tuple committed", filled); err != nil {
						t.Fatal(err)
					}
				}
				if got := w.text(`select from_rule_project from graph_tuples where seq = $1`, seq); got != "ACME" {
					t.Fatalf("tuple copy is %q after the permitted empty race is filled", got)
				}
			})
		}
	})
}

func copiedProjectSQLFailure(err error) string {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return refused.Code + "/" + refused.ConstraintName
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func copiedProjectNoSequentialTupleScan(plan string) error {
	if strings.Contains(plan, "Seq Scan on graph_tuples") {
		return errors.New("the tuple repair sequentially scans graph_tuples")
	}
	return nil
}

func testRuleProjectGraphNodeFollowedLock(t *testing.T) {
	t.Helper()
	testRuleProjectGraphNodeLock(t, true)
}

func testRuleProjectGraphNodeLock(t *testing.T, writing bool) {
	t.Helper()
	w := newRuleProjectFillWorld(t, storetest.Open(t))
	w.project("ACME")
	if !writing {
		w.register("00000000-0000-4000-8000-000000000073", 0, 0)
	}
	bare := graphstore.IssueNode("ACME-1", "", copiedProjectActor, time.Now().UTC())
	copiedProjectNode(t, w, bare)
	tx := copiedProjectTx(t, w.database)
	defer tx.Rollback(context.Background())
	if _, err := graphstore.FillScopes(t.Context(), tx, []graphstore.Scope{{Kind: bare.Kind, ID: bare.ID, Project: "ACME"}}); err != nil {
		t.Fatal(err)
	}
	probe := copiedProjectTx(t, w.database)
	defer probe.Rollback(context.Background())
	_, err := probe.Exec(t.Context(), `select 1 from graph_nodes where kind = 'issue' and id = 'ACME-1' for key share nowait`)
	var refused *pgconn.PgError
	if writing && (!errors.As(err, &refused) || refused.Code != "55P03") {
		t.Fatalf("acting fill's key-share probe = %v, want 55P03", err)
	}
	if !writing && err != nil {
		t.Fatalf("off fill took more than the base's lock: %v", err)
	}
}

func testRuleProjectGoWriterConcurrency(t *testing.T) {
	t.Run("a_block_is_inserted_at_its_own_documents_address", testCopiedBlockOwnAddress)
	t.Run("a_block_address_in_two_projects", testCopiedBlockTwoProjects)
	t.Run("a_link_against_a_second_block_at_its_address", testCopiedLinkSecondBlock)
	t.Run("a_link_insert_against_a_version_that_drops_its_blocks", testCopiedLinksDroppedBlocks)
	t.Run("an_insert_cascade_waits_for_no_writer", testCopiedInsertCascadeSkips)
	t.Run("a_block_insert_waits_for_a_held_link", testCopiedBlockHeldLink)
	t.Run("a_second_block_rechecks_a_link_the_fill_holds", testCopiedSecondBlock)
	t.Run("the_sweep_against_post_repair", testCopiedSweepPostRepair)
	t.Run("fill_batch_against_writer", testCopiedFillAgainstWriter)
	t.Run("an_arrival_between_the_read_and_the_try", testCopiedArrivalBeforeTry)
	t.Run("an_update_spanning_an_arrival", testCopiedUpdateAcrossArrival)
}

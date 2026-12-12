package api

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func testCopiedArrivalBeforeTry(t *testing.T) {
	t.Parallel()
	w := newRuleProjectFillWorld(t, storetest.Open(t))
	w.project("ACME")
	copiedProjectNode(t, w, graphstore.IssueNode("ACME-1", "", copiedProjectActor, time.Now().UTC()))
	definition := w.text(`select pg_get_functiondef('dispatch_rule_project_writing()'::regprocedure)`)
	const trying = "perform pg_catalog.pg_try_advisory_xact_lock_shared("
	if strings.Count(definition, trying) != 1 {
		t.Fatal("the gate function has no unique try seam")
	}
	w.exec(strings.Replace(definition, trying, "perform pg_catalog.pg_advisory_xact_lock(812, 1); "+trying, 1))
	holder, writer := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
	defer holder.Rollback(context.Background())
	defer writer.Rollback(context.Background())
	copiedProjectExec(t, holder, `select pg_advisory_xact_lock(812, 1)`)
	finished := make(chan error, 1)
	go func() {
		_, err := graphstore.FillScopes(t.Context(), writer, []graphstore.Scope{{Kind: "issue", ID: "ACME-1", Project: "ACME"}})
		finished <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, writer.Conn().PgConn().PID(), finished); early {
		t.Fatalf("graphstore did not stop between the initial read and the try: %v", err)
	}
	w.register("00000000-0000-4000-8000-000000000161", 0, 0)
	copiedProjectCommit(t, holder)
	if err := testwait.Receive(t, "graphstore after the arrival committed", finished); err != nil {
		t.Fatal(err)
	}
	probe := copiedProjectTx(t, w.database)
	defer probe.Rollback(context.Background())
	copiedProjectExec(t, probe, `select from graph_nodes where kind = 'issue' and id = 'ACME-1' for key share nowait`)
	if w.state().Writing {
		t.Fatal("the arrival did not turn writing off")
	}
	copiedProjectCommit(t, writer)
}

func testCopiedUpdateAcrossArrival(t *testing.T) {
	t.Parallel()
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden_target_%t", hidden), func(t *testing.T) {
			t.Parallel()
			var outcomes []string
			for _, head := range []bool{false, true} {
				database := openRuleProjectBase(t)
				if head {
					database = storetest.Open(t)
				}
				w := copiedAddressWorld(t, database)
				w.issue("ACME-2", "ACME", 3)
				w.exec(`insert into issue_links (issue_key, kind, target_key) values ('ACME-1', 'blocked_by', 'ACME-2')`)
				w.exec(`create function pause_link_update() returns trigger language plpgsql security definer as $$
					begin perform pg_advisory_xact_lock(812, 2); return new; end $$`)
				w.exec(`create trigger a00_pause_link_update before update of target_key on issue_links for each row execute function pause_link_update()`)
				holder := copiedProjectTx(t, database)
				defer holder.Rollback(context.Background())
				copiedProjectExec(t, holder, `select pg_advisory_xact_lock(812, 2)`)
				request, err := store.OpenRequestPool(t.Context(), database.Pool)
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, request.Close)
				sees := []string{"ACME", "BETA"}
				if hidden {
					sees = []string{"ACME"}
				}
				ctx := store.WithViewer(t.Context(), model.Viewer{Open: true, Sees: sees})
				writer, err := request.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Rollback(context.Background())
				finished := make(chan error, 1)
				go func() {
					finished <- copiedStatementThenCommit(ctx, writer, `update issue_links set target_key = 'BETA-1' where issue_key = 'ACME-1'`)
				}()
				if err, early := storetest.WaitForQueuedBehind(t, holder, writer.Conn().PgConn().PID(), finished); early {
					t.Fatalf("the update did not retain its pre-arrival snapshot: %v", err)
				}
				if head {
					w.register("00000000-0000-4000-8000-000000000162", 0, 0)
				}
				copiedProjectCommit(t, holder)
				err = testwait.Receive(t, "the request-role update across the arrival", finished)
				outcomes = append(outcomes, copiedProjectSQLState(err))
				want := "BETA-1"
				if hidden {
					want = "ACME-2"
				}
				if got := w.text(`select target_key from issue_links where issue_key = 'ACME-1'`); got != want {
					t.Fatalf("hidden=%t head=%t: stored target=%q want=%q", hidden, head, got, want)
				}
				if head && !hidden && w.text(`select target_rule_project from issue_links where issue_key = 'ACME-1'`) != "" {
					t.Fatal("the off writer retained the changed target's old copy")
				}
			}
			want := ""
			if hidden {
				want = "42501"
			}
			if outcomes[0] != want || outcomes[1] != want {
				t.Fatalf("base/head SQLSTATE=%v want=%q", outcomes, want)
			}
		})
	}
}

func testCopiedFillAgainstWriter(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, table, hold, write string
		args                     []any
	}{
		{"document_removal", "artifacts", `select from artifacts where id = $1::uuid for update`, `delete from artifacts where id = $1::uuid`, []any{copiedWriterDocument}},
		{"block_delete", "document_blocks", `select from document_blocks where artifact_id = $1::uuid for update`, `delete from document_blocks where artifact_id = $1::uuid and block_id = 'b'`, []any{copiedWriterDocument}},
		{"several_block_deletes", "document_blocks", `select from document_blocks where artifact_id = $1::uuid for update`, `delete from document_blocks where artifact_id = $1::uuid`, []any{copiedWriterDocument}},
		{"child_then_source_delete", "comments", `update comment_blocks set excerpt = 'Changed' where comment_id = $1::uuid`, `delete from comments where id = $1::uuid`, []any{copiedCommentSource}},
		{"artifact_batch_against_child_key_share", "artifacts", `select from artifacts where id = $1::uuid for key share`, copiedInsertBlockSQL(), []any{copiedWriterDocument}},
		{"share_then_row_update", "refs", `lock table refs in share mode`, `update refs set excerpt_text = 'Changed' where from_id = 'fill-writer'`, nil},
		{"exclusive_source_then_share_child", "issue_links", `lock table issues in exclusive mode`, `lock table issue_links in share mode`, nil},
	}
	for _, row := range cases {
		for _, batchFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/batch_first_%t", row.name, batchFirst), func(t *testing.T) {
				t.Parallel()
				w := seedCopiedBlockWriter(t, storetest.OpenCopiesOff(t), copiedBlockUpsert(t))
				w.issue("ACME-2", "ACME", 2)
				w.exec(copiedInsertBlockSQL(), copiedWriterDocument, "c", "ACME-1/notes#c")
				w.exec(`insert into comments (id, issue_key, author, body) values ($1::uuid, 'ACME-1', '{}', 'A parent')`, copiedCommentSource)
				w.exec(copiedCommentChildInsert)
				w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('other', 'fill-writer', 'issue', 'ACME-1')`)
				w.exec(`insert into issue_links (issue_key, kind, target_key) values ('ACME-1', 'blocked_by', 'ACME-2')`)
				w.age()
				ready := make(chan pgx.Tx, 1)
				writerDone := make(chan error, 1)
				fill := w.fill(7)
				visited := false
				fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
					at := store.RuleProjectFillBatchStarting
					if batchFirst {
						at = store.RuleProjectFillBatchLocked
					}
					if visited || table != row.table || step != at {
						return nil
					}
					visited = true
					writer, err := w.database.Pool.Begin(ctx)
					if err != nil {
						return err
					}
					if !batchFirst {
						if _, err := writer.Exec(ctx, row.hold, row.args...); err != nil {
							writer.Rollback(context.Background())
							return err
						}
						ready <- writer
						return nil
					}
					ready <- writer
					go func() {
						defer writer.Rollback(context.Background())
						if _, err := writer.Exec(ctx, row.hold, row.args...); err != nil {
							writerDone <- err
							return
						}
						args := row.args
						if row.name == "artifact_batch_against_child_key_share" {
							args = []any{copiedWriterDocument, "new", "ACME-1/notes#new"}
						}
						writerDone <- copiedStatementThenCommit(ctx, writer, row.write, args...)
					}()
					pid := writer.Conn().PgConn().PID()
					for {
						select {
						case err := <-writerDone:
							writerDone <- err
							return err
						default:
						}
						var waiting bool
						if err := w.database.Pool.QueryRow(ctx, `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&waiting); err != nil {
							return err
						}
						if waiting {
							return nil
						}
						select {
						case <-ctx.Done():
							return ctx.Err()
						case <-time.After(time.Millisecond):
						}
					}
				}
				passed := make(chan error, 1)
				go func() { _, err := fill.Run(t.Context(), w.database); passed <- err }()
				writer := testwait.Receive(t, "the writer at the fill seam", ready)
				defer writer.Rollback(context.Background())
				if !batchFirst {
					logtest.AwaitLogged(t, w.logs, "the batch refusing the writer's lock", `msg="dispatch: a rule project fill batch was refused a lock"`, "table="+row.table, "sqlstate=55P03")
					args := row.args
					if row.name == "artifact_batch_against_child_key_share" {
						args = []any{copiedWriterDocument, "new", "ACME-1/notes#new"}
					}
					if err := copiedStatementThenCommit(t.Context(), writer, row.write, args...); err != nil {
						t.Fatal(err)
					}
				} else if err := testwait.Receive(t, "the writer after the batch releases its rows", writerDone); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the fill after the writer and any batch retry", passed); err != nil {
					t.Fatalf("%v\n%s", err, w.logs.String())
				}
				w.run(w.fill(7))
				if wrong := w.number(`select count(*) from refs where to_kind = 'issue'
					and to_rule_project is distinct from dispatch_rule_project_of_issue(to_id)`); wrong != 0 {
					t.Fatalf("%d surviving refs have a wrong copy", wrong)
				}
			})
		}
	}
}

func testCopiedSweepPostRepair(t *testing.T) {
	t.Parallel()
	capture := newRuleProjectFillWorld(t, storetest.Open(t))
	capture.project("ACME")
	const capturedRequest = "00000000-0000-4000-8000-000000000168"
	capture.exec(`insert into going_requests (id, author, project, words, ends_at, created_at)
		values ($1::uuid, '{}', 'ACME', 'Expired', now() - interval '1 hour', now() - interval '2 hours')`, capturedRequest)
	probe := &relationProbe{shadowsFirst: regexp.MustCompile(`delete from going_requests`)}
	pool := storetest.Traced(t, capture.database.Pool, probe, nil)
	if done, err := goRunGone(t.Context(), pool, capturedRequest); err != nil || !done.removed {
		t.Fatalf("capture the current expiry sweep: removed=%t err=%v", done.removed, err)
	}
	var deletion string
	for _, statement := range probe.recorded() {
		if strings.Contains(statement.sql, "delete from going_requests") {
			deletion = statement.sql
		}
	}
	if deletion == "" {
		t.Fatal("the current expiry sweep sent no per-run delete")
	}
	for _, repair := range []string{"fill", "cascade"} {
		for _, sweepFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/sweep_first_%t", repair, sweepFirst), func(t *testing.T) {
				t.Parallel()
				w := newRuleProjectFillWorld(t, storetest.OpenCopiesOff(t))
				w.project("ACME")
				w.project("BETA")
				const request = "00000000-0000-4000-8000-000000000163"
				w.exec(`insert into going_requests (id, author, project, words, ends_at, created_at)
					values ($1::uuid, '{}', 'ACME', 'Expired', now() - interval '1 hour', now() - interval '2 hours')`, request)
				w.exec(`insert into going_request_posts (request_id, comment_id) values ($1::uuid, $2::uuid)`, request, copiedCommentSource)
				w.age()
				if repair == "fill" {
					copiedSweepAgainstPostBatch(t, w, deletion, request, sweepFirst)
				} else {
					w.run(w.fill(7))
					sweep, writer := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
					defer sweep.Rollback(context.Background())
					defer writer.Rollback(context.Background())
					finished := make(chan error, 1)
					if sweepFirst {
						copiedProjectExec(t, sweep, deletion, request)
						go func() {
							finished <- copiedStatementThenCommit(t.Context(), writer, `update going_requests set project = 'BETA' where id = $1::uuid`, request)
						}()
						if err, early := storetest.WaitForQueuedBehind(t, sweep, writer.Conn().PgConn().PID(), finished); early {
							t.Fatalf("the source change did not queue on the sweep: %v", err)
						}
						copiedProjectCommit(t, sweep)
					} else {
						copiedProjectExec(t, writer, `update going_requests set project = 'BETA' where id = $1::uuid`, request)
						go func() { finished <- copiedStatementThenCommit(t.Context(), sweep, deletion, request) }()
						if err, early := storetest.WaitForQueuedBehind(t, writer, sweep.Conn().PgConn().PID(), finished); early {
							t.Fatalf("the sweep did not queue on the source change: %v", err)
						}
						copiedProjectCommit(t, writer)
					}
					if err := testwait.Receive(t, "the sweep and the post cascade", finished); err != nil {
						t.Fatal(err)
					}
				}
				if got := w.number(`select count(*) from going_request_posts where request_id = $1::uuid`, request); got != 0 {
					t.Fatalf("%d posts outlived the expired request", got)
				}
			})
		}
	}
	for _, sweepFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("two_expired_requests/project_insert/sweep_first_%t", sweepFirst), func(t *testing.T) {
			t.Parallel()
			w := newRuleProjectFillWorld(t, storetest.Open(t))
			ids := []string{"00000000-0000-4000-8000-000000000166", "00000000-0000-4000-8000-000000000167"}
			for _, id := range ids {
				w.exec(`insert into going_requests (id, author, project, words, ends_at, created_at)
					values ($1::uuid, '{}', 'LATE', 'Expired', now() - interval '1 hour', now() - interval '2 hours')`, id)
			}
			sweep, source := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
			defer sweep.Rollback(context.Background())
			defer source.Rollback(context.Background())
			if !sweepFirst {
				copiedProjectExec(t, source, `insert into projects (key, name, default_assignee) values ('LATE', 'Late', 'owner@example.com')`)
			}
			for _, id := range ids {
				copiedProjectExec(t, sweep, deletion, id)
			}
			if sweepFirst {
				copiedProjectExec(t, source, `insert into projects (key, name, default_assignee) values ('LATE', 'Late', 'owner@example.com')`)
			}
			copiedProjectCommit(t, source)
			copiedProjectCommit(t, sweep)
			if count := w.number(`select count(*) from going_requests where id = any($1::uuid[])`, ids); count != 0 {
				t.Fatalf("%d expired requests remain", count)
			}
		})
	}
}

func copiedSweepAgainstPostBatch(t *testing.T, w *ruleProjectFillWorld, deletion, request string, sweepFirst bool) {
	t.Helper()
	ready := make(chan pgx.Tx, 1)
	finished := make(chan error, 1)
	visited := false
	fill := w.fill(7)
	fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
		at := store.RuleProjectFillBatchLocked
		if sweepFirst {
			at = store.RuleProjectFillBatchStarting
		}
		if visited || table != "going_request_posts" || step != at {
			return nil
		}
		visited = true
		sweep, err := w.database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		if sweepFirst {
			if _, err := sweep.Exec(ctx, deletion, request); err != nil {
				sweep.Rollback(context.Background())
				return err
			}
			ready <- sweep
			return nil
		}
		ready <- sweep
		go func() { finished <- copiedStatementThenCommit(ctx, sweep, deletion, request) }()
		return copiedAwaitDatabaseBlock(ctx, w.database, sweep.Conn().PgConn().PID(), finished)
	}
	passed := make(chan error, 1)
	go func() { _, err := fill.Run(t.Context(), w.database); passed <- err }()
	sweep := testwait.Receive(t, "the expiry sweep at the post batch", ready)
	defer sweep.Rollback(context.Background())
	logtest.AwaitLogged(t, w.logs, "the post batch refusing the sweep", "table=going_request_posts", "sqlstate=55P03")
	if sweepFirst {
		copiedProjectCommit(t, sweep)
	} else if err := testwait.Receive(t, "the sweep after the post batch's rollback", finished); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the post batch's successful retry", passed); err != nil {
		t.Fatalf("%v\n%s", err, w.logs.String())
	}
}

func copiedAwaitDatabaseBlock(ctx context.Context, database *store.Store, pid uint32, finished <-chan error) error {
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case err := <-finished:
			return fmt.Errorf("the writer ended before its required lock wait: %v", err)
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&waiting); err != nil {
			return err
		}
		if waiting {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		}
	}
}

func testCopiedProjectIsolationMatrix(t *testing.T) {
	t.Run("the_source_refusals", testCopiedProjectSnapshotWrites)
	for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(level), func(t *testing.T) {
			t.Parallel()
			t.Run("an_insert_cascade_on_a_changed_child", func(t *testing.T) {
				testCopiedInsertAfterChangedChild(t, level)
			})
			for _, table := range copiedProjectSources {
				for _, operation := range []string{"update", "delete", "truncate"} {
					t.Run(table+"/"+operation+"/read_committed_retry", func(t *testing.T) {
						t.Parallel()
						var outcomes []string
						for _, head := range []bool{false, true} {
							database := openRuleProjectBase(t)
							if head {
								database = storetest.Open(t)
							}
							prepareCopiedSource(t, database, table)
							clearCopiedSourceChildren(t, database, table)
							w := newRuleProjectFillWorld(t, database)
							sql := copiedSourceUpdate(table)
							switch operation {
							case "delete":
								sql = "delete from " + pgx.Identifier{table}.Sanitize() + " where " + copiedSourcePredicate(table)
							case "truncate":
								sql = "truncate " + pgx.Identifier{table}.Sanitize() + " cascade"
							}
							snapshotSQL := "select coalesce(jsonb_agg(to_jsonb(s) order by to_jsonb(s)::text), '[]'::jsonb)::text from " + pgx.Identifier{table}.Sanitize() + " s"
							before := w.text(snapshotSQL)
							if before == "[]" {
								t.Fatal("the isolation fixture has no source row to change")
							}
							if head {
								tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
								if err != nil {
									t.Fatal(err)
								}
								_, err = tx.Exec(t.Context(), sql)
								if copiedProjectSQLState(err) != "40001" {
									tx.Rollback(context.Background())
									t.Fatalf("%s at %s: %v", sql, level, err)
								}
								if err := tx.Rollback(t.Context()); err != nil {
									t.Fatal(err)
								}
								if after := w.text(snapshotSQL); after != before {
									t.Fatalf("a refused %s changed its source rows", sql)
								}
							}
							tx := copiedProjectTx(t, database)
							err := copiedStatementThenCommit(t.Context(), tx, sql)
							outcomes = append(outcomes, copiedProjectSQLFailure(err))
						}
						if outcomes[0] != "" || outcomes[1] != "" {
							t.Fatalf("base/head READ COMMITTED retries = %v", outcomes)
						}
					})
				}
			}
			t.Run("an_unfollowed_route_update", func(t *testing.T) {
				w := copiedSourceWorld(t)
				tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				_, err = tx.Exec(t.Context(), `update issues set route = 'session:changed' where key = 'ACME-1'`)
				if err != nil {
					tx.Rollback(context.Background())
					t.Fatalf("route update: %v", err)
				}
				copiedProjectCommit(t, tx)
				if got := w.text(`select route from issues where key = 'ACME-1'`); got != "session:changed" {
					t.Fatal(got)
				}
			})
			for _, shape := range []string{"first_block", "another_documents_block", "a_block_committed_after_the_snapshot"} {
				t.Run(shape, func(t *testing.T) {
					w := copiedAddressWorld(t, storetest.Open(t))
					w.exec(`insert into artifacts (id, project_key, slug, name, kind, created_by)
						values ('00000000-0000-4000-8000-000000000164', 'BETA', 'third', 'Third', 'doc', '{}')`)
					tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(context.Background())
					copiedProjectExec(t, tx, `select count(*) from document_blocks`)
					address := "BETA/third#b"
					if shape == "another_documents_block" {
						address = copiedBlockAddress
					}
					if shape == "a_block_committed_after_the_snapshot" {
						w.exec(copiedInsertBlockSQL(), copiedSecondDocument, "b", address)
					}
					_, err = tx.Exec(t.Context(), copiedInsertBlockSQL(), "00000000-0000-4000-8000-000000000164", "b", address)
					if copiedProjectSQLState(err) != "40001" {
						t.Fatalf("a %s insert at %s: %v", shape, level, err)
					}
					tx.Rollback(t.Context())
					if w.number(`select count(*) from document_blocks where artifact_id = '00000000-0000-4000-8000-000000000164'`) != 0 {
						t.Fatal("the refused block insert left a row")
					}
					w.exec(copiedInsertBlockSQL(), "00000000-0000-4000-8000-000000000164", "b", address)
				})
			}
			for _, table := range copiedProjectSources {
				if table == "workflow_nodes" || table == "workflow_tuples" || table == "document_blocks" {
					continue
				}
				t.Run(table+"/source_insert", func(t *testing.T) {
					database := storetest.Open(t)
					prepareCopiedSource(t, database, table)
					tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(context.Background())
					copiedProjectExec(t, tx, copiedSourceInsertSQL(table, false))
					copiedProjectCommit(t, tx)
				})
			}
			t.Run("a_workflow_state_update_and_delete", func(t *testing.T) {
				for _, sql := range []string{
					`update workflow_nodes set state = 'gone' where id = 'fixture-step'`,
					`delete from workflow_nodes where id = 'fixture-step'`,
					`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
						values ('step', 'fixture-step', 'state', 'value', 'live', now(), '{}', 0)`,
				} {
					database := storetest.Open(t)
					prepareCopiedSource(t, database, "workflow_nodes")
					tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
					if err != nil {
						t.Fatal(err)
					}
					_, err = tx.Exec(t.Context(), sql)
					if copiedProjectSQLState(err) != "40001" {
						tx.Rollback(context.Background())
						t.Fatalf("workflow write %s: %v", sql, err)
					}
					tx.Rollback(t.Context())
					copiedProjectExec(t, database.Pool, sql)
				}
			})
			t.Run("a_deleted_source_refuses_its_snapshot_child", func(t *testing.T) {
				w := copiedSourceWorld(t)
				w.issue("ACME-3", "ACME", 3)
				tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				copiedProjectExec(t, tx, `select from issues where key = 'ACME-3'`)
				w.exec(`delete from issues where key = 'ACME-3'`)
				_, err = tx.Exec(t.Context(), copiedRefInsert, "issue", "ACME-3")
				if copiedProjectSQLState(err) != "40001" {
					t.Fatalf("the child read a source deleted after its snapshot: %v", err)
				}
				tx.Rollback(t.Context())
				w.exec(copiedRefInsert, "issue", "ACME-3")
				if got := w.text(copiedReferenceCopy); got != "" {
					t.Fatalf("the READ COMMITTED retry copied a deleted source: %q", got)
				}
			})
			t.Run("an_issue_insert_fills_workflow_dependents", func(t *testing.T) {
				w := copiedSourceWorld(t)
				w.exec(`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ('step', 'before-issue', 'step', 'project', 'live', '{}', now(), '{}', 0)`)
				w.exec(`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('step', 'before-issue', 'part_of', 'issue', 'ACME-3', now(), '{}', 0)`)
				tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				copiedProjectExec(t, tx, `insert into issues (key, project_key, number, title, created_by, rank)
					values ('ACME-3', 'ACME', 3, 'Late workflow owner', '{}', 'a0003')`)
				if got := copiedProjectValue(t, tx, `select rule_project from workflow_nodes where id = 'before-issue'`); got != "ACME" {
					t.Fatalf("the insert left its workflow node at %q", got)
				}
				if got := copiedProjectValue(t, tx, `select from_rule_project from workflow_tuples where from_id = 'before-issue'`); got != "ACME" {
					t.Fatalf("the insert left its workflow tuple at %q", got)
				}
				copiedProjectExec(t, tx, `savepoint ordinary_write`)
				_, err = tx.Exec(t.Context(), `update workflow_nodes set state = 'gone' where id = 'before-issue'`)
				if copiedProjectSQLState(err) != "40001" {
					t.Fatalf("ordinary workflow write after the issue's cascade: %v", err)
				}
				copiedProjectExec(t, tx, `rollback to savepoint ordinary_write`)
				copiedProjectCommit(t, tx)
			})
			t.Run("a_project_insert_preserves_the_requests_own_project", func(t *testing.T) {
				w := copiedSourceWorld(t)
				w.exec(`insert into going_requests (id, project, words, author, ends_at)
					values ('00000000-0000-4000-8000-000000000165', 'LATE', 'Before the project row', '{}', now() + interval '1 hour')`)
				w.exec(`insert into going_events (request_id, sequence, name, data)
					values ('00000000-0000-4000-8000-000000000165', 1, 'fixture', '{}')`)
				tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				copiedProjectExec(t, tx, `insert into projects (key, name, default_assignee) values ('LATE', 'Late', 'owner@example.com')`)
				copiedProjectCommit(t, tx)
				if got := w.text(`select rule_project from going_events where request_id = '00000000-0000-4000-8000-000000000165'`); got != "LATE" {
					t.Fatalf("the event lost its request's own project: %q", got)
				}
			})
			t.Run("a_graphstore_fill_keeps_a_late_tuple_empty", func(t *testing.T) {
				w := copiedSourceWorld(t)
				copiedProjectNode(t, w, graphstore.IssueNode("ACME-3", "", copiedProjectActor, time.Now().UTC()))
				holder := copiedProjectTx(t, w.database)
				defer holder.Rollback(context.Background())
				copiedProjectExec(t, holder, `select from graph_nodes where kind = 'issue' and id = 'ACME-3' for no key update`)
				fill, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				defer fill.Rollback(context.Background())
				copiedProjectExec(t, fill, `select from graph_nodes where kind = 'issue' and id = 'ACME-3'`)
				finished := make(chan error, 1)
				go func() {
					_, err := graphstore.FillScopes(t.Context(), fill, []graphstore.Scope{{Kind: "issue", ID: "ACME-3", Project: "ACME"}})
					if err == nil {
						err = fill.Commit(t.Context())
					}
					finished <- err
				}()
				if err, early := storetest.WaitForQueuedBehind(t, holder, fill.Conn().PgConn().PID(), finished); early {
					t.Fatalf("the node fill did not wait for its source row: %v", err)
				}
				seq := copiedProjectTuple(t, w, "issue", "ACME-3", "value", "literal")
				copiedProjectCommit(t, holder)
				if err := testwait.Receive(t, "the higher-isolation graphstore fill", finished); err != nil {
					t.Fatal(err)
				}
				if got := w.text(`select from_rule_project from graph_tuples where seq = $1`, seq); got != "" {
					t.Fatalf("the late tuple did not retain its permitted empty copy: %q", got)
				}
				w.run(w.fill(7))
				if got := w.text(`select from_rule_project from graph_tuples where seq = $1`, seq); got != "ACME" {
					t.Fatalf("the next pass left the late tuple at %q", got)
				}
			})
		})
	}
}

func testCopiedBlockNodeFillRace(t *testing.T) {
	t.Parallel()
	for _, nodeFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("node_first_%t", nodeFirst), func(t *testing.T) {
			t.Parallel()
			w := newRuleProjectFillWorld(t, storetest.Open(t))
			w.project("ACME")
			const id = "00000000-0000-4000-8000-000000000169"
			const address = "comment/" + id + "#b"
			node, _ := graphstore.CommentFacts(nil, id, copiedProjectActor, time.Now().UTC(), graphstore.NoEvent, "", "", "", nil)
			copiedProjectNode(t, w, node)
			w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				values ('comment_block', $1, 'block', 'project', 'live', '{}', '2026-01-01', '{}', 0)`, address)
			fill, tuple := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
			defer fill.Rollback(context.Background())
			defer tuple.Rollback(context.Background())
			insert := func() (int64, error) {
				var seq int64
				err := tuple.QueryRow(t.Context(), `insert into graph_tuples
					(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
					values ('comment_block', $1, 'mentions', 'value', 'literal', now(), '{}', 0, true) returning seq`, address).Scan(&seq)
				return seq, err
			}
			scopes := []graphstore.Scope{{Kind: "comment", ID: id, Project: "ACME"}}
			var seq int64
			if nodeFirst {
				if _, err := graphstore.FillScopes(t.Context(), fill, scopes); err != nil {
					t.Fatal(err)
				}
				var err error
				if seq, err = insert(); err != nil {
					t.Fatal(err)
				}
				copiedProjectCommit(t, tuple)
				copiedProjectCommit(t, fill)
				if got := w.text(`select from_rule_project from graph_tuples where seq = $1`, seq); got != "" {
					t.Fatalf("the tuple did not skip its held owner: %q", got)
				}
			} else {
				var err error
				if seq, err = insert(); err != nil {
					t.Fatal(err)
				}
				finished := make(chan error, 1)
				go func() {
					_, err := graphstore.FillScopes(t.Context(), fill, scopes)
					if err == nil {
						err = fill.Commit(t.Context())
					}
					finished <- err
				}()
				if err, early := storetest.WaitForQueuedBehind(t, tuple, fill.Conn().PgConn().PID(), finished); early {
					t.Fatalf("the item-owner fill did not wait for the tuple: %v", err)
				}
				copiedProjectCommit(t, tuple)
				if err := testwait.Receive(t, "the item-owner fill after the tuple committed", finished); err != nil {
					t.Fatal(err)
				}
				if got := w.text(`select from_rule_project from graph_tuples where seq = $1`, seq); got != "ACME" {
					t.Fatalf("the owner fill did not repair the item-block tuple before any pass: %q", got)
				}
			}
			if got := w.text(`select rule_project from graph_nodes where kind = 'comment_block' and id = $1`, address); got != "ACME" {
				t.Fatalf("the scope fill left the stored item-block node at %q", got)
			}
			w.run(w.fill(7))
			if got := w.text(`select from_rule_project from graph_tuples where seq = $1`, seq); got != "ACME" {
				t.Fatalf("the next pass left the item-block tuple at %q", got)
			}
		})
	}
}

func testCopiedInsertAfterChangedChild(t *testing.T, level pgx.TxIsoLevel) {
	t.Helper()
	const insert = `insert into issues (key, project_key, number, title, created_by, rank)
		values ('ACME-3', 'ACME', 3, 'A late source', '{}', 'a0003')`
	for _, head := range []bool{false, true} {
		database := openRuleProjectBase(t)
		if head {
			database = storetest.Open(t)
		}
		seedCopiedProjectOwners(t, database)
		w := newRuleProjectFillWorld(t, database)
		w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('other', 'changed-child', 'issue', 'ACME-3')`)
		tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		copiedProjectExec(t, tx, `select from refs where from_id = 'changed-child'`)
		w.exec(`update refs set excerpt_text = 'A newer excerpt' where from_id = 'changed-child'`)
		_, err = tx.Exec(t.Context(), insert)
		want := ""
		if head {
			want = "40001"
		}
		if copiedProjectSQLState(err) != want {
			t.Fatalf("head=%t isolation=%s: %v, want SQLSTATE %q", head, level, err, want)
		}
		if head {
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if w.number(`select count(*) from issues where key = 'ACME-3'`) != 0 {
				t.Fatal("the refused insert left its source row")
			}
			w.exec(insert)
			if got := w.text(`select to_rule_project from refs where from_id = 'changed-child'`); got != "ACME" {
				t.Fatalf("the READ COMMITTED retry left the child at %q", got)
			}
		} else {
			copiedProjectCommit(t, tx)
		}
		if got := w.text(`select excerpt_text from refs where from_id = 'changed-child'`); got != "A newer excerpt" {
			t.Fatalf("the source insert changed the concurrent excerpt: %q", got)
		}
	}
}

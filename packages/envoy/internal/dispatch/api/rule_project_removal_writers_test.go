package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func copiedWaitForPID(t *testing.T, database *store.Store, waiter, holder uint32, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, "the named request backend to queue behind its holder", func() (bool, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("the request answered before its observed wait: %d %s", answer.Code, answer.Body.String())
		default:
		}
		var queued bool
		if err := database.Pool.QueryRow(t.Context(), `select $2::integer = any(pg_blocking_pids($1::integer))`, waiter, holder).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return queued, queued
	})
}

func testCopiedProjectRemovalSearchFill(t *testing.T) {
	t.Parallel()
	for _, removalFirst := range []bool{false, true} {
		for _, writing := range []bool{false, true} {
			t.Run(fmt.Sprintf("removal_first_%t/writing_%t", removalFirst, writing), func(t *testing.T) {
				t.Parallel()
				handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
				issue := createInteractionIssue(t, handler, "ACME", "A removed search document", "# Spec\n")
				document := emptyDocument(t, handler, issue.Key, "Empty notes")
				w := newRuleProjectFillWorld(t, database)
				if !writing {
					w.register("00000000-0000-4000-8000-000000000093", 0, 0)
				}
				w.exec(`delete from document_search where artifact_id = $1::uuid`, document.ID)
				w.exec(`update document_search_backfill set artifact_id = '00000000-0000-0000-0000-000000000000', done = false`)
				gate := storetest.NewStatementGate()
				reached, release := make(chan struct{}), make(chan struct{})
				defer func() {
					select {
					case <-release:
					default:
						close(release)
					}
				}()
				gate.Arm(func(data pgx.TraceQueryStartData) bool {
					if removalFirst {
						return strings.Contains(data.SQL, "delete from artifact_versions")
					}
					return strings.Contains(data.SQL, "insert into document_search")
				}, func(ctx context.Context, _ *pgx.Conn) {
					close(reached)
					select {
					case <-release:
					case <-ctx.Done():
					}
				})
				var removalPID, fillPID uint32
				var filling *store.Store
				if removalFirst {
					deps.System = &store.Store{Pool: storetest.Traced(t, database.Pool, gate, nil)}
					handler, removalPID = oneConnectionHandler(t, deps)
					filling = storetest.SingleConnection(t, database)
				} else {
					handler, removalPID = oneConnectionHandler(t, deps)
					filling = storetest.Reopened(t, database, func(config *pgxpool.Config) {
						config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
						config.ConnConfig.Tracer = gate
					})
				}
				if err := filling.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&fillPID); err != nil {
					t.Fatal(err)
				}
				removed, filled := make(chan *httptest.ResponseRecorder, 1), make(chan error, 1)
				remove := func() { removed <- removeDocument(t, handler, document.ID) }
				fill := func() { _, err := filling.FillDocumentSearch(t.Context()); filled <- err }
				if removalFirst {
					go remove()
				} else {
					go fill()
				}
				testwait.Receive(t, "the first writer to hold its room before writing", reached)
				if removalFirst {
					go fill()
					testwait.Until(t, "the fill backend to wait for the removal's room lock", func() (bool, bool) {
						select {
						case err := <-filled:
							t.Fatalf("the fill ended before its room wait: %v", err)
						default:
						}
						var queued bool
						if err := database.Pool.QueryRow(t.Context(), `select $2::integer = any(pg_blocking_pids($1::integer))`, fillPID, removalPID).Scan(&queued); err != nil {
							t.Fatal(err)
						}
						return queued, queued
					})
				} else {
					go remove()
					copiedWaitForPID(t, database, removalPID, fillPID, removed)
				}
				close(release)
				answer := testwait.Receive(t, "the document removal", removed)
				if answer.Code != http.StatusNoContent || answer.Body.Len() != 0 {
					t.Fatalf("remove: %d %s", answer.Code, answer.Body.String())
				}
				if err := testwait.Receive(t, "the search fill", filled); err != nil {
					t.Fatal(err)
				}
				assertNoRowNamesTheDocument(t, database, document.ID)
			})
		}
	}
}

type copiedRemovalSnapshot struct{ table, columns, rows string }

func copiedRemovalSnapshotOf(t *testing.T, database *store.Store, table string) copiedRemovalSnapshot {
	t.Helper()
	var columns, rows string
	if err := database.Pool.QueryRow(t.Context(), `select string_agg(quote_ident(attname), ', ' order by attnum) from pg_attribute
		where attrelid = $1::regclass and attnum > 0 and not attisdropped and attgenerated = ''`, table).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(r)), '[]'::jsonb)::text from `+pgx.Identifier{table}.Sanitize()+` r`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return copiedRemovalSnapshot{table, columns, rows}
}

func testCopiedProjectRemovalRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	handler, _, deps := newTestServer(t, testServerOptions{store: database, identity: headerIdentity(database), settle: pastTheRun})
	visible := createInteractionIssue(t, handler, "ACME", "The removable document", "# Spec\n")
	hidden := createInteractionIssue(t, handler, "BETA", "The hidden target", "# Hidden\n")
	document := emptyDocument(t, handler, visible.Key, "Empty notes")
	other := emptyDocument(t, handler, visible.Key, "Other notes")
	makeRLSPrivate(t, database, deps.Events, "ACME")
	makeRLSPrivate(t, database, deps.Events, "BETA")
	listOnProject(t, database, "ACME", "person", "bob")
	w := newRuleProjectFillWorld(t, database)
	w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', $2)`, document.ID, hidden.Key)
	w.exec(`insert into doc_snapshots (artifact_id, name, version, state) values ($1::uuid, 'copy', 0, decode('0000','hex'))`, document.ID)
	w.exec(`insert into doc_checkpoints (artifact_id, ceiling, state) values ($1::uuid, 0, decode('0000','hex'))`, document.ID)
	w.exec(`insert into doc_compaction_owed (artifact_id) values ($1::uuid) on conflict do nothing`, document.ID)
	w.exec(`insert into document_search (artifact_id, number, created_at, search) values ($1::uuid, 1, '2026-01-01', ''::tsvector) on conflict do nothing`, document.ID)
	queue := w.number(`insert into search_term_queue (kind, issue_key, artifact_id) values ('document', $1, $2::uuid) returning id`, hidden.Key, document.ID)
	w.exec(`insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through)
		values ('bob', '00000000-0000-4000-8000-000000000094', 'comment', 'ACME', $1, $2::uuid, '2026-01-01'),
		       ('alice', '00000000-0000-4000-8000-000000000095', 'comment', 'ACME', $1, $2::uuid, '2026-01-01')`, visible.Key, document.ID)
	w.exec(`insert into reference_excerpt_backoff (artifact_id, version, attempts, next_attempt_at) values ($1::uuid, 1, 1, '2026-01-01') on conflict do nothing`, document.ID)
	w.exec(`insert into reference_excerpt_freshness (artifact_id, version) values ($1::uuid, 1) on conflict do nothing`, document.ID)
	w.exec(`insert into reference_excerpt_owed (artifact_id, version) values ($1::uuid, 1) on conflict do nothing`, document.ID)
	queues := []string{"refs_grammar_owed", "refs_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed"}
	for _, table := range queues {
		w.exec(`insert into `+pgx.Identifier{table}.Sanitize()+` (kind, id, enqueued_at) values ('artifact', $1::uuid, '2026-01-01') on conflict do nothing`, document.ID)
	}
	tables := []string{"people", "projects", "issues", "artifacts", "project_access", "graph_nodes", "artifact_versions", "doc_updates", "doc_snapshots", "doc_checkpoints", "document_search", "doc_compaction_owed", "search_term_queue", "user_threads", "refs", "reference_excerpt_backoff", "reference_excerpt_freshness", "reference_excerpt_owed"}
	tables = append(tables, queues...)
	var snapshots []copiedRemovalSnapshot
	for _, table := range tables {
		snapshots = append(snapshots, copiedRemovalSnapshotOf(t, database, table))
	}
	for _, clear := range artifactRemovalClears(model.Artifact{ID: document.ID}) {
		for _, deleted := range projectDelete.FindAllStringSubmatch(clear.statement, -1) {
			table := deleted[1]
			listed := false
			for _, snapshot := range snapshots {
				listed = listed || snapshot.table == table
			}
			if !listed {
				t.Fatalf("the removal clears %s, which the behavioral fixture does not capture", table)
			}
			if count := w.number(`select count(*) from `+pgx.Identifier{table}.Sanitize()+` where artifact_id = $1::uuid`, document.ID); count == 0 {
				t.Fatalf("the fixture seeded no removed-document row of %s", table)
			}
		}
	}
	filled := storetest.Filled{Key: t.Name() + " seed", Fill: func(ctx context.Context, target *store.Store) error {
		return pgx.BeginFunc(ctx, target.Pool, func(tx pgx.Tx) error {
			for _, snapshot := range snapshots {
				name := pgx.Identifier{snapshot.table}.Sanitize()
				if snapshot.table == "graph_nodes" {
					if _, err := tx.Exec(ctx, `insert into `+name+` (`+snapshot.columns+`) select `+snapshot.columns+` from jsonb_populate_recordset(null::`+name+`, $1::jsonb) on conflict do nothing`, snapshot.rows); err != nil {
						return fmt.Errorf("copy graph nodes: %w", err)
					}
					continue
				}
				if _, err := tx.Exec(ctx, `delete from `+name); err != nil {
					return fmt.Errorf("clear %s: %w", snapshot.table, err)
				}
				if _, err := tx.Exec(ctx, `insert into `+name+` (`+snapshot.columns+`) select `+snapshot.columns+` from jsonb_populate_recordset(null::`+name+`, $1::jsonb)`, snapshot.rows); err != nil {
					return fmt.Errorf("copy %s: %w", snapshot.table, err)
				}
			}
			_, err := tx.Exec(ctx, `select setval(pg_get_serial_sequence('search_term_queue', 'id'), coalesce((select max(id) from search_term_queue), 0)+1, false)`)
			return err
		})
	}}
	for _, move := range []string{"none", "issue_key", "artifact_id"} {
		t.Run(move, func(t *testing.T) {
			t.Parallel()
			type outcome struct {
				status int
				body   string
				rows   map[string]string
			}
			drive := func(writing bool) outcome {
				clone := storetest.OpenFilled(t, filled)
				handler, _, deps := newTestServer(t, testServerOptions{store: clone, identity: headerIdentity(clone), settle: pastTheRun})
				world := newRuleProjectFillWorld(t, clone)
				if !writing {
					world.register("00000000-0000-4000-8000-000000000096", 0, 0)
				}
				var answer *httptest.ResponseRecorder
				if move == "none" {
					answer = dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "bob")
				} else {
					world.exec(`update search_term_queue set issue_key = $2 where id = $1`, queue, visible.Key)
					holder := copiedProjectTx(t, clone)
					defer holder.Rollback(context.Background())
					if move == "issue_key" {
						copiedProjectExec(t, holder, `update search_term_queue set issue_key = $2 where id = $1`, queue, hidden.Key)
					} else {
						copiedProjectExec(t, holder, `update search_term_queue set artifact_id = $2::uuid where id = $1`, queue, other.ID)
					}
					var pid uint32
					handler, pid = oneConnectionHandler(t, deps)
					answered := make(chan *httptest.ResponseRecorder, 1)
					go func() {
						answered <- dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "bob")
					}()
					if got, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
						t.Fatalf("removal never rechecked the moved queue row: %d %s", got.Code, got.Body.String())
					}
					copiedProjectCommit(t, holder)
					answer = testwait.Receive(t, "the removal after the queue row moves", answered)
				}
				if answer.Code != http.StatusNoContent {
					t.Fatalf("remove with writing=%t: %d %s", writing, answer.Code, answer.Body.String())
				}
				left := map[string]string{}
				for _, snapshot := range snapshots[6:] {
					name := pgx.Identifier{snapshot.table}.Sanitize()
					var rows string
					if err := clone.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(value order by value::text), '[]'::jsonb)::text
						from (select to_jsonb(r) - public.dispatch_rule_project_columns($1) as value from `+name+` r) kept`, snapshot.table).Scan(&rows); err != nil {
						t.Fatal(err)
					}
					left[snapshot.table] = rows
				}
				return outcome{answer.Code, answer.Body.String(), left}
			}
			base, head := drive(false), drive(true)
			if base.status != head.status || base.body != head.body {
				t.Fatalf("base answer=%d %q head=%d %q", base.status, base.body, head.status, head.body)
			}
			for table, rows := range base.rows {
				if head.rows[table] != rows {
					t.Errorf("%s base rows=%s head rows=%s", table, rows, head.rows[table])
				}
			}
		})
	}
}

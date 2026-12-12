package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func testCopiedProjectOneStatement(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"project document", "session document", "renamed document"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			for _, writing := range []bool{false, true} {
				t.Run(fmt.Sprint(writing), func(t *testing.T) {
					w := copiedSourceWorld(t)
					if !writing {
						w.register("00000000-0000-4000-8000-000000000131", 0, 0)
					}
					request, err := store.OpenRequestPool(t.Context(), w.database.Pool)
					if err != nil {
						t.Fatal(err)
					}
					testcleanup.Add(t, request.Close)
					viewer := model.Viewer{Sees: []string{"ACME"}, Session: "session-acme"}
					ctx := store.WithViewer(t.Context(), viewer)
					tx, err := request.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(context.Background())
					var sql string
					switch kind {
					case "project document":
						sql = `with made as (insert into artifacts(id,project_key,slug,name,kind,created_by) values ('00000000-0000-4000-8000-000000000132','ACME','together','Together','doc','{}') returning id)
				insert into document_blocks(artifact_id,block_id,node_id,type,text_sha256,excerpt,changed_version,changed_at)
				select id,'b','ACME/together#b','paragraph','sum','A child',1,'2026-01-01' from made`
					case "session document":
						sql = `with made as (insert into artifacts(id,session_id,slug,name,kind,created_by) values ('00000000-0000-4000-8000-000000000132','session-acme','together','Together','doc','{}') returning id)
				insert into document_blocks(artifact_id,block_id,node_id,type,text_sha256,excerpt,changed_version,changed_at)
				select id,'b','agent/session-acme/together#b','paragraph','sum','A child',1,'2026-01-01' from made`
					case "renamed document":
						sql = `with renamed as (update artifacts set slug='renamed' where id='` + copiedWriterDocument + `' returning ref_key)
				insert into refs(from_kind,from_id,to_kind,to_id) select 'artifact','` + copiedWriterDocument + `','artifact',ref_key from renamed`
					}
					_, err = tx.Exec(ctx, sql)
					want := "42501"
					if writing && kind != "session document" {
						want = ""
					}
					if copiedProjectSQLState(err) != want {
						t.Fatalf("%s writing=%t: %v, want SQLSTATE %q", kind, writing, err, want)
					}
					if err == nil {
						copiedProjectCommit(t, tx)
					} else {
						if err := tx.Rollback(ctx); err != nil {
							t.Fatal(err)
						}
					}
					if kind == "project document" && writing {
						if got := w.text(`select rule_project from document_blocks where artifact_id='00000000-0000-4000-8000-000000000132'`); got != "ACME" {
							t.Fatalf("same-statement child copy=%q", got)
						}
					}
				})
			}
		})
	}
}

func testCopiedProjectRequestArms(t *testing.T) {
	t.Parallel()
	var outcomes []string
	for _, writing := range []bool{false, true} {
		w := newRuleProjectFillWorld(t, storetest.Open(t))
		if !writing {
			w.register("00000000-0000-4000-8000-000000000133", 0, 0)
		}
		request, err := store.OpenRequestPool(t.Context(), w.database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, request.Close)
		ctx := store.WithViewer(t.Context(), model.Viewer{Session: "session-acme"})
		node := graphstore.SessionNode("session-acme", copiedProjectActor, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), graphstore.NoEvent)
		arms, args, err := graphstore.WriteArms(1, []graphstore.Node{node}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := request.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		_, err = tx.Exec(ctx, `with `+arms+` select 1`, args...)
		if err != nil {
			t.Fatal(err)
		}
		var role string
		if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole {
			t.Fatalf("request arm ran as %q", role)
		}
		copiedProjectCommit(t, tx)
		outcomes = append(outcomes, w.text(`select jsonb_build_array(kind,id,supertag,visibility,state,attributes,project_key,parties)::text from graph_nodes where kind='session' and id='session-acme'`))
	}
	if outcomes[0] != outcomes[1] {
		t.Fatalf("request-role arms differ: %s / %s", outcomes[0], outcomes[1])
	}
}

func testCopiedProjectSnapshotWrites(t *testing.T) {
	t.Parallel()
	for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(level), func(t *testing.T) {
			t.Parallel()
			for _, table := range copiedProjectSources {
				t.Run(table, func(t *testing.T) {
					database := storetest.Open(t)
					prepareCopiedSource(t, database, table)
					for _, operation := range []string{"update", "delete", "truncate"} {
						t.Run(operation, func(t *testing.T) {
							sql := copiedSourceUpdate(table)
							if operation == "delete" {
								sql = `delete from ` + pgx.Identifier{table}.Sanitize() + ` where ` + copiedSourcePredicate(table)
							}
							if operation == "truncate" {
								sql = `truncate table ` + pgx.Identifier{table}.Sanitize() + ` cascade`
							}
							tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
							if err != nil {
								t.Fatal(err)
							}
							_, err = tx.Exec(t.Context(), sql)
							if copiedProjectSQLState(err) != "40001" {
								tx.Rollback(context.Background())
								t.Fatalf("%s %s at %s: %v", operation, table, level, err)
							}
							if err := tx.Rollback(t.Context()); err != nil {
								t.Fatal(err)
							}
						})
					}
				})
			}
			t.Run("a_block_insert_is_refused", func(t *testing.T) {
				w := copiedSourceWorld(t)
				tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				_, err = tx.Exec(t.Context(), copiedBlockUpsert(t), copiedBlockArguments()...)
				if copiedProjectSQLState(err) != "40001" {
					t.Fatalf("block upsert at %s: %v", level, err)
				}
			})
			t.Run("a_changed_source_row_refuses_its_snapshot_child", func(t *testing.T) {
				w := copiedSourceWorld(t)
				tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				copiedProjectExec(t, tx, `select 1 from issues where key='ACME-1'`)
				w.exec(`update issues set route='session:acme' where key='ACME-1'`)
				_, err = tx.Exec(t.Context(), copiedRefInsert, "issue", "ACME-1")
				if copiedProjectSQLState(err) != "40001" {
					t.Fatalf("child after an unfollowed route change: %v", err)
				}
				if err := tx.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				w.exec(copiedRefInsert, "issue", "ACME-1")
				if got := w.text(copiedReferenceCopy); got != "ACME" {
					t.Fatalf("read-committed retry copy=%q", got)
				}
			})
			t.Run("an_issue_delete_refuses_before_its_foreign_key", func(t *testing.T) {
				w := copiedSourceWorld(t)
				tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				_, err = tx.Exec(t.Context(), `delete from issues where key='ACME-1'`)
				if copiedProjectSQLState(err) != "40001" {
					tx.Rollback(context.Background())
					t.Fatalf("snapshot delete: %v", err)
				}
				tx.Rollback(t.Context())
				tx = copiedProjectTx(t, w.database)
				defer tx.Rollback(context.Background())
				_, err = tx.Exec(t.Context(), `delete from issues where key='ACME-1'`)
				if failure := copiedProjectSQLFailure(err); failure != "23503/artifacts_issue_key_fkey" {
					t.Fatalf("read-committed retry=%q", failure)
				}
			})
			t.Run("a_source_insert_can_fail_on_a_changed_dependent", func(t *testing.T) {
				w := copiedSourceWorld(t)
				w.exec(copiedRefInsert, "issue", "ACME-3")
				tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				copiedProjectExec(t, tx, `select 1 from refs where from_id=$1`, copiedRaceReferenceSource)
				w.exec(`update refs set excerpt_text='changed' where from_id=$1`, copiedRaceReferenceSource)
				const insert = `insert into issues(key,project_key,number,title,created_by,rank) values ('ACME-3','ACME',3,'Later','{}','a0003')`
				_, err = tx.Exec(t.Context(), insert)
				if copiedProjectSQLState(err) != "40001" {
					t.Fatalf("source cascade over a newer child: %v", err)
				}
				tx.Rollback(t.Context())
				w.exec(insert)
				if got := w.text(copiedReferenceCopy); got != "ACME" {
					t.Fatalf("source retry copy=%q", got)
				}
			})
			testCopiedProjectSnapshotInserts(t, level)
		})
	}
}

func testCopiedProjectSnapshotInserts(t *testing.T, level pgx.TxIsoLevel) {
	t.Run("a_head_upsert_checks_only_its_update_arm", func(t *testing.T) {
		w := copiedSourceWorld(t)
		w.exec(`insert into pull_request_heads(repo,number,head_sha,state,issue_key) values ('acme/widgets',1,'abc','open','ACME-1')`)
		tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(t.Context(), `insert into pull_request_heads(repo,number,head_sha,state,issue_key) values ('acme/widgets',2,'def','open','ACME-1') on conflict(repo,number) do update set issue_key=excluded.issue_key`)
		if err != nil {
			tx.Rollback(context.Background())
			t.Fatal(err)
		}
		copiedProjectCommit(t, tx)
		tx, err = w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		_, err = tx.Exec(t.Context(), `insert into pull_request_heads(repo,number,head_sha,state,issue_key) values ('acme/widgets',1,'abc','open','BETA-1') on conflict(repo,number) do update set issue_key=excluded.issue_key`)
		if copiedProjectSQLState(err) != "40001" {
			t.Fatalf("changed head at %s: %v", level, err)
		}
	})
	t.Run("a_source_insert_fills_earlier_dependents", func(t *testing.T) {
		w := copiedSourceWorld(t)
		w.exec(copiedRefInsert, "issue", "ACME-3")
		tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		copiedProjectExec(t, tx, `insert into issues(key,project_key,number,title,created_by,rank) values ('ACME-3','ACME',3,'An inserted source','{}','a0003')`)
		copiedProjectCommit(t, tx)
		if got := w.text(copiedReferenceCopy); got != "ACME" {
			t.Fatalf("source insert's copy=%q", got)
		}
	})
}

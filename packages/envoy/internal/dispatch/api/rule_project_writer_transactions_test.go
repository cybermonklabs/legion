package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const copiedWriterDocument = "00000000-0000-4000-8000-000000000081"

func copiedBlockUpsert(t *testing.T) string {
	t.Helper()
	var found string
	for statement := range projectStatements(t, false) {
		if strings.HasSuffix(statement.Path, "/refs/blocks.go") && strings.Contains(statement.SQL, "insert into document_blocks (") {
			if found != "" && found != statement.SQL {
				t.Fatal("the block index holds two different document_blocks upserts")
			}
			found = statement.SQL
		}
	}
	if found == "" {
		t.Fatal("the source inventory found no production block upsert")
	}
	return found
}

func copiedBlockArguments() []any {
	return []any{copiedWriterDocument, []string{"b"}, []string{"paragraph"}, []string{"sum"}, []string{"excerpt"}, []int32{1},
		[]time.Time{time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}, refs.BlockNodeKind, refs.MaxBlockNodeBytes}
}

func seedCopiedBlockWriter(t *testing.T, database *store.Store, upsert string) *ruleProjectFillWorld {
	t.Helper()
	w := newRuleProjectFillWorld(t, database)
	w.project("ACME")
	w.issue("ACME-1", "ACME", 1)
	w.exec(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'ACME-1', 'ACME', 'notes', 'Notes', 'doc', '{}')`, copiedWriterDocument)
	w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ('block', 'ACME-1/notes#b', 'block', 'project', 'live', '{}', '2026-01-01', '{}', 0, 'ACME')`)
	w.exec(upsert, copiedBlockArguments()...)
	return w
}

func copiedBlockRows(w *ruleProjectFillWorld) string {
	return w.text(`select coalesce(jsonb_agg(to_jsonb(b) - 'rule_project' order by b.artifact_id, b.block_id), '[]'::jsonb)::text
		from document_blocks b where artifact_id = $1::uuid`, copiedWriterDocument)
}

func copiedStatementThenCommit(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func testRuleProjectWriterTransactions(t *testing.T) {
	t.Run("the_block_upsert_against_a_delete_of_its_source", func(t *testing.T) {
		t.Parallel()
		upsert := copiedBlockUpsert(t)
		for _, source := range []string{"document", "block"} {
			for _, upsertFirst := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/upsert_first_%t", source, upsertFirst), func(t *testing.T) {
					t.Parallel()
					type outcome struct{ first, second, rows string }
					drive := func(head bool) outcome {
						database := openRuleProjectBase(t)
						if head {
							database = storetest.Open(t)
						}
						w := seedCopiedBlockWriter(t, database, upsert)
						deletion := `delete from artifacts where id = $1::uuid`
						if source == "block" {
							deletion = `delete from document_blocks where artifact_id = $1::uuid and block_id = 'b'`
						}
						first, second := copiedProjectTx(t, database), copiedProjectTx(t, database)
						defer first.Rollback(context.Background())
						defer second.Rollback(context.Background())
						firstSQL, secondSQL := deletion, upsert
						firstArgs, secondArgs := []any{copiedWriterDocument}, copiedBlockArguments()
						if upsertFirst {
							firstSQL, secondSQL, firstArgs, secondArgs = secondSQL, firstSQL, secondArgs, firstArgs
						}
						copiedProjectExec(t, first, firstSQL, firstArgs...)
						finished := make(chan error, 1)
						pid := second.Conn().PgConn().PID()
						go func() { finished <- copiedStatementThenCommit(t.Context(), second, secondSQL, secondArgs...) }()
						if err, early := storetest.WaitForQueuedBehind(t, first, pid, finished); early {
							t.Fatalf("second statement did not wait for the first: %v", err)
						}
						firstErr := first.Commit(t.Context())
						secondErr := testwait.Receive(t, "the direct upsert/delete pair", finished)
						if strings.HasPrefix(copiedProjectSQLFailure(firstErr), "40P01/") || strings.HasPrefix(copiedProjectSQLFailure(secondErr), "40P01/") {
							t.Fatalf("direct statements deadlocked: %v / %v", firstErr, secondErr)
						}
						if head && w.number(`select count(*) from document_blocks where artifact_id = $1::uuid and rule_project is distinct from 'ACME'`, copiedWriterDocument) != 0 {
							t.Fatal("a surviving upserted block does not hold its document's project")
						}
						return outcome{copiedProjectSQLFailure(firstErr), copiedProjectSQLFailure(secondErr), copiedBlockRows(w)}
					}
					base, head := drive(false), drive(true)
					if base != head {
						t.Fatalf("base=%+v head=%+v", base, head)
					}
					if !upsertFirst && source == "document" && head.second != "23503/document_blocks_artifact_id_fkey" {
						t.Fatalf("upsert after the document's cascade = %q, want the base foreign-key refusal", head.second)
					}
				})
			}
		}
		t.Run("the_excepted_block_then_document_order", func(t *testing.T) {
			t.Parallel()
			for _, head := range []bool{false, true} {
				database := openRuleProjectBase(t)
				if head {
					database = storetest.Open(t)
				}
				seedCopiedBlockWriter(t, database, upsert)
				first, second := copiedProjectTx(t, database), copiedProjectTx(t, database)
				defer first.Rollback(context.Background())
				defer second.Rollback(context.Background())
				copiedProjectExec(t, first, `delete from document_blocks where artifact_id = $1::uuid and block_id = 'b'`, copiedWriterDocument)
				upserted := make(chan error, 1)
				pid := second.Conn().PgConn().PID()
				go func() { upserted <- copiedStatementThenCommit(t.Context(), second, upsert, copiedBlockArguments()...) }()
				if err, early := storetest.WaitForQueuedBehind(t, first, pid, upserted); early {
					t.Fatalf("upsert never waited for the block: %v", err)
				}
				deleted := make(chan error, 1)
				go func() {
					deleted <- copiedStatementThenCommit(t.Context(), first, `delete from artifacts where id = $1::uuid`, copiedWriterDocument)
				}()
				left, right := testwait.Receive(t, "the hand document delete", deleted), testwait.Receive(t, "the competing upsert", upserted)
				lstate, rstate := copiedProjectSQLFailure(left), copiedProjectSQLFailure(right)
				if !head {
					if lstate != "" || rstate != "23503/document_blocks_artifact_id_fkey" {
						t.Fatalf("base pair = %q / %q", lstate, rstate)
					}
				} else if (lstate == "40P01/") == (rstate == "40P01/") || (lstate != "" && lstate != "40P01/") || (rstate != "" && rstate != "40P01/") {
					t.Fatalf("head cycle = %q / %q, want exactly one victim and one completion", lstate, rstate)
				}
			}
		})
	})

	t.Run("a_write_retried_past_three_deadlocks", testCopiedProjectVersionRetries)
	t.Run("a_real_cycle_against_a_version_write", testCopiedProjectRealVersionCycle)
	t.Run("crossing_citations_with_block_deletes", testCopiedProjectCrossingVersions)
	t.Run("removal_against_the_search_fill", testCopiedProjectRemovalSearchFill)
	t.Run("a_refs_write_against_a_block_delete", testCopiedProjectOrderedReferences)
	testCopiedProjectSourceRaces(t)
}

func testCopiedProjectVersionRetries(t *testing.T) {
	t.Parallel()
	for _, writing := range []bool{true, false} {
		t.Run(fmt.Sprint(writing), func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createInteractionIssue(t, handler, "ACME", "A version retried", "# Before\n\nOld text.\n")
			handler, _ = oneConnectionHandler(t, deps)
			w := newRuleProjectFillWorld(t, database)
			if !writing {
				w.register("00000000-0000-4000-8000-000000000082", 0, 0)
			}
			w.exec(`create sequence version_retry_attempts`)
			w.exec(`create function version_retry_failure() returns trigger language plpgsql as $$
				begin
					if new.artifact_id = '` + issue.PrimaryArtifactID + `'::uuid and new.number > 1 and nextval('version_retry_attempts') <= 4 then
						raise exception 'the version must retry' using errcode = '40P01';
					end if;
					return new;
				end $$`)
			w.exec(`create trigger zz_version_retry_failure before insert on artifact_versions for each row execute function version_retry_failure()`)
			answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "replace", "find": "Old text.", "with": "Committed text."}},
			}, "alice")
			tries := w.number(`select last_value from version_retry_attempts`)
			if writing {
				if answer.Code != http.StatusOK || tries != 5 {
					t.Fatalf("answer=%d %s attempts=%d, want success on attempt 5", answer.Code, answer.Body.String(), tries)
				}
				if got := w.text(`select markdown from artifact_versions where artifact_id = $1::uuid order by number desc limit 1`, issue.PrimaryArtifactID); !strings.Contains(got, "Committed text.") {
					t.Fatalf("committed version = %q", got)
				}
				if count := w.number(`select count(*) from artifact_versions where artifact_id = $1::uuid and number > 1`, issue.PrimaryArtifactID); count != 1 {
					t.Fatalf("%d versions committed, want one", count)
				}
			} else if answer.Code != http.StatusInternalServerError || tries != 1 {
				t.Fatalf("off answer=%d %s attempts=%d, want the base's first deadlock", answer.Code, answer.Body.String(), tries)
			}
		})
	}
}

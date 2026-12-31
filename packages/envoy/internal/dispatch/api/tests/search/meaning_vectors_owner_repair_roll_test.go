//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMeaningVectorUnkeyedRepairBesideProductDeletesLeavesNoCopy(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"comment", "message", "document"} {
		for _, first := range []string{"repair", "delete"} {
			t.Run(kind+"/"+first+" first", func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
				issue := apitest.CreateInteractionIssue(t, handler, "ROLL", "Repair beside deletion", "A specification")
				var id, windowKind, owner, target string
				switch kind {
				case "comment":
					id = apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "A note"}, "alice")).ID
					windowKind, owner, target = "comment_block", "comment/"+id, "/api/v1/comments/"+id
				case "message":
					id = apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": "A message"}, "alice")).ID
					windowKind, owner, target = "message_block", "message/"+id, "/api/v1/messages/"+id
				case "document":
					id = apitest.EmptyDocument(t, handler, issue.Key, "Empty notes").ID
					windowKind, owner, target = "document_block", id, "/api/v1/artifacts/"+id
				}
				apitest.SeedExec(t, database, "remove the fixture's unembedded window", `delete from embeddings where kind = $1 and split_part(id, '#', 1) = $2`, windowKind, owner)
				apitest.SeedExec(t, database, "one source and its copy", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					values ($1, $2 || '#roll', 'text', 'h', 'h', array_fill(0.01::real, array[1536])::vector, 'first', now())`, windowKind, owner)
				barrier, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = barrier.Rollback(context.Background()) }()
				if _, err := barrier.Exec(ctx, `select pg_advisory_xact_lock(hashtext(current_database()), 9102)`); err != nil {
					t.Fatal(err)
				}
				if first == "repair" {
					var definition string
					if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_repair_owner(text,text)'::regprocedure)`).Scan(&definition); err != nil {
						t.Fatal(err)
					}
					const marker = "  delete from public.meaning_vectors v\n"
					if strings.Count(definition, marker) != 1 {
						t.Fatal("repair barrier marker missing or repeated")
					}
					apitest.SeedExec(t, database, "pause the old repair after its owner read", strings.Replace(definition, marker,
						"  perform set_config('lock_timeout', '0', true);\n  perform pg_advisory_xact_lock(hashtext(current_database()), 9102);\n"+marker, 1))
				} else {
					apitest.SeedExec(t, database, "pause the route after its sources were deleted", `create function public.pause_roll_delete() returns trigger language plpgsql as $$
						begin perform set_config('lock_timeout', '0', true); perform pg_advisory_xact_lock(hashtext(current_database()), 9102); return null; end $$;
						create trigger pause_roll_delete after delete on embeddings for each statement execute function public.pause_roll_delete()`)
				}
				repair := make(chan error, 1)
				deleted := make(chan int, 1)
				runRepair := func() {
					_, err := database.Pool.Exec(ctx, `select public.meaning_vectors_repair_owner($1, $2)`, windowKind, owner)
					repair <- err
				}
				runDelete := func() { deleted <- apitest.DispatchRequest(t, handler, http.MethodDelete, target, nil, "alice").Code }
				waitingFor := func(blocker int) int {
					var pid int
					if err := database.Pool.QueryRow(ctx, `select coalesce((select pid from pg_stat_activity where datname = current_database()
						and $1 = any(pg_blocking_pids(pid)) limit 1), 0)`, blocker).Scan(&pid); err != nil {
						t.Fatal(err)
					}
					return pid
				}
				atBarrier := func() (int, bool) {
					pid := waitingFor(int(barrier.Conn().PgConn().PID()))
					return pid, pid != 0
				}
				if first == "repair" {
					go runRepair()
					repairPID := testwait.UntilBeforeAnswer(t, "it stood at the barrier with its sources locked", "the unkeyed repair", repair, atBarrier)
					go runDelete()
					waited := testwait.Until(t, "the delete to end or to wait for the unkeyed repair", func() (bool, bool) {
						waits := waitingFor(repairPID) != 0
						return waits, waits || len(deleted) != 0
					})
					if !waited {
						t.Error("the delete ended without waiting for the sources that the unkeyed repair had locked")
					}
				} else {
					go runDelete()
					deletePID := testwait.UntilBeforeAnswer(t, "it stood at the barrier with its sources deleted", "the product delete", deleted, atBarrier)
					go runRepair()
					testwait.Until(t, "the unkeyed repair to end or to wait for the delete", func() (bool, bool) {
						waits := waitingFor(deletePID) != 0
						return waits, waits || len(repair) != 0
					})
				}
				if err := barrier.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				repairErr := testwait.Receive(t, "the unkeyed repair", repair)
				if first == "repair" && repairErr != nil {
					t.Fatal(repairErr)
				}
				if first == "delete" && !store.ReadSQLState(repairErr).Is(pgerrcode.LockNotAvailable) {
					t.Errorf("the unkeyed repair beside the delete ended with error %v, want its locked sources refused", repairErr)
				}
				want := http.StatusOK
				if kind == "document" {
					want = http.StatusNoContent
				}
				if code := testwait.Receive(t, "the product delete", deleted); code != want {
					t.Fatalf("delete status %d, want %d", code, want)
				}
				var copies int
				if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = $1 and owner_id = $2`, windowKind, id).Scan(&copies); err != nil || copies != 0 {
					t.Errorf("after both operations %d copies stay, error %v", copies, err)
				}
			})
		}
	}
}

func TestMeaningVectorDocumentRemovalRefusesCommentsAndQuestions(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"comment", "ask"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
			issue := apitest.CreateInteractionIssue(t, handler, "CHLD", "A document with a child", "A specification")
			document := apitest.EmptyDocument(t, handler, issue.Key, "Child notes")
			if kind == "comment" {
				apitest.SeedExec(t, database, "add a document comment", `insert into comments (artifact_id, author, body) values ($1::uuid, '{"kind":"user","id":"alice"}', 'Comment')`, document.ID)
			} else {
				apitest.SeedExec(t, database, "add a document question", `insert into asks (artifact_id, author, question) values ($1::uuid, '{"kind":"user","id":"alice"}', 'Question?')`, document.ID)
			}
			response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice")
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "ARTIFACT_NOT_UNTOUCHED") {
				t.Fatalf("removal with %s: %d %s", kind, response.Code, response.Body.String())
			}
		})
	}
}

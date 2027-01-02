//go:build testhooks

package closes_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestatetest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAStateWriteRunsAgainAfterAConflictOfThePassThatWrites(t *testing.T) {
	t.Parallel()
	refusedCommit := store.ConflictFault{SQLState: pgerrcode.SerializationFailure, Place: store.CommitConflict, Transaction: 1}
	for _, conflict := range []struct {
		name          string
		noClosingTime bool
		fault         store.ConflictFault
		attempt, ran  int
		event         string
	}{
		{name: "a deadlock in the pass that reads", fault: store.ConflictFault{
			SQLState: pgerrcode.DeadlockDetected, Place: store.BeforeStatement, Statement: "select status, parent_key from issues",
		}, attempt: 1, ran: 1, event: "issue.closed"},
		{name: "a refused commit", fault: refusedCommit, attempt: 1, ran: 2, event: "issue.closed"},
		{name: "a refused commit of a done issue without a closing time", noClosingTime: true, fault: refusedCommit, attempt: 1, ran: 2, event: "issue.updated"},
		{name: "a refused commit at each run", fault: refusedCommit, ran: 3},
	} {
		t.Run(conflict.name, func(t *testing.T) {
			t.Parallel()
			rig := issuestatetest.NewStatusChangeRig(t, true)
			(*api.ServerConflictHookForTest(rig.Served)) = &core.WriteConflictHookForTest{}
			issue := rig.File(t, "A close that meets a conflict", "in_progress", "")
			if conflict.noClosingTime {
				apitest.SeedExec(t, rig.Database, "a done issue without a closing time",
					`update issues set status = 'done', closed_at = null where key = $1`, issue)
			}
			before := rig.Quiet(t)
			stored := apitest.IssueEventCount(t, rig.Database, issue, conflict.event)
			path, reason := apitest.IssueStatePath(issue), "The work is done."
			attempts := testserver.MeetConflict(rig.Served, http.MethodPut+" "+path, conflict.attempt, conflict.fault)
			request := apitest.NewDispatchRequest(t, http.MethodPut, path, map[string]any{"state": "done", "reason": reason}, "bob")
			ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
			defer cancel()
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, request.WithContext(ctx))

			if ran := attempts(); len(ran) != conflict.ran || ran[0].CaseID == "" {
				t.Errorf("the state write ran %d times, want %d with the conflict in the first: %+v", len(ran), conflict.ran, ran)
			}
			if conflict.event == "" {
				testserver.RequireWriteConflict(t, response, "")
				apitest.AssertUnchanged(t, "the state write that met a conflict at each run", before, apitest.DatabaseFingerprint(t, rig.Database))
				return
			}
			requireIssueStateAnswer(t, response, issue, "done")
			requireIssueStateReason(t, rig.Database, issue, reason, "bob")
			if writes := apitest.IssueEventCount(t, rig.Database, issue, conflict.event) - stored; writes != 1 {
				t.Errorf("the state write of %s stored %d %s events, want one", issue, writes, conflict.event)
			}
			apitest.CloseCheckStatus(t, rig.Database, issue, "done", true)
		})
	}
}

func TestIssueStatePendingPreparationRollsBackOnWriteAndReadbackFailure(t *testing.T) {
	t.Parallel()
	for _, readback := range []bool{false, true} {
		t.Run(fmt.Sprintf("readback=%t", readback), func(t *testing.T) {
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
			documents := deps.Docs.(*docs.Service)
			issue := apitest.CreateInteractionIssue(t, handler, "ROLL", "A pending close that must roll back", "Context\n")
			trigger := "atomic_state_write_failure"
			if readback {
				trigger = "atomic_state_readback_failure"
				apitest.SeedExec(t, database, "a trigger leaving the closed issue unreadable", `
					create function atomic_state_readback_failure() returns trigger language plpgsql as $$
					begin
						if new.status = 'done' and new.created_by <> '[]'::jsonb then
							update issues set created_by = '[]'::jsonb where key = new.key;
						end if;
						return null;
					end $$;
					create trigger atomic_state_readback_failure after update on issues
					for each row execute function atomic_state_readback_failure();`)
			} else {
				apitest.SeedExec(t, database, "a trigger refusing the reason comment", `
					create function atomic_state_write_failure() returns trigger language plpgsql as $$
					begin raise exception 'the reason cannot be inserted'; end $$;
					create trigger atomic_state_write_failure before insert on comments
					for each row execute function atomic_state_write_failure();`)
			}
			var live string
			var versions []string
			var author model.Actor
			var before map[string]string
			var typed sync.Once
			served.Hooks.AfterCloseSettlement = func(context.Context, string) {
				typed.Do(func() {
					apitest.RequireTaken(t, "insert the pending block", apitest.SessionRequest(t, handler, http.MethodPost,
						"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
							"actor": apitest.SessionActor(),
							"ops": []map[string]string{{"op": "insert", "after": "end",
								"markdown": ":::ask{#rollback-state urgency=\"med\" multiple=\"false\"}\nMay the pending close commit?\n:::\n"}},
						}), http.StatusOK)
					if id := apitest.FindBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "rollback-state"); id != "" {
						t.Fatalf("pending block already has ask %s before the close", id)
					}
					live = apitest.LiveTree(t, documents, issue.PrimaryArtifactID)
					versions = versionHashes(t, database, issue.PrimaryArtifactID)
					var recorded bool
					author, recorded = apitest.RecordedAskAuthor(t, database, issue.PrimaryArtifactID, "rollback-state")
					if !recorded || author.Kind != "session" || author.ID != apitest.SessionActor()["id"] {
						t.Fatalf("pending author = %+v, recorded %t; want the original editing session", author, recorded)
					}
					testserver.AwaitBackgroundWrites(t, served)
					before = apitest.DatabaseFingerprint(t, database)
				})
			}
			body := map[string]any{"state": "done", "reason": "Commit this only with its pending decision."}
			response := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key), body, "alice")
			if response.Code != http.StatusInternalServerError {
				t.Fatalf("the close with readback=%t: %d %s, want 500", readback, response.Code, response.Body.String())
			}
			apitest.AssertUnchanged(t, "the pending close's failed transaction", before, apitest.DatabaseFingerprint(t, database))
			if after := apitest.LiveTree(t, documents, issue.PrimaryArtifactID); after != live {
				t.Errorf("the refused close changed the live document from %q to %q", live, after)
			}
			if after := versionHashes(t, database, issue.PrimaryArtifactID); !slices.Equal(after, versions) {
				t.Errorf("the refused close changed versions from %v to %v", versions, after)
			}
			if after, kept := apitest.RecordedAskAuthor(t, database, issue.PrimaryArtifactID, "rollback-state"); !kept || !reflect.DeepEqual(after, author) {
				t.Errorf("the refused close consumed the original author: %+v, recorded %t", after, kept)
			}
			table := "comments"
			if readback {
				table = "issues"
			}
			apitest.SeedExec(t, database, "remove the failure trigger", "drop trigger "+trigger+" on "+table)
			requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key), body, "alice"), issue.Key, "done")
			id := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "rollback-state")
			if ask := testserver.ReadBlockAsk(t, handler, id); !ask.Author.SameAs(author) {
				t.Errorf("the retry's ask author = %+v, want %+v", ask.Author, author)
			}
			testserver.RequireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
			requireIssueStateReason(t, database, issue.Key, body["reason"].(string), "alice")
		})
	}
}

func TestIssueStateCloseKeepsAnUnchangedLatestEditorsCredit(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := apitest.CreateInteractionIssue(t, handler, "CRED", "An unchanged latest version with a pending ask", "Context\n")
	edited := apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end",
				"markdown": ":::ask{#unchanged-credit urgency=\"med\" multiple=\"false\"}\nWho wrote this?\n:::\n"}},
		})
	apitest.RequireTaken(t, "append and snapshot the ask without settling it", edited, http.StatusOK)
	snapshot := apitest.DecodeBody[struct {
		Version *model.Version `json:"version"`
	}](t, edited).Version
	if snapshot == nil || len(snapshot.Authors) != 1 || snapshot.Authors[0].Kind != "session" ||
		snapshot.Authors[0].ID != apitest.SessionActor()["id"] || apitest.FindBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "unchanged-credit") != "" {
		t.Fatalf("fixture needs the original editor's saved version with no indexed ask: %+v", snapshot)
	}
	versions := apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)
	requireIssueStateAnswer(t, apitest.DispatchRequest(t, handler, http.MethodPut, apitest.IssueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Closing is not authorship of the pending question."}, "bob"), issue.Key, "done")
	id := apitest.RequireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "unchanged-credit")
	ask := testserver.ReadBlockAsk(t, handler, id)
	if ask.Author.Kind != "session" || ask.Author.ID != apitest.SessionActor()["id"] {
		t.Errorf("unchanged pending ask author = %+v, want its original session", ask.Author)
	}
	testserver.RequireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "bob", Proven: true})
	after := apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)
	if !reflect.DeepEqual(after, versions) {
		t.Errorf("unchanged preparation rewrote versions or authors:\nbefore %+v\nafter %+v", versions, after)
	}
	if _, recorded := apitest.RecordedAskAuthor(t, database, issue.PrimaryArtifactID, "unchanged-credit"); recorded {
		t.Error("committed close left the consumed original ask author pending")
	}
}

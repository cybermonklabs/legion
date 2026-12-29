//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestIssueStatePendingPreparationRollsBackOnWriteAndReadbackFailure(t *testing.T) {
	t.Parallel()
	for _, readback := range []bool{false, true} {
		t.Run(fmt.Sprintf("readback=%t", readback), func(t *testing.T) {
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
			documents := deps.Docs.(*docs.Service)
			issue := createInteractionIssue(t, handler, "ROLL", "A pending close that must roll back", "Context\n")
			requireTaken(t, "insert the pending block", sessionRequest(t, handler, http.MethodPost,
				"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
					"actor": sessionActor(),
					"ops": []map[string]string{{"op": "insert", "after": "end",
						"markdown": ":::ask{#rollback-state urgency=\"med\" multiple=\"false\"}\nMay the pending close commit?\n:::\n"}},
				}), http.StatusOK)
			if id := findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "rollback-state"); id != "" {
				t.Fatalf("pending block already has ask %s before the close", id)
			}
			live := liveTree(t, documents, issue.PrimaryArtifactID)
			versions := versionHashes(t, database, issue.PrimaryArtifactID)
			author, recorded := recordedAskAuthor(t, database, issue.PrimaryArtifactID, "rollback-state")
			if !recorded || author.Kind != "session" || author.ID != sessionActor()["id"] {
				t.Fatalf("pending author = %+v, recorded %t; want the original editing session", author, recorded)
			}
			trigger := "atomic_state_write_failure"
			if readback {
				trigger = "atomic_state_readback_failure"
				seedExec(t, database, "a trigger leaving the closed issue unreadable", `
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
				seedExec(t, database, "a trigger refusing the reason message", `
					create function atomic_state_write_failure() returns trigger language plpgsql as $$
					begin raise exception 'the reason cannot be inserted'; end $$;
					create trigger atomic_state_write_failure before insert on messages
					for each row execute function atomic_state_write_failure();`)
			}
			awaitBackgroundWrites(t, served)
			before := databaseFingerprint(t, database)
			body := map[string]any{"state": "done", "reason": "Commit this only with its pending decision."}
			response := dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key), body, "alice")
			if response.Code != http.StatusInternalServerError {
				t.Fatalf("the close with readback=%t: %d %s, want 500", readback, response.Code, response.Body.String())
			}
			assertUnchanged(t, "the pending close's failed transaction", before, databaseFingerprint(t, database))
			if after := liveTree(t, documents, issue.PrimaryArtifactID); after != live {
				t.Errorf("the refused close changed the live document from %q to %q", live, after)
			}
			if after := versionHashes(t, database, issue.PrimaryArtifactID); !slices.Equal(after, versions) {
				t.Errorf("the refused close changed versions from %v to %v", versions, after)
			}
			if after, kept := recordedAskAuthor(t, database, issue.PrimaryArtifactID, "rollback-state"); !kept || !reflect.DeepEqual(after, author) {
				t.Errorf("the refused close consumed the original author: %+v, recorded %t", after, kept)
			}
			table := "messages"
			if readback {
				table = "issues"
			}
			seedExec(t, database, "remove the failure trigger", "drop trigger "+trigger+" on "+table)
			requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key), body, "alice"), issue.Key, "done")
			id := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "rollback-state")
			if ask := readBlockAsk(t, handler, id); !ask.Author.SameAs(author) {
				t.Errorf("the retry's ask author = %+v, want %+v", ask.Author, author)
			}
			requireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "alice", Proven: true})
			requireIssueStateReason(t, database, issue.Key, body["reason"].(string), "alice")
		})
	}
}

func TestIssueStateCloseKeepsAnUnchangedLatestEditorsCredit(t *testing.T) {
	t.Parallel()
	handler, database, _ := closedSettlementHandlerSettlingAfter(t, time.Hour)
	issue := createInteractionIssue(t, handler, "CRED", "An unchanged latest version with a pending ask", "Context\n")
	edited := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"actor": sessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end",
				"markdown": ":::ask{#unchanged-credit urgency=\"med\" multiple=\"false\"}\nWho wrote this?\n:::\n"}},
		})
	requireTaken(t, "append and snapshot the ask without settling it", edited, http.StatusOK)
	snapshot := decodeBody[struct {
		Version *model.Version `json:"version"`
	}](t, edited).Version
	if snapshot == nil || len(snapshot.Authors) != 1 || snapshot.Authors[0].Kind != "session" ||
		snapshot.Authors[0].ID != sessionActor()["id"] || findBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "unchanged-credit") != "" {
		t.Fatalf("fixture needs the original editor's saved version with no indexed ask: %+v", snapshot)
	}
	versions := documentVersions(t, handler, issue.PrimaryArtifactID)
	requireIssueStateAnswer(t, dispatchRequest(t, handler, http.MethodPut, issueStatePath(issue.Key),
		map[string]any{"state": "done", "reason": "Closing is not authorship of the pending question."}, "bob"), issue.Key, "done")
	id := requireBlockAsk(t, handler, issue.Key, issue.PrimaryArtifactID, "unchanged-credit")
	ask := readBlockAsk(t, handler, id)
	if ask.Author.Kind != "session" || ask.Author.ID != sessionActor()["id"] {
		t.Errorf("unchanged pending ask author = %+v, want its original session", ask.Author)
	}
	requireWithdrawn(t, handler, issue.Key, id, model.Actor{Kind: "user", ID: "bob", Proven: true})
	after := documentVersions(t, handler, issue.PrimaryArtifactID)
	if !reflect.DeepEqual(after, versions) {
		t.Errorf("unchanged preparation rewrote versions or authors:\nbefore %+v\nafter %+v", versions, after)
	}
	if _, recorded := recordedAskAuthor(t, database, issue.PrimaryArtifactID, "unchanged-credit"); recorded {
		t.Error("committed close left the consumed original ask author pending")
	}
}

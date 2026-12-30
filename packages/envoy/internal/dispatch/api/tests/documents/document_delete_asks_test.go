//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func askBlockText(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question +
		"\n\n- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n"
}

func documentOf(title string, blocks ...string) string {
	return "# " + title + "\n\n" + strings.Join(blocks, "\n")
}

func specVersionCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the versions of %s: %v", artifactID, err)
	}
	return count
}

func answerPostgres(t *testing.T, handler http.Handler, askID string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		map[string]any{"selected": []string{"Postgres"}, "expected_edited_at": nil}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("answer ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
}

func requireAskReads(t *testing.T, handler http.Handler, askID, what, state, kind string) model.Ask {
	t.Helper()
	ask := testserver.ReadBlockAsk(t, handler, askID)
	got := ""
	if ask.Resolution != nil {
		got = ask.Resolution.Kind
	}
	if ask.State != state || got != kind {
		t.Fatalf("%s (ask %s) reads %s %q, want %s %q: %+v", what, askID, ask.State, got, state, kind, ask.Resolution)
	}
	return ask
}

func withdrawByHand(t *testing.T, database *store.Store, askID, issue string) {
	t.Helper()
	resolution := model.AskResolution{
		Kind:   model.AskResolutionWithdrawn,
		Reason: "Withdrawn by the close of " + issue + ".",
		Actor:  model.Actor{Kind: "user", ID: "alice"},
		At:     time.Now().UTC(),
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update asks set state = 'resolved', answer = null, resolution = jsonb_build_object(
			'kind', 'withdrawn', 'reason', $2::text,
			'actor', jsonb_build_object('kind', 'user', 'id', 'alice'), 'at', to_jsonb($3::timestamptz))
		where id = $1
	`, askID, resolution.Reason, resolution.At); err != nil {
		t.Fatalf("leave ask %s withdrawn: %v", askID, err)
	}
	change := asks.Recorded(asks.StateResolved, nil, &resolution)
	change.Who, change.At, change.Event = resolution.Actor, resolution.At, graphstore.NoEvent
	apitest.SettleAskAsTheCatchUp(t, database, askID, change)
}

func TestAnAnswerToAnAskOfADeletedDocumentIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "ANSR", "Answers to a deleted document", "The spec.\n").Key
	design := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("kept_q", "Which store keeps the kept records?"),
		askBlockText("open_q", "Which store keeps the open records?"))).Artifact
	testserver.AwaitSettled(t, database, design.ID)
	kept := apitest.RequireBlockAsk(t, handler, issue, design.ID, "kept_q")
	open := apitest.RequireBlockAsk(t, handler, issue, design.ID, "open_q")
	answerPostgres(t, handler, kept)
	testserver.AwaitSettled(t, database, design.ID)
	versions := specVersionCount(t, database, design.ID)
	answer := testserver.ReadBlockAsk(t, handler, kept).Answer

	apitest.MarkDeleted(t, database, design.ID, 1)
	rows := apitest.AskRowTexts(t, database, kept, open)
	for _, refused := range []struct {
		what, method, target string
		body                 map[string]any
	}{
		{"a change of the answered ask's answer", http.MethodPost, "/api/v1/asks/" + kept + "/answer", map[string]any{
			"selected": []string{"Files"}, "text": "We keep files after all.", "expected_edited_at": nil, "expected_answer_at": answer.At,
		}},
		{"a change of the answered ask's answer at /api/v2", http.MethodPut, "/api/v2/asks/" + kept + "/state", map[string]any{
			"state": "answered", "selected": []string{"Files"}, "expected_edited_at": nil, "expected_answer_at": answer.At,
		}},
		{"an answer to the open ask", http.MethodPost, "/api/v1/asks/" + open + "/answer", map[string]any{
			"selected": []string{"Files"}, "expected_edited_at": nil,
		}},
		{"a decline of the open ask", http.MethodPost, "/api/v1/asks/" + open + "/decline", map[string]any{"note": "Not now."}},
		{"a resolve of the open ask", http.MethodPost, "/api/v1/asks/" + open + "/resolve", map[string]any{
			"kind": "resolved", "reason": "Settled elsewhere.",
		}},
		{"a resolve of the open ask at /api/v2", http.MethodPut, "/api/v2/asks/" + open + "/state", map[string]any{
			"state": "resolved", "reason": "Settled elsewhere.",
		}},
	} {
		apitest.RequireDeletedAnswer(t, refused.what, apitest.DispatchRequest(t, handler, refused.method, refused.target, refused.body, "alice"))
	}
	if after := apitest.AskRowTexts(t, database, kept, open); !slices.Equal(after, rows) {
		t.Fatalf("the refused writes moved the asks:\nbefore %v\nafter  %v", rows, after)
	}
	if got := specVersionCount(t, database, design.ID); got != versions {
		t.Fatalf("after the refused writes design.md holds %d versions, want the %d it held", got, versions)
	}
}

func TestTheReopenOpensNoAskOfADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RPEN", "A reopen and a deleted document", "The spec.\n").Key
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "notes.md", documentOf("The notes",
		askBlockText("notes_q", "Which store keeps the notes?"))).Artifact
	design := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("design_q", "Which store keeps the design?"),
		askBlockText("earlier_q", "Which store keeps the earlier records?"))).Artifact
	testserver.AwaitSettled(t, database, notes.ID, design.ID)
	notesAsk := apitest.RequireBlockAsk(t, handler, issue, notes.ID, "notes_q")
	designAsk := apitest.RequireBlockAsk(t, handler, issue, design.ID, "design_q")
	earlier := apitest.RequireBlockAsk(t, handler, issue, design.ID, "earlier_q")
	apitest.CloseArtifactIssue(t, handler, issue)
	requireAskReads(t, handler, designAsk, "design.md's ask after the close", "resolved", model.AskResolutionWithdrawn)
	apitest.MarkDeleted(t, database, design.ID, 1)
	withdrawByHand(t, database, earlier, issue)

	apitest.SetIssueStatus(t, handler, issue, "backlog")
	requireAskReads(t, handler, notesAsk, "notes.md's ask after the reopen", "open", "")
	requireAskReads(t, handler, designAsk, "design.md's ask after the reopen", "resolved", model.AskResolutionWithdrawn)
	requireAskReads(t, handler, earlier, "the marked document's ask an earlier close left withdrawn", "resolved", model.AskResolutionWithdrawn)
}

func requireDeleteWithdrawn(t *testing.T, handler http.Handler, askID, what, name string) {
	t.Helper()
	ask := requireAskReads(t, handler, askID, what, "resolved", "document_deleted")
	if !strings.Contains(ask.Resolution.Reason, name) || ask.Resolution.Actor.Kind != "user" || ask.Resolution.Actor.ID != "alice" {
		t.Fatalf("%s (ask %s) is resolved %+v, want the reason of the delete of %s, by alice", what, askID, ask.Resolution, name)
	}
}

func askEventIDs(t *testing.T, database *store.Store, issue, artifactID, eventType, kind string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select payload->>'id' from events
		where type = $3
			and ((nullif($1, '') is not null and issue_key = $1)
				or (nullif($1, '') is null and issue_key is null and artifact_id::text = $2))
			and ($4 = '' or payload->'resolution'->>'kind' = $4)
		order by id
	`, issue, artifactID, eventType, kind)
	if err != nil {
		t.Fatalf("read the %s events: %v", eventType, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan a %s event: %v", eventType, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events: %v", eventType, err)
	}
	return ids
}

func TestTheDeleteWithdrawsTheDocumentsAsks(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)}})
	issue := apitest.CreateInteractionIssue(t, handler, "WDRW", "Asks a delete withdraws", "The spec.\n").Key
	design := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("open_q", "Which store keeps the open records?"),
		askBlockText("answered_q", "Which store keeps the answered records?"))).Artifact
	project := apitest.UploadDocument(t, handler, "/api/v1/projects/WDRW", "notes.md", documentOf("The notes",
		askBlockText("project_q", "Which store keeps the project's records?"))).Artifact
	testserver.AwaitSettled(t, database, design.ID, project.ID)
	open := apitest.RequireBlockAsk(t, handler, issue, design.ID, "open_q")
	answered := apitest.RequireBlockAsk(t, handler, issue, design.ID, "answered_q")
	projectAsk := askOfBlock(t, handler, "/api/v1/artifacts/"+project.ID+"/asks", project.ID, "project_q")
	answerPostgres(t, handler, answered)
	approval := apitest.RequestApproval(t, handler, design.ID).ID

	apitest.RemovedDocument(t, handler, design.ID)
	apitest.RemovedDocument(t, handler, project.ID)

	requireDeleteWithdrawn(t, handler, open, "design.md's open block ask", "design.md")
	requireDeleteWithdrawn(t, handler, approval, "design.md's open approval request", "design.md")
	requireAskReads(t, handler, answered, "design.md's answered ask", "answered", "")
	requireDeleteWithdrawn(t, handler, projectAsk, "notes.md's open block ask", "notes.md")
	if got, want := askEventIDs(t, database, issue, "", "ask.resolved", "document_deleted"), apitest.Sorted([]string{open, approval}); !slices.Equal(apitest.Sorted(got), want) {
		t.Errorf("issue ask.resolved events for %v, want one for each of %v", got, want)
	}
	if got := askEventIDs(t, database, "", project.ID, "ask.resolved", "document_deleted"); !slices.Equal(got, []string{projectAsk}) {
		t.Errorf("project document ask.resolved events for %v, want one for %s", got, projectAsk)
	}
}

func TestTheDeleteLeavesACopiedAskToItsOwnDocument(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                    string
		deleteCopy, answerFirst bool
	}{
		{name: "delete the copy, then answer the source", deleteCopy: true},
		{name: "delete the open source"},
		{name: "delete the answered source", answerFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)}})
			issue := apitest.CreateInteractionIssue(t, handler, "COPY", row.name, "The spec.\n").Key
			owner := "/api/v1/issues/" + issue
			block := askBlockText("shared_q", "Which store keeps the shared records?")
			source := apitest.UploadDocument(t, handler, owner, "source.md", documentOf("The source", block)).Artifact
			testserver.AwaitSettled(t, database, source.ID)
			ask := apitest.RequireBlockAsk(t, handler, issue, source.ID, "shared_q")
			state := "open"
			if row.answerFirst {
				answerPostgres(t, handler, ask)
				state = "answered"
			}
			copy := apitest.UploadDocument(t, handler, owner, "copy.md", documentOf("The copy", block)).Artifact
			awaitCopy := func(want string) {
				t.Helper()
				testwait.UntilPolling(t, 20*time.Millisecond, "the copy to show the source ask as "+want, func() (string, bool) {
					text := apitest.AgentText(t, handler, copy.ID)
					return text, strings.Contains(text, `copied_from="`+ask+`"`) && strings.Contains(text, `state="`+want+`"`)
				})
			}
			awaitCopy(state)
			if own := apitest.FindBlockAsk(t, handler, issue, copy.ID, "shared_q"); own != "" {
				t.Fatalf("before the delete the copy holds an ask of its own: %s", own)
			}

			if row.deleteCopy {
				apitest.RemovedDocument(t, handler, copy.ID)
				requireAskReads(t, handler, ask, "source's ask", "open", "")
				answerPostgres(t, handler, ask)
				apitest.RestoredDocument(t, handler, copy.ID)
				awaitCopy("answered")
				return
			}
			apitest.RemovedDocument(t, handler, source.ID)
			if row.answerFirst {
				edit := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+copy.ID+"/edits", map[string]any{
					"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line that settles the copy."}},
				}, "alice")
				if edit.Code != http.StatusOK {
					t.Fatalf("edit the copy: status=%d body=%s", edit.Code, edit.Body.String())
				}
				testserver.AwaitSettled(t, database, copy.ID)
				requireAskReads(t, handler, ask, "answered source ask", "answered", "")
				awaitCopy("answered")
				if own := apitest.FindBlockAsk(t, handler, issue, copy.ID, "shared_q"); own != "" {
					t.Fatalf("the answered copy opened ask %s, want none", own)
				}
				return
			}
			requireDeleteWithdrawn(t, handler, ask, "source's ask", "source.md")
			var own string
			testwait.UntilPolling(t, 20*time.Millisecond, "the copy to open an ask of its own", func() (string, bool) {
				own = apitest.FindBlockAsk(t, handler, issue, copy.ID, "shared_q")
				return own, own != "" && own != ask && testserver.ReadBlockAsk(t, handler, own).State == "open"
			})
			apitest.RestoredDocument(t, handler, source.ID)
			requireAskReads(t, handler, ask, "source's ask after restore", "open", "")
			requireAskReads(t, handler, own, "copy's own ask after restore", "open", "")
			testserver.AwaitSettled(t, database, source.ID, copy.ID)
			if still := apitest.FindBlockAsk(t, handler, issue, copy.ID, "shared_q"); still != own {
				t.Fatalf("after restore the copy is indexed by ask %q, want %s", still, own)
			}
		})
	}
}

func TestTheRestoreOpensTheAsksTheDeleteWithdrew(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)}})
	issue := apitest.CreateInteractionIssue(t, handler, "RSTO", "Asks a restore opens", "The spec.\n").Key
	design := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("reopened_q", "Which store keeps the reopened records?"),
		askBlockText("settled_q", "Which store keeps the settled records?"))).Artifact
	project := apitest.UploadDocument(t, handler, "/api/v1/projects/RSTO", "notes.md", documentOf("The notes",
		askBlockText("project_q", "Which store keeps the project's records?"))).Artifact
	testserver.AwaitSettled(t, database, design.ID, project.ID)
	reopened := apitest.RequireBlockAsk(t, handler, issue, design.ID, "reopened_q")
	settled := apitest.RequireBlockAsk(t, handler, issue, design.ID, "settled_q")
	projectAsk := askOfBlock(t, handler, "/api/v1/artifacts/"+project.ID+"/asks", project.ID, "project_q")
	if resolved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+settled+"/resolve",
		map[string]any{"kind": "resolved", "reason": "Settled before the delete."}, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve the settled ask: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	approval := apitest.RequestApproval(t, handler, design.ID).ID
	apitest.RemovedDocument(t, handler, design.ID)
	apitest.RemovedDocument(t, handler, project.ID)
	requireDeleteWithdrawn(t, handler, reopened, "the open block ask", "design.md")
	requireDeleteWithdrawn(t, handler, approval, "the approval request", "design.md")
	openedBefore := askEventIDs(t, database, issue, "", "ask.opened", "")
	projectBefore := askEventIDs(t, database, "", project.ID, "ask.opened", "")

	restored := apitest.RestoredDocument(t, handler, design.ID)
	apitest.RestoredDocument(t, handler, project.ID)

	requireAskReads(t, handler, reopened, "the block ask after restore", "open", "")
	requireAskReads(t, handler, approval, "the approval request after restore", "open", "")
	requireAskReads(t, handler, settled, "the ask resolved before the delete", "resolved", "resolved")
	requireAskReads(t, handler, projectAsk, "notes.md's ask after restore", "open", "")
	if restored.Approval == nil || restored.Approval.AskID == nil || *restored.Approval.AskID != approval {
		t.Errorf("restore answers approval %+v, want the open request %s", restored.Approval, approval)
	}
	for _, row := range []struct {
		got, before, want []string
	}{
		{askEventIDs(t, database, issue, "", "ask.opened", ""), openedBefore, apitest.Sorted([]string{reopened, approval})},
		{askEventIDs(t, database, "", project.ID, "ask.opened", ""), projectBefore, []string{projectAsk}},
	} {
		if len(row.got) < len(row.before) || !slices.Equal(row.got[:len(row.before)], row.before) || !slices.Equal(apitest.Sorted(row.got[len(row.before):]), row.want) {
			t.Errorf("ask.opened events = %v, want prefix %v followed by one event for each of %v", row.got, row.before, row.want)
		}
	}
}

func TestTheRestoreOnAClosedIssueLeavesTheAsksToTheReopen(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)}})
	issue := apitest.CreateInteractionIssue(t, handler, "RSTC", "A restore on a closed issue", "The spec.\n").Key
	design := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("waiting_q", "Which store keeps the waiting records?"))).Artifact
	testserver.AwaitSettled(t, database, design.ID)
	waiting := apitest.RequireBlockAsk(t, handler, issue, design.ID, "waiting_q")
	apitest.RemovedDocument(t, handler, design.ID)
	requireDeleteWithdrawn(t, handler, waiting, "the open block ask", "design.md")
	apitest.CloseArtifactIssue(t, handler, issue)

	apitest.RestoredDocument(t, handler, design.ID)

	ask := requireAskReads(t, handler, waiting, "the ask on the closed issue after restore", "resolved", "withdrawn")
	if !strings.Contains(ask.Resolution.Reason, issue) {
		t.Fatalf("the restore withdrew the ask with %q, want it to name issue %s", ask.Resolution.Reason, issue)
	}
	apitest.SetIssueStatus(t, handler, issue, "backlog")
	requireAskReads(t, handler, waiting, "the ask after reopen", "open", "")
}

func TestTheReopenLeavesAnAskWithdrawnByDeleteUntilRestore(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)}})
	issue := apitest.CreateInteractionIssue(t, handler, "RPEN", "A reopen and a deleted document", "The spec.\n").Key
	owner := "/api/v1/issues/" + issue
	notes := apitest.UploadDocument(t, handler, owner, "notes.md", documentOf("The notes", askBlockText("notes_q", "Which store keeps the notes?"))).Artifact
	design := apitest.UploadDocument(t, handler, owner, "design.md", documentOf("The design",
		askBlockText("design_q", "Which store keeps the design?"), askBlockText("earlier_q", "Which store keeps the earlier records?"))).Artifact
	testserver.AwaitSettled(t, database, notes.ID, design.ID)
	notesAsk := apitest.RequireBlockAsk(t, handler, issue, notes.ID, "notes_q")
	designAsk := apitest.RequireBlockAsk(t, handler, issue, design.ID, "design_q")
	earlier := apitest.RequireBlockAsk(t, handler, issue, design.ID, "earlier_q")
	apitest.CloseArtifactIssue(t, handler, issue)
	requireAskReads(t, handler, designAsk, "the design ask after close", "resolved", "withdrawn")
	resolvedBefore := askEventIDs(t, database, issue, "", "ask.resolved", "")

	apitest.RemovedDocument(t, handler, design.ID)
	requireDeleteWithdrawn(t, handler, designAsk, "the design ask after delete", "design.md")
	after := askEventIDs(t, database, issue, "", "ask.resolved", "")
	if len(after) < len(resolvedBefore) || !slices.Equal(apitest.Sorted(after[len(resolvedBefore):]), apitest.Sorted([]string{designAsk, earlier})) {
		t.Fatalf("ask.resolved events went from %v to %v, want one new event for each deleted document ask", resolvedBefore, after)
	}
	withdrawByHand(t, database, earlier, issue)
	apitest.SetIssueStatus(t, handler, issue, "backlog")
	requireAskReads(t, handler, notesAsk, "the notes ask after reopen", "open", "")
	requireDeleteWithdrawn(t, handler, designAsk, "the design ask after reopen", "design.md")
	requireAskReads(t, handler, earlier, "the deleted document's earlier withdrawal", "resolved", "withdrawn")
	apitest.RestoredDocument(t, handler, design.ID)
	requireAskReads(t, handler, designAsk, "the design ask after restore", "open", "")
}

const askLifecycleProject = "ACUT"

func setupAsksAcrossDeleteAndRestore(t *testing.T) (http.Handler, *store.Store, *api.ServerForTest, string, string, string, string) {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)}})
	apitest.SeedPeople(t, database, "carol")
	issue := apitest.CreateInteractionIssue(t, handler, askLifecycleProject, "As-of delete and restore asks", "The spec.\n").Key
	design := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
		askBlockText("cut_q", "Which store keeps the cut records?"))).Artifact
	testserver.AwaitSettled(t, database, design.ID)
	block := apitest.RequireBlockAsk(t, handler, issue, design.ID, "cut_q")
	approval := apitest.RequestApproval(t, handler, design.ID).ID
	apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "Noted.", "ask_id": block}, "alice")
	return handler, database, served, issue, design.ID, block, approval
}

func requireAskMatchesAtCut(t *testing.T, handler http.Handler, database *store.Store, served *api.ServerForTest, askID string) model.Ask {
	t.Helper()
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	live := testserver.ReadBlockAsk(t, handler, askID)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, "/api/v1/asks/"+askID, cut), nil, "alice")
	if response.Code != http.StatusOK || response.Header().Get("Dispatch-As-Of") != cut.String() {
		t.Fatalf("read ask %s at cut %s: status=%d body=%s, header=%q", askID, cut, response.Code, response.Body.String(),
			response.Header().Get("Dispatch-As-Of"))
	}
	atCut := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, response).Ask
	if atCut.State != live.State || (atCut.Resolution == nil) != (live.Resolution == nil) {
		t.Fatalf("ask %s at the cut reads %s %+v; live reads %s %+v", askID, atCut.State, atCut.Resolution, live.State, live.Resolution)
	}
	if atCut.Resolution != nil {
		got, want := atCut.Resolution, live.Resolution
		if got.Kind != want.Kind || got.Reason != want.Reason || got.DispatchWords != want.DispatchWords ||
			!reflect.DeepEqual(got.Actor, want.Actor) || !got.At.Equal(want.At) {
			t.Fatalf("ask %s at the cut reads %+v, live reads %+v", askID, got, want)
		}
	}
	return live
}

func requireDeleteAskResolution(t *testing.T, ask model.Ask, kind, source, actor string) {
	t.Helper()
	if ask.State != "resolved" || ask.Resolution == nil || ask.Resolution.Kind != kind ||
		!strings.Contains(ask.Resolution.Reason, source) || ask.Resolution.Actor.ID != actor {
		t.Fatalf("ask %s reads %s %+v, want resolved %s by %s with a reason naming %q", ask.ID, ask.State, ask.Resolution, kind, actor, source)
	}
}

func TestAnAskReadAtACutMatchesTheLiveReadAcrossDeleteAndRestore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		closeFirst, restore bool
		lastActor           string
	}{
		{"close then delete", true, false, "bob"},
		{"delete then close then restore", false, true, "bob"},
		{"close then delete then restore", true, true, "carol"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, database, served, issue, design, block, approval := setupAsksAcrossDeleteAndRestore(t)
			if row.closeFirst {
				apitest.CloseArtifactIssue(t, handler, issue)
			}
			path := "/api/v1/artifacts/" + design
			if response := apitest.DispatchRequest(t, handler, http.MethodDelete, path, nil, "bob"); response.Code != http.StatusNoContent {
				t.Fatalf("delete design.md as bob: status=%d body=%s", response.Code, response.Body.String())
			}
			kind, source := "document_deleted", "design.md"
			if row.restore {
				if !row.closeFirst {
					apitest.CloseArtifactIssue(t, handler, issue)
				}
				if response := apitest.DispatchRequest(t, handler, http.MethodPost, path+"/restores", nil, row.lastActor); response.Code != http.StatusOK {
					t.Fatalf("restore design.md as %s: status=%d body=%s", row.lastActor, response.Code, response.Body.String())
				}
				kind, source = "withdrawn", issue
			}
			for _, id := range []string{block, approval} {
				requireDeleteAskResolution(t, requireAskMatchesAtCut(t, handler, database, served, id), kind, source, row.lastActor)
			}
			var logins string
			if err := database.Pool.QueryRow(t.Context(), `
				select coalesce((payload->'thread_logins')::text, 'missing') from events
				where type = 'ask.resolved' and payload->>'id' = $1 order by id desc limit 1
			`, block).Scan(&logins); err != nil || logins != "[]" {
				t.Fatalf("the quiet resolution's thread_logins = %s, err=%v, want []", logins, err)
			}
		})
	}
}

type deleteAskEvent struct {
	id      int64
	payload struct {
		Quiet        bool                 `json:"quiet"`
		ThreadLogins []string             `json:"thread_logins"`
		Resolution   *model.AskResolution `json:"resolution"`
	}
}

func deleteAskEvents(t *testing.T, database *store.Store, issue, ask string, after, through int64) []deleteAskEvent {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id, payload from events
		where issue_key = $1 and type = 'ask.resolved' and payload->>'id' = $2 and id > $3 and id <= $4
		order by id
	`, issue, ask, after, through)
	if err != nil {
		t.Fatalf("read ask.resolved for %s: %v", ask, err)
	}
	defer rows.Close()
	var events []deleteAskEvent
	for rows.Next() {
		var event deleteAskEvent
		var payload []byte
		if err := rows.Scan(&event.id, &payload); err != nil {
			t.Fatalf("read ask.resolved: %v", err)
		}
		if err := json.Unmarshal(payload, &event.payload); err != nil {
			t.Fatalf("decode ask.resolved: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ask.resolved: %v", err)
	}
	return events
}

func TestAClosedIssuesAskRewritesAreQuietResolutions(t *testing.T) {
	t.Parallel()
	for _, restore := range []bool{false, true} {
		name := "close then delete"
		if restore {
			name = "delete then close then restore"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, database, served, issue, design, block, approval := setupAsksAcrossDeleteAndRestore(t)
			const routed = "session-routed"
			follower := apitest.SessionActor()["id"].(string)
			if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
				"route": "session:" + routed,
			}, "alice"); response.Code != http.StatusOK {
				t.Fatalf("route %s: status=%d body=%s", issue, response.Code, response.Body.String())
			}
			if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "Watching this one.", "ask_id": block, "actor": apitest.SessionActor(),
			}); response.Code != http.StatusCreated {
				t.Fatalf("follow the block ask: status=%d body=%s", response.Code, response.Body.String())
			}
			start := apitest.EventHead(t, database)
			if restore {
				apitest.RemovedDocument(t, handler, design)
			}
			apitest.CloseArtifactIssue(t, handler, issue)
			head := apitest.EventHead(t, database)
			method, path, status := http.MethodDelete, "/api/v1/artifacts/"+design, http.StatusNoContent
			kind, source := "document_deleted", "design.md"
			if restore {
				method, path, status = http.MethodPost, path+"/restores", http.StatusOK
				kind, source = "withdrawn", issue
			}
			if response := apitest.DispatchRequest(t, handler, method, path, nil, "bob"); response.Code != status {
				t.Fatalf("%s %s: status=%d body=%s, want %d", method, path, response.Code, response.Body.String(), status)
			}
			end := apitest.EventHead(t, database)

			testserver.RunOutboxBeside(t, *api.ServerDepsForTest(served), &apitest.RecordingOutboxPublisher{})
			testwait.UntilPolling(t, 10*time.Millisecond, "the outbox to publish the issue's events", func() (int64, bool) {
				unpublished := apitest.CountRows(t, database, `select count(*) from events where issue_key = $1 and published_at is null`, issue)
				return unpublished, unpublished == 0
			})
			for _, id := range []string{block, approval} {
				live := requireAskMatchesAtCut(t, handler, database, served, id)
				requireDeleteAskResolution(t, live, kind, source, "bob")
				closes := deleteAskEvents(t, database, issue, id, start, head)
				rewrites := deleteAskEvents(t, database, issue, id, head, end)
				if len(closes) != 1 || closes[0].payload.Quiet || len(rewrites) != 1 {
					t.Fatalf("ask %s: got closes %+v and rewrites %+v, want one ordinary close and one rewrite", id, closes, rewrites)
				}
				rewrite := rewrites[0]
				payload := rewrite.payload
				if !payload.Quiet || payload.ThreadLogins == nil || len(payload.ThreadLogins) != 0 {
					t.Fatalf("ask %s rewrite has quiet %t and thread_logins %#v, want true and []", id, payload.Quiet, payload.ThreadLogins)
				}
				got := payload.Resolution
				if got == nil || got.Kind != live.Resolution.Kind || got.Reason != live.Resolution.Reason ||
					!reflect.DeepEqual(got.Actor, live.Resolution.Actor) || !got.At.Equal(live.Resolution.At) {
					t.Fatalf("ask %s rewrite carries %+v, want the live resolution %+v", id, got, live.Resolution)
				}
				ordinary := apitest.PublishedDestinations(t, database, closes[0].id)
				if !slices.Contains(ordinary, "notifications.agent."+routed) ||
					!slices.Contains(ordinary, "notifications.agent."+follower) {
					t.Fatalf("ask %s ordinary close published to %v, want both route and follower", id, ordinary)
				}
				want := []string{
					"notifications.dispatch.issue." + issue + ".ask.resolved",
					"notifications.dispatch.issue." + askLifecycleProject + "." + issue + ".ask.resolved",
				}
				for _, topic := range want {
					if !slices.Contains(ordinary, topic) {
						t.Fatalf("ask %s ordinary close published to %v, missing %q", id, ordinary, topic)
					}
				}
				topics := apitest.PublishedDestinations(t, database, rewrite.id)
				slices.Sort(topics)
				slices.Sort(want)
				if !slices.Equal(topics, want) {
					t.Fatalf("ask %s quiet rewrite published to %v, want only %v", id, topics, want)
				}
			}
		})
	}
}

func TestTheRestoreAsksNoRoomFlushUnderTheDocumentsLock(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{false, true} {
		name := "open issue"
		if closed {
			name = "closed issue"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			logs := &storetest.LockedLog{}
			logger := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
				DocumentsTestOptions: apitest.DocumentsTestOptions{DocumentDeleteFile: apitest.DocumentDeleteOn(t)},
				DocsTestOptions:      apitest.DocsTestOptions{DocumentLogger: logger},
			})
			service := deps.Docs.(*docs.Service)
			apitest.RunDocumentRoomSync(t, database, service)
			second := storetest.SecondProcess(t, database)
			other := docs.New(docs.Deps{Store: second, Identity: apitest.HeaderIdentity(second), Settle: time.Hour, Logger: logger})
			apitest.ShutDownAtEnd(t, other)

			var armed atomic.Bool
			flushes := &testwait.Stream[string]{}
			hub := &pglisten.Hub{Owner: "dispatch test", Dial: apitest.DocumentListenerDial(second, other)}
			run := other.RegisterRoomSync(hub)
			hub.Handle("dispatch_doc_query", func(payload string) {
				if !armed.Load() {
					return
				}
				var query struct {
					Sender string `json:"s"`
					Room   string `json:"room"`
					Kind   string `json:"kind"`
				}
				if json.Unmarshal([]byte(payload), &query) == nil && query.Kind == "flush" && query.Sender != other.ProcessID() {
					flushes.Add(query.Room)
				}
			})
			connected := make(chan struct{})
			hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
			ctx, cancel := context.WithCancel(t.Context())
			var workers duty.Work
			workers.Go(func() { run(ctx) })
			workers.Go(func() { hub.Run(ctx) })
			testcleanup.Add(t, func() {
				cancel()
				cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
				defer stop()
				if err := workers.WaitContext(cleanup); err != nil {
					t.Errorf("the restore fixture's room-sync workers did not stop within 5 seconds: %v", err)
				}
			})
			testwait.Receive(t, "the second process's room-sync listener", connected)

			issue := apitest.CreateInteractionIssue(t, handler, "FLSH", "Restore with a second room-sync member", "The spec.\n").Key
			design := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "design.md", documentOf("The design",
				askBlockText("restore_q", "Which store keeps the restored records?"))).Artifact
			testserver.AwaitSettled(t, database, design.ID)
			ask := apitest.RequireBlockAsk(t, handler, issue, design.ID, "restore_q")
			apitest.RemovedDocument(t, handler, design.ID)
			if closed {
				apitest.CloseArtifactIssue(t, handler, issue)
			}
			armed.Store(true)

			apitest.RestoredDocument(t, handler, design.ID)

			testwait.Next(t, "the second process to receive the restore's flush for design.md", flushes, func(room string) bool {
				return room == design.ID
			})
			if logged := logs.String(); strings.Contains(logged, "flush was asked for while holding") {
				t.Fatalf("the restore skipped a room flush under the document's lock:\n%s", logged)
			}
			if closed {
				requireAskReads(t, handler, ask, "the restored ask on the closed issue", "resolved", "withdrawn")
				requireLiveTree(t, service, design.ID, `#restore_q urgency="med" multiple="false" state="resolved"`)
			} else {
				requireAskReads(t, handler, ask, "the restored ask on the open issue", "open", "")
				requireLiveTree(t, service, design.ID, `#restore_q urgency="med" multiple="false"}`)
				apitest.RequireLiveText(t, handler, design.ID, `#restore_q state="open"`)
			}
		})
	}
}

func requireLiveTree(t *testing.T, documents *docs.Service, document string, parts ...string) {
	t.Helper()
	if live := apitest.LiveTree(t, documents, document); !apitest.Contains(parts...)(live) {
		t.Fatalf("document %s live tree:\n%s\nwant it to hold %q", document, live, parts)
	}
}

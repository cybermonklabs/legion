//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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

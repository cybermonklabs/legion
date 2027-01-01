//go:build testhooks

package asks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func addAnAskBlock(t *testing.T, handler http.Handler, artifactID string, actor map[string]any, blockID, question string) string {
	t.Helper()
	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": []map[string]string{{
			"op": "insert", "markdown": ":::ask{#" + blockID + "}\n" + question + "\n:::", "after": "end",
		}},
		"actor": actor,
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit that adds an ask block: status=%d body=%s", edited.Code, edited.Body.String())
	}
	return edited.Body.String()
}

// If this test fails because it is brittle, delete it.
func TestTheNextAskOnTheIssueNamesTheDeclinedAsk(t *testing.T) {
	t.Parallel()
	const question = "Which transport should the billing exporter use?"
	const note = "I have no view on this one; pick what the team can run."
	theDeclinedAsk := func(id string) displaymodel.AdviceDeclinedAsk {
		return displaymodel.AdviceDeclinedAsk{ID: id, Question: question, Note: note}
	}

	t.Run("the ask route and an edit that adds an ask block, but not a comment or a plain edit", func(t *testing.T) {
		handler := testserver.NewTestHandler(t)
		apitest.CreateAdviceProject(t, handler, "NEXT")
		spec := "# Billing exporter\n\nPick the transport.\n"
		issue := testserver.CreateAdviceIssue(t, handler, "NEXT", "Billing exporter transport", &spec)
		actor := apitest.AdviceSessionActor("session-asking-again")
		declinedID := testserver.OpenAskAs(t, handler, issue.Key, "session-asking-again", question)
		apitest.DeclineTheAsk(t, handler, declinedID, note)
		declined := theDeclinedAsk(declinedID)

		asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which store should the exporter write to?", "actor": actor,
		})
		if asked.Code != http.StatusCreated {
			t.Fatalf("the next ask: status=%d body=%s", asked.Code, asked.Body.String())
		}
		testserver.RequireNamesTheDeclinedAsk(t, "the next ask", asked.Body.String(), declined)

		edit := addAnAskBlock(t, handler, issue.PrimaryArtifactID, actor, "window", "Which deployment window?")
		if advice := testserver.AdviceFromResponse(t, http.StatusOK, edit); advice.DecisionBlocksAdded == nil || *advice.DecisionBlocksAdded != 1 {
			t.Fatalf("the edit added %#v ask blocks, want one: %s", advice.DecisionBlocksAdded, edit)
		}
		testserver.RequireNamesTheDeclinedAsk(t, "the edit that added an ask block", edit, declined)

		plain := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]string{{
				"op": "insert", "markdown": "The exporter runs nightly.", "after": "end",
			}},
			"actor": actor,
		})
		if plain.Code != http.StatusOK {
			t.Fatalf("the edit that adds no ask block: status=%d body=%s", plain.Code, plain.Body.String())
		}
		if advice := testserver.AdviceFromResponse(t, plain.Code, plain.Body.String()); advice.IssueStatus != "triage" {
			t.Fatalf("the plain edit's advice = %#v, want the issue's state reported as ever", advice)
		}
		if items, carried := testserver.DeclinedAsksOf(t, "the edit that added no ask block", plain.Body.String()); carried {
			t.Fatalf("an edit that added no ask block carried declined_asks %#v: %s", items, plain.Body.String())
		}

		commented := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Carrying on without an answer.", "actor": actor,
		})
		if commented.Code != http.StatusCreated {
			t.Fatalf("the comment: status=%d body=%s", commented.Code, commented.Body.String())
		}
		if advice := testserver.AdviceFromResponse(t, commented.Code, commented.Body.String()); advice.IssueStatus != "triage" {
			t.Fatalf("the comment's advice = %#v, want the issue's state reported as ever", advice)
		}
		if items, carried := testserver.DeclinedAsksOf(t, "the comment", commented.Body.String()); carried {
			t.Fatalf("a comment carried declined_asks %#v: %s", items, commented.Body.String())
		}
	})

	t.Run("every declined ask of the issue", func(t *testing.T) {
		handler := testserver.NewTestHandler(t)
		apitest.CreateAdviceProject(t, handler, "EACH")
		spec := "# Three refusals\n"
		issue := testserver.CreateAdviceIssue(t, handler, "EACH", "Three declined asks", &spec)
		want := []displaymodel.AdviceDeclinedAsk{
			{Question: "Which transport should the exporter use?", Note: "Whatever the team can run."},
			{Question: "Which store should it write to?", Note: "Not my call."},
			{Question: "Which region holds the replica?", Note: ""},
		}
		for index := range want {
			want[index].ID = testserver.OpenAskAs(t, handler, issue.Key, "session-each", want[index].Question)
			apitest.DeclineTheAsk(t, handler, want[index].ID, want[index].Note)
		}

		asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which window do we deploy in?", "actor": apitest.AdviceSessionActor("session-each"),
		})
		if asked.Code != http.StatusCreated {
			t.Fatalf("the next ask: status=%d body=%s", asked.Code, asked.Body.String())
		}
		items, carried := testserver.DeclinedAsksOf(t, "the ask after three declines", asked.Body.String())
		if !carried || !slices.Equal(items, want) {
			t.Fatalf("declined_asks = %#v, want all three declined asks oldest first %#v", items, want)
		}
	})

	t.Run("the decline its node holds, not its row", func(t *testing.T) {
		handler, database := testserver.NewTestHandlerWithStore(t)
		apitest.CreateAdviceProject(t, handler, "NODE")
		spec := "# Read off the node\n"
		issue := testserver.CreateAdviceIssue(t, handler, "NODE", "Declines its node holds", &spec)
		declinedID := testserver.OpenAskAs(t, handler, issue.Key, "session-node", question)
		apitest.DeclineTheAsk(t, handler, declinedID, note)
		openID := testserver.OpenAskAs(t, handler, issue.Key, "session-node", "Which store should it write to?")
		ctx := t.Context()
		facts.LetRowsDiffer(t, database.Pool)
		if tag, err := database.Pool.Exec(ctx, `update asks set state = 'open', resolution = null where id = $1`, declinedID); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("reopen the row of the declined ask %s alone, as the release before writes it: %v", declinedID, err)
		}
		if tag, err := database.Pool.Exec(ctx, `
			update asks set state = 'resolved',
			       resolution = jsonb_build_object('kind', $2::text, 'reason', 'Not mine to say.', 'actor', jsonb_build_object('kind', 'user', 'id', 'alice'), 'at', now())
			where id = $1`, openID, model.AskResolutionDeclined); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("decline the row of the open ask %s alone, as the release before writes it: %v", openID, err)
		}

		asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which window do we deploy in?", "actor": apitest.AdviceSessionActor("session-node"),
		})
		if asked.Code != http.StatusCreated {
			t.Fatalf("the next ask: status=%d body=%s", asked.Code, asked.Body.String())
		}
		testserver.RequireNamesTheDeclinedAsk(t, "the ask after a decline its node holds and its row does not", asked.Body.String(), theDeclinedAsk(declinedID))
	})

	t.Run("whatever the related-item check answered", func(t *testing.T) {
		handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		apitest.CreateAdviceProject(t, handler, "CROWD")
		words := []string{"zymurvexa", "zymurvexb", "zymurvexc", "zymurvexd"}
		for _, word := range words {
			apitest.CreateSuggestionIssue(t, handler, map[string]any{
				"project": "CROWD", "title": "Filler " + word, "spec": "Filler issue number " + word, "force": true,
			})
		}
		crowding := "Which of " + words[0] + " " + words[1] + " " + words[2] + " " + words[3] + " comes first?"
		spec := "# Crowded\n\nThe check has more to offer than it has room for.\n"
		issue := testserver.CreateAdviceIssue(t, handler, "CROWD", "Crowded suggestions", &spec)
		declinedID := testserver.OpenAskAs(t, handler, issue.Key, "session-crowded", question)
		apitest.DeclineTheAsk(t, handler, declinedID, note)
		declined := theDeclinedAsk(declinedID)

		crowded := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
			"question": crowding, "actor": apitest.AdviceSessionActor("session-crowded"),
		})
		if crowded.Code != http.StatusCreated {
			t.Fatalf("the ask whose check is crowded: status=%d body=%s", crowded.Code, crowded.Body.String())
		}
		suggestions := apitest.DecodeBody[apitest.TestAskWithSuggestions](t, crowded).Advice.Suggestions
		if suggestions.Outcome != searchkit.RelatedFoundForTest || len(suggestions.Related) != searchkit.SuggestionRelatedCountForTest {
			t.Fatalf("suggestions = %+v, want all %d places filled by other items", suggestions, searchkit.SuggestionRelatedCountForTest)
		}
		testserver.RequireNamesTheDeclinedAsk(t, "the ask whose check filled every place", crowded.Body.String(), declined)

		(*api.ServerSuggestionTimeoutForTest(served)) = apitest.SpentRelatedAllowance
		unchecked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which of them comes last?", "actor": apitest.AdviceSessionActor("session-crowded"),
		})
		if unchecked.Code != http.StatusCreated {
			t.Fatalf("the ask whose check was not made: status=%d body=%s", unchecked.Code, unchecked.Body.String())
		}
		if outcome := apitest.DecodeBody[apitest.TestAskWithSuggestions](t, unchecked).Advice.Suggestions.Outcome; outcome != searchkit.RelatedNotMadeForTest {
			t.Fatalf("the check's outcome = %q, want %q", outcome, searchkit.RelatedNotMadeForTest)
		}
		testserver.RequireNamesTheDeclinedAsk(t, "the ask whose check was not made", unchecked.Body.String(), declined)
	})

	t.Run("a failed read leaves the rest of the advice standing", func(t *testing.T) {
		handler, _ := testserver.NewFailingAdviceHandler(t, "declined_asks", 0)
		issueKey, _, blocker := testserver.IssueWithADeclinedAsk(t, handler, "STANDS", "session-standing")

		asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issueKey+"/asks", map[string]any{
			"question": "Which store should the exporter write to?", "actor": apitest.AdviceSessionActor("session-standing"),
		})
		if asked.Code != http.StatusCreated {
			t.Fatalf("the ask whose declined-asks read failed: status=%d body=%s", asked.Code, asked.Body.String())
		}
		advice := testserver.AdviceFromResponse(t, asked.Code, asked.Body.String())
		if advice.IssueStatus != "triage" || advice.SessionWritesSinceHuman != 2 {
			t.Fatalf("advice = %#v, want the issue in triage and two writes since the decline", advice)
		}
		if len(advice.YourOpenAsks) != 1 || advice.YourOpenAsks[0].ID != blocker {
			t.Fatalf("your_open_asks = %#v, want the open ask %q", advice.YourOpenAsks, blocker)
		}
		if advice.LegionManagedStatus == nil || *advice.LegionManagedStatus {
			t.Fatalf("legion_managed_status = %#v, want it answered false", advice.LegionManagedStatus)
		}
		if items, carried := testserver.DeclinedAsksOf(t, "the ask whose declined-asks read failed", asked.Body.String()); carried {
			t.Fatalf("a failed read still emitted declined_asks %#v: %s", items, asked.Body.String())
		}
	})
}

const adviceBoundBytes = 64 * 1024

func TestTheDeclinedAskReminderStaysBoundedWhateverThePeopleWrote(t *testing.T) {
	t.Parallel()
	const declines = 10
	handler := testserver.NewTestHandler(t)
	apitest.CreateAdviceProject(t, handler, "HEAVY")
	spec := "# Ten refusals\n\nEach note is as long as a person may write one.\n"
	issue := testserver.CreateAdviceIssue(t, handler, "HEAVY", "Ten long notes", &spec)
	note := strings.Repeat("x", contracts.DispatchEventBodyMax)
	for index := range declines {
		question := fmt.Sprintf("Which store does exporter %d write to?", index)
		apitest.DeclineTheAsk(t, handler, testserver.OpenAskAs(t, handler, issue.Key, "session-heavy", question), note)
	}

	asked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which window do we deploy in?", "actor": apitest.AdviceSessionActor("session-heavy"),
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("the next ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	items, carried := testserver.DeclinedAsksOf(t, "the ask after ten long declines", asked.Body.String())
	if !carried || len(items) != declines {
		t.Fatalf("declined_asks named %d asks, want all %d of them", len(items), declines)
	}
	var envelope struct {
		Advice json.RawMessage `json:"advice"`
	}
	if err := json.Unmarshal(asked.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode the next ask: %v body=%s", err, asked.Body.String())
	}
	if len(envelope.Advice) > adviceBoundBytes {
		t.Fatalf("the advice of a write that opens a question is %d bytes, want at most %d: the reminder carries every note whole",
			len(envelope.Advice), adviceBoundBytes)
	}
}

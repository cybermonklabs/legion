// write_advice_declined_asks_test.go proves INFRA-1282's R6: a session that opens a question on
// an issue holding a declined ask is told so by the write itself - which question a person
// declined, and what they wrote - so the same question is not put to them again. Only a write
// that opens a question carries it - the ask route, and an edit that adds an ask block - and it
// stands apart from the related-item check beside
// it: no crowding of that check's three places drops it, a check that was not made does not take
// it away, and its own read failing costs the rest of the advice nothing.
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// declinedAsksOf is the declined_asks part of a write's advice and whether the write carried the
// part at all, which a decode into a struct could not tell from an empty list.
func declinedAsksOf(t *testing.T, what, responseBody string) ([]adviceDeclinedAsk, bool) {
	t.Helper()
	raw, carried := rawAdviceFields(t, what, responseBody)["declined_asks"]
	if !carried {
		return nil, false
	}
	var items []adviceDeclinedAsk
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatalf("decode %s declined_asks: %v body=%s", what, err, responseBody)
	}
	return items, true
}

// requireNamesTheDeclinedAsk fails t unless the write's advice names that one declined ask, with
// the question that was asked and the person's note.
func requireNamesTheDeclinedAsk(t *testing.T, what, responseBody string, want adviceDeclinedAsk) {
	t.Helper()
	items, carried := declinedAsksOf(t, what, responseBody)
	if !carried {
		t.Fatalf("%s carried no declined_asks: %s", what, responseBody)
	}
	if len(items) != 1 || items[0] != want {
		t.Fatalf("%s declined_asks = %#v, want the one declined ask %#v", what, items, want)
	}
}

// declineTheAsk closes askID as a person who will not answer it, with their note.
func declineTheAsk(t *testing.T, handler http.Handler, askID, note string) {
	t.Helper()
	declined := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/decline", map[string]any{
		"note": note,
	}, "alice")
	if declined.Code != http.StatusOK {
		t.Fatalf("decline ask %s: status=%d body=%s", askID, declined.Code, declined.Body.String())
	}
}

// issueWithADeclinedAsk is the issue a write's advice reads the declined asks of: an issue in
// triage of a new project, holding one ask a person declined, with their note, and one open ask
// of the same session. The open ask is the session's first write since the decline, which is the
// human event the count of its writes runs from, and your_open_asks has it to lose. It answers
// the issue's key, the declined ask as the advice names it, and the open ask's id.
func issueWithADeclinedAsk(t *testing.T, handler http.Handler, project, session string) (issueKey string, declined adviceDeclinedAsk, open string) {
	t.Helper()
	createAdviceProject(t, handler, project)
	spec := "# A declined ask\n"
	issueKey = createAdviceIssue(t, handler, project, "An issue with a declined ask", &spec).Key
	declined = adviceDeclinedAsk{Question: "Which queue should the importer read from?", Note: "Not mine to say."}
	declined.ID = openAskAs(t, handler, issueKey, session, declined.Question)
	declineTheAsk(t, handler, declined.ID, declined.Note)
	open = openAskAs(t, handler, issueKey, session, "Which region holds the replica?")
	return issueKey, declined, open
}

// addAnAskBlock is the edit a session makes when it puts a question into a document: one more ask
// block at the end of it.
func addAnAskBlock(t *testing.T, handler http.Handler, artifactID string, actor map[string]any, blockID, question string) string {
	t.Helper()
	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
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
	// theDeclinedAsk is the part the write's answer carries, once the person has declined.
	theDeclinedAsk := func(id string) adviceDeclinedAsk {
		return adviceDeclinedAsk{ID: id, Question: question, Note: note}
	}

	// The two writes that open a question name it, and a write that opens none does not,
	// whether it is a comment or an edit that added no ask block: the reminder reaches the agent
	// that is about to ask and nobody else.
	t.Run("the ask route and an edit that adds an ask block, but not a comment or a plain edit", func(t *testing.T) {
		handler := newTestHandler(t)
		createAdviceProject(t, handler, "NEXT")
		spec := "# Billing exporter\n\nPick the transport.\n"
		issue := createAdviceIssue(t, handler, "NEXT", "Billing exporter transport", &spec)
		actor := adviceSessionActor("session-asking-again")
		declinedID := openAskAs(t, handler, issue.Key, "session-asking-again", question)
		declineTheAsk(t, handler, declinedID, note)
		declined := theDeclinedAsk(declinedID)

		asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which store should the exporter write to?", "actor": actor,
		})
		if asked.Code != http.StatusCreated {
			t.Fatalf("the next ask: status=%d body=%s", asked.Code, asked.Body.String())
		}
		requireNamesTheDeclinedAsk(t, "the next ask", asked.Body.String(), declined)

		edit := addAnAskBlock(t, handler, issue.PrimaryArtifactID, actor, "window", "Which deployment window?")
		if advice := adviceFromResponse(t, http.StatusOK, edit); advice.DecisionBlocksAdded == nil || *advice.DecisionBlocksAdded != 1 {
			t.Fatalf("the edit added %#v ask blocks, want one: %s", advice.DecisionBlocksAdded, edit)
		}
		requireNamesTheDeclinedAsk(t, "the edit that added an ask block", edit, declined)

		// R6 asks for the reminder on "an edit of one of the issue's documents that adds an ask
		// block", so an edit that adds none puts no question to anyone: it carries no reminder,
		// and the rest of its advice is answered as ever.
		plain := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]string{{
				"op": "insert", "markdown": "The exporter runs nightly.", "after": "end",
			}},
			"actor": actor,
		})
		if plain.Code != http.StatusOK {
			t.Fatalf("the edit that adds no ask block: status=%d body=%s", plain.Code, plain.Body.String())
		}
		if advice := adviceFromResponse(t, plain.Code, plain.Body.String()); advice.IssueStatus != "triage" {
			t.Fatalf("the plain edit's advice = %#v, want the issue's state reported as ever", advice)
		}
		if items, carried := declinedAsksOf(t, "the edit that added no ask block", plain.Body.String()); carried {
			t.Fatalf("an edit that added no ask block carried declined_asks %#v: %s", items, plain.Body.String())
		}

		commented := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Carrying on without an answer.", "actor": actor,
		})
		if commented.Code != http.StatusCreated {
			t.Fatalf("the comment: status=%d body=%s", commented.Code, commented.Body.String())
		}
		if advice := adviceFromResponse(t, commented.Code, commented.Body.String()); advice.IssueStatus != "triage" {
			t.Fatalf("the comment's advice = %#v, want the issue's state reported as ever", advice)
		}
		if items, carried := declinedAsksOf(t, "the comment", commented.Body.String()); carried {
			t.Fatalf("a comment carried declined_asks %#v: %s", items, commented.Body.String())
		}
	})

	// Every declined ask of the issue, not a page of them: a cap would drop exactly the question
	// the session is about to put again. They come oldest first, the order the read gives.
	t.Run("every declined ask of the issue", func(t *testing.T) {
		handler := newTestHandler(t)
		createAdviceProject(t, handler, "EACH")
		spec := "# Three refusals\n"
		issue := createAdviceIssue(t, handler, "EACH", "Three declined asks", &spec)
		want := []adviceDeclinedAsk{
			{Question: "Which transport should the exporter use?", Note: "Whatever the team can run."},
			{Question: "Which store should it write to?", Note: "Not my call."},
			{Question: "Which region holds the replica?", Note: ""},
		}
		for index := range want {
			want[index].ID = openAskAs(t, handler, issue.Key, "session-each", want[index].Question)
			declineTheAsk(t, handler, want[index].ID, want[index].Note)
		}

		asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which window do we deploy in?", "actor": adviceSessionActor("session-each"),
		})
		if asked.Code != http.StatusCreated {
			t.Fatalf("the next ask: status=%d body=%s", asked.Code, asked.Body.String())
		}
		items, carried := declinedAsksOf(t, "the ask after three declines", asked.Body.String())
		if !carried || !slices.Equal(items, want) {
			t.Fatalf("declined_asks = %#v, want all three declined asks oldest first %#v", items, want)
		}
	})

	// A decline is read off the ask's node, as every read of an answer reads it (R3): an ask its
	// node holds declined is named though its row reads it open, and an ask its row reads declined
	// is not named while its node holds it open. The two differ only while a process of the
	// release before has written the row and the decisions step's catch-up has not yet stated that
	// write on the node; here the row alone is written each way.
	t.Run("the decline its node holds, not its row", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		createAdviceProject(t, handler, "NODE")
		spec := "# Read off the node\n"
		issue := createAdviceIssue(t, handler, "NODE", "Declines its node holds", &spec)
		declinedID := openAskAs(t, handler, issue.Key, "session-node", question)
		declineTheAsk(t, handler, declinedID, note)
		openID := openAskAs(t, handler, issue.Key, "session-node", "Which store should it write to?")
		ctx := t.Context()
		if tag, err := database.Pool.Exec(ctx, `update asks set state = 'open', resolution = null where id = $1`, declinedID); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("reopen the row of the declined ask %s alone, as the release before writes it: %v", declinedID, err)
		}
		if tag, err := database.Pool.Exec(ctx, `
			update asks set state = 'resolved',
			       resolution = jsonb_build_object('kind', $2::text, 'reason', 'Not mine to say.', 'actor', jsonb_build_object('kind', 'user', 'id', 'alice'), 'at', now())
			where id = $1`, openID, model.AskResolutionDeclined); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("decline the row of the open ask %s alone, as the release before writes it: %v", openID, err)
		}

		asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which window do we deploy in?", "actor": adviceSessionActor("session-node"),
		})
		if asked.Code != http.StatusCreated {
			t.Fatalf("the next ask: status=%d body=%s", asked.Code, asked.Body.String())
		}
		requireNamesTheDeclinedAsk(t, "the ask after a decline its node holds and its row does not", asked.Body.String(), theDeclinedAsk(declinedID))
	})

	// The part stands apart from the related-item check's own result: a check that filled all
	// three of its places with other items keeps it, and a check that was not made at all keeps
	// it too.
	t.Run("whatever the related-item check answered", func(t *testing.T) {
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
		createAdviceProject(t, handler, "CROWD")
		// One invented word per filler issue, each held by that issue alone, so the picker
		// chooses them all and every filler is a keyword match: four owners for three places.
		words := []string{"zymurvexa", "zymurvexb", "zymurvexc", "zymurvexd"}
		for _, word := range words {
			createSuggestionIssue(t, handler, map[string]any{
				"project": "CROWD", "title": "Filler " + word, "spec": "Filler issue number " + word, "force": true,
			})
		}
		crowding := "Which of " + words[0] + " " + words[1] + " " + words[2] + " " + words[3] + " comes first?"
		spec := "# Crowded\n\nThe check has more to offer than it has room for.\n"
		issue := createAdviceIssue(t, handler, "CROWD", "Crowded suggestions", &spec)
		declinedID := openAskAs(t, handler, issue.Key, "session-crowded", question)
		declineTheAsk(t, handler, declinedID, note)
		declined := theDeclinedAsk(declinedID)

		crowded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": crowding, "actor": adviceSessionActor("session-crowded"),
		})
		if crowded.Code != http.StatusCreated {
			t.Fatalf("the ask whose check is crowded: status=%d body=%s", crowded.Code, crowded.Body.String())
		}
		suggestions := decodeBody[testAskWithSuggestions](t, crowded).Advice.Suggestions
		if suggestions.Outcome != relatedFound || len(suggestions.Related) != suggestionRelatedCount {
			t.Fatalf("suggestions = %+v, want all %d places filled by other items", suggestions, suggestionRelatedCount)
		}
		requireNamesTheDeclinedAsk(t, "the ask whose check filled every place", crowded.Body.String(), declined)

		// A check that cannot run at all: the allowance ends before its first read.
		served.suggestionTimeout = spentRelatedAllowance
		unchecked := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which of them comes last?", "actor": adviceSessionActor("session-crowded"),
		})
		if unchecked.Code != http.StatusCreated {
			t.Fatalf("the ask whose check was not made: status=%d body=%s", unchecked.Code, unchecked.Body.String())
		}
		if outcome := decodeBody[testAskWithSuggestions](t, unchecked).Advice.Suggestions.Outcome; outcome != relatedNotMade {
			t.Fatalf("the check's outcome = %q, want %q", outcome, relatedNotMade)
		}
		requireNamesTheDeclinedAsk(t, "the ask whose check was not made", unchecked.Body.String(), declined)
	})

	// The read fails on its own: the field is left unset and every other line of the advice is
	// answered as ever, because what the session asked about is not this reminder.
	t.Run("a failed read leaves the rest of the advice standing", func(t *testing.T) {
		handler, _ := newFailingAdviceHandler(t, "declined_asks", 0)
		issueKey, _, blocker := issueWithADeclinedAsk(t, handler, "STANDS", "session-standing")

		asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
			"question": "Which store should the exporter write to?", "actor": adviceSessionActor("session-standing"),
		})
		if asked.Code != http.StatusCreated {
			t.Fatalf("the ask whose declined-asks read failed: status=%d body=%s", asked.Code, asked.Body.String())
		}
		advice := adviceFromResponse(t, asked.Code, asked.Body.String())
		if advice.IssueStatus != "triage" || advice.SessionWritesSinceHuman != 2 {
			t.Fatalf("advice = %#v, want the issue in triage and two writes since the decline", advice)
		}
		if len(advice.YourOpenAsks) != 1 || advice.YourOpenAsks[0].ID != blocker {
			t.Fatalf("your_open_asks = %#v, want the open ask %q", advice.YourOpenAsks, blocker)
		}
		if advice.LegionManagedStatus == nil || *advice.LegionManagedStatus {
			t.Fatalf("legion_managed_status = %#v, want it answered false", advice.LegionManagedStatus)
		}
		if items, carried := declinedAsksOf(t, "the ask whose declined-asks read failed", asked.Body.String()); carried {
			t.Fatalf("a failed read still emitted declined_asks %#v: %s", items, asked.Body.String())
		}
	})
}

// adviceBoundBytes is what the declined-ask reminder of one write may cost the wire. R6 asks
// for every declined ask of the issue by name, so the count of them is not what bounds the
// field; the text of each is. The server cuts both the question and the person's note to the
// head its one reader prints (declinedAskHeadUnits in write_advice.go, held equal to
// QUESTION_HEAD, 200 UTF-16 units, in packages/envoy-client/src/ask-answer.ts), and that
// reader, declinedAskLines in packages/envoy-client/src/related-check.ts, prints what it was
// sent and cuts nothing itself, for the reason its own comment gives: "a note running to 32,000
// units costs the write nothing and the whole of it stands at the ask's link". So the advice
// carries heads, and a person's longest note costs the next question nothing.
const adviceBoundBytes = 64 * 1024

// TestTheDeclinedAskReminderStaysBoundedWhateverThePeopleWrote holds the reminder to a size,
// against the notes a person may actually write: ten declined asks, each note at the bound the
// decline route takes (contracts.DispatchEventBodyMax). It guards against the defect measured
// on 4157f15c, when the read sent every note whole (packages/envoy/internal/dispatch/api/
// write_advice.go, readDeclinedAsks): the write's answer was 322,039 bytes, 321,506 of them the
// advice, of which the reader printed 4,446 characters. Every write that opened a question on
// such an issue paid that, and the cost grew with each decline. The read sends heads now
// (declinedAskHead), and this test fails if they ever go.
func TestTheDeclinedAskReminderStaysBoundedWhateverThePeopleWrote(t *testing.T) {
	t.Parallel()
	const declines = 10
	handler := newTestHandler(t)
	createAdviceProject(t, handler, "HEAVY")
	spec := "# Ten refusals\n\nEach note is as long as a person may write one.\n"
	issue := createAdviceIssue(t, handler, "HEAVY", "Ten long notes", &spec)
	note := strings.Repeat("x", contracts.DispatchEventBodyMax)
	for index := range declines {
		question := fmt.Sprintf("Which store does exporter %d write to?", index)
		declineTheAsk(t, handler, openAskAs(t, handler, issue.Key, "session-heavy", question), note)
	}

	asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which window do we deploy in?", "actor": adviceSessionActor("session-heavy"),
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("the next ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	// R6 first: the bound is kept by cutting each ask's text, never by dropping an ask.
	items, carried := declinedAsksOf(t, "the ask after ten long declines", asked.Body.String())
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

//go:build testhooks

package documents_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func decidedEvents(t *testing.T, database *store.Store, askID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select id::text from events
		where payload->>'id' = $1 and (type = 'ask.answered' or type = 'ask.resolved' and payload->'resolution'->>'kind' = 'declined') order by id desc`, askID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []string
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func idsOf(t *testing.T, answers []listedObject) []string {
	t.Helper()
	ids := []string{}
	for _, answer := range answers {
		ids = append(ids, textOf(t, answer, "id"))
	}
	return ids
}

func givenWords(t *testing.T, answer listedObject) string {
	t.Helper()
	var ask struct {
		Current bool   `json:"current"`
		State   string `json:"state"`
	}
	if err := json.Unmarshal(answer["ask"], &ask); err != nil {
		t.Fatalf("ask is %s: %v", answer["ask"], err)
	}
	return fmt.Sprintf("%s %s text=%s current=%t state=%s artifacts=%d", textOf(t, answer, "outcome"), answer["selected"], answer["text"],
		ask.Current, ask.State, len(artifactsOf(t, answer)))
}

func TestTheAnswersOfAQuestionAreEachOneThatItWasGiven(t *testing.T) {
	t.Parallel()
	t.Run("an answer that another replaced", func(t *testing.T) {
		t.Parallel()
		handler, database := testserver.NewTestHandlerWithStore(t)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answered twice", "A spec")
		ask := apitest.CreateIssueAsk(t, handler, issue.Key, "Which region goes first?")
		first := apitest.AnswerAskV2(t, handler, ask, "alice", map[string]any{"selected": []string{"Yes"}})
		apitest.AnswerAskV2(t, handler, ask, "alice", map[string]any{"selected": []string{"No"}, "text": "The other one.", "expected_answer_at": first.Answer.At})
		answers := answersAbout(t, handler, "ask="+ask)
		if got, want := idsOf(t, answers), decidedEvents(t, database, ask); len(want) != 2 || !slices.Equal(got, want) {
			t.Fatalf("the answers are %v, want the events %v, the newest first", got, want)
		}
		for index, want := range []string{
			`answered ["No"] text="The other one." current=true state=answered artifacts=0`,
			`answered ["Yes"] text=null current=false state=answered artifacts=0`,
		} {
			if got := givenWords(t, answers[index]); got != want {
				t.Errorf("answer %d is %s, want %s", index, got, want)
			}
		}
	})
	t.Run("a decline", func(t *testing.T) {
		t.Parallel()
		handler, database := testserver.NewTestHandlerWithStore(t)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Declined", "A spec")
		ask := apitest.CreateIssueAsk(t, handler, issue.Key, "Which region goes first?")
		declined := apitest.DeclineAskV2(t, handler, ask, "alice")
		answers := answersAbout(t, handler, "ask="+ask)
		if got, want := idsOf(t, answers), decidedEvents(t, database, ask); len(want) != 1 || !slices.Equal(got, want) {
			t.Fatalf("the answers are %v, want the event of the decline %v", got, want)
		}
		if got, want := givenWords(t, answers[0]), `declined [] text=null current=true state=resolved artifacts=0`; got != want {
			t.Errorf("the decline is %s, want %s", got, want)
		}
		if got, want := string(answers[0]["actor"]), encoded(t, declined.Resolution.Actor); got != want {
			t.Errorf("the decline is by %s, want %s", got, want)
		}
	})
	t.Run("an answer whose question was closed after it", func(t *testing.T) {
		t.Parallel()
		handler, database := testserver.NewTestHandlerWithStore(t)
		ask := apitest.CreateIssueAsk(t, handler, apitest.CreateInteractionIssue(t, handler, "TEST", "Answered and closed", "A spec").Key, "Is it tested?")
		apitest.AnswerAskV2(t, handler, ask, "alice", map[string]any{"selected": []string{"Yes"}})
		resolution := model.AskResolution{Kind: "resolved", Reason: "The document moved on.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now().UTC()}
		closed := asks.Recorded(asks.StateResolved, nil, &resolution)
		closed.Who, closed.At, closed.Event = resolution.Actor, resolution.At, graphstore.NoEvent
		apitest.SettleAskAsTheCatchUp(t, database, ask, closed)
		answers := answersAbout(t, handler, "ask="+ask)
		if len(answers) != 1 {
			t.Fatalf("the answers are %s, want the one answer and no entry for the close", encoded(t, answers))
		}
		if got, want := givenWords(t, answers[0]), `answered ["Yes"] text=null current=false state=resolved artifacts=0`; got != want {
			t.Errorf("the answer is %s, want %s", got, want)
		}
	})
	t.Run("an approval request, without the approval that was carried while it stayed open", func(t *testing.T) {
		t.Parallel()
		world := carriedWhileTheRequestStaysOpen(t)
		answers := answersAbout(t, world.handler, "ask="+world.id)
		about := answersAbout(t, world.handler, "artifact="+world.verification)
		if got, want := idsOf(t, answers), idsOf(t, about); len(want) != 1 || !slices.Equal(got, want) {
			t.Fatalf("the answers to the request are %v, want the approval of the Verification %v", got, want)
		}
		for _, artifact := range []string{world.spec, world.verification} {
			artifactNamed(t, answers[0], artifact)
		}
		carried := answersAbout(t, world.handler, "artifact="+world.spec)[1]
		if string(carried["ask_id"]) != strconv.Quote(world.id) || string(carried["carried"]) != "true" {
			t.Errorf("the carried approval has the ask_id %s and carried %s, want the request that it stands under", carried["ask_id"], carried["carried"])
		}
	})
	t.Run("an approval request that a carried approval closed", func(t *testing.T) {
		t.Parallel()
		world := carriedToCloseTheRequest(t)
		answers := answersAbout(t, world.handler, "ask="+world.id)
		if len(answers) != 1 || string(answers[0]["carried"]) != "true" {
			t.Fatalf("the answers to the request are %s, want the one carried approval", encoded(t, answers))
		}
		if artifactNamed(t, answers[0], world.verification); textOf(t, answers[0], "outcome") != "approved" {
			t.Errorf("the carried approval is %s, want approved", answers[0]["outcome"])
		}
	})
}

func TestTheAnswersOfAHiddenQuestionOrIssueAreThoseOfOneThatIsMissing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	asked := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Private.Issue+"/asks",
		map[string]any{"question": "Which region goes first?"}, apitest.ListedPerson)
	apitest.RequireTaken(t, "ask on the private issue", asked, http.StatusCreated)
	ask := apitest.DecodeBody[model.Ask](t, asked).ID
	apitest.AnswerAskV2(t, rig.Handler, ask, apitest.ListedPerson, map[string]any{"text": "The east."})
	for _, one := range []struct {
		filter, hidden, missing string
		code                    apicode.Code
	}{
		{"ask", ask, uuid.NewString(), apicode.AskNotFound},
	} {
		read := func(id, login string) (int, string) {
			t.Helper()
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/answers?"+one.filter+"="+id, nil, login)
			return response.Code, strings.ReplaceAll(response.Body.String(), id, "the id")
		}
		status, hidden := read(one.hidden, apitest.UnlistedPerson)
		missingStatus, missing := read(one.missing, apitest.UnlistedPerson)
		if status != missingStatus || hidden != missing || status != http.StatusNotFound || !strings.Contains(hidden, one.code.Name()) {
			t.Errorf("%s: the hidden one answers %d %s and the missing one %d %s, want both 404 %s", one.filter, status, hidden, missingStatus, missing, one.code.Name())
		}
		if seen := readListedPage(t, rig.Handler, "/api/v2/answers?"+one.filter+"="+one.hidden, apitest.ListedPerson); len(seen.Items) != 1 || seen.Total != 1 {
			t.Errorf("%s: a member of the project reads %s, want the one answer", one.filter, encoded(t, seen.Items))
		}
	}
}

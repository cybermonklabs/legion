//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func requireNewestFirst(t *testing.T, what string, answers []listedObject) {
	t.Helper()
	if !slices.IsSortedFunc(answers, func(one, other listedObject) int {
		if order := timeOf(t, other).Compare(timeOf(t, one)); order != 0 {
			return order
		}
		return strings.Compare(textOf(t, other, "id"), textOf(t, one, "id"))
	}) {
		t.Errorf("%s: %v are not in the descending order of their time and then of their id", what, idsOf(t, answers))
	}
}

func requireOneOfEach(t *testing.T, what string, got, want []string) {
	t.Helper()
	got, want = slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Errorf("%s: the answers are %v, want each of %v once", what, got, want)
	}
}

func TestTheAnswersOfAQuestionAreEachOneThatItWasGiven(t *testing.T) {
	t.Parallel()
	t.Run("an answer that another replaced", func(t *testing.T) {
		t.Parallel()
		handler, database := testserver.NewTestHandlerWithStore(t)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answered twice", "A spec")
		ask := apitest.CreateIssueAsk(t, handler, issue.Key, "Which region goes first?")
		first := apitest.AnswerAskV2(t, handler, ask, "alice", map[string]any{"selected": []string{"Yes"}})
		given := answersAbout(t, handler, "ask="+ask)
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
		for index, answer := range answers {
			var actor model.Actor
			if err := json.Unmarshal(answer["actor"], &actor); err != nil || actor.Kind != "user" || actor.ID != "alice" {
				t.Errorf("answer %d is by %s, want alice: %v", index, answer["actor"], err)
			}
		}
		if before, after := textOf(t, given[0], "id"), textOf(t, answers[1], "id"); before != after {
			t.Errorf("the answer has the id %s before the one that replaced it and %s after, want one id", before, after)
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
		apitest.SettleAskAsRecorded(t, database, ask, closed)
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
		{"issue", rig.Private.Issue, rig.Private.Project + "-9999", apicode.IssueNotFound},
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

// TestTheAnswersOnAnIssueAreServedWhereItsAsksAre reads both lists of one issue,
// before and after the projects of the server change.
func TestTheAnswersOnAnIssueAreServedWhereItsAsksAre(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Decided in a public project", nil)
	asked := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which region goes first?"})
	apitest.RequireTaken(t, "ask on the issue", asked, http.StatusCreated)
	apitest.AnswerAskV2(t, rig.Handler, apitest.DecodeBody[model.Ask](t, asked).ID, apitest.BrokerTestPerson, map[string]any{"text": "The east."})
	token := testserver.PersonalTokenOwnedBy(t, rig.Database, "stranger@example.com", model.ScopePerson)
	holds := func(server string, want int) {
		t.Helper()
		read := func(target string, want int) []listedObject {
			t.Helper()
			response := apitest.BearerTokenRequest(t, rig.Handler, http.MethodGet, target, token, nil)
			if response.Code != want {
				t.Fatalf("%s: GET %s answers %d %s, want %d", server, target, response.Code, response.Body, want)
			}
			return apitest.DecodeBody[listedPage](t, response).Items
		}
		asks, answers := read("/api/v2/issues/"+issue+"/asks", want), read("/api/v2/answers?issue="+issue, want)
		if want == http.StatusOK && (len(asks) != 1 || len(answers) != 1) {
			t.Errorf("%s: the issue holds the asks %s and the answers %s, want one of each", server, encoded(t, asks), encoded(t, answers))
		}
		missing := apitest.BrokerTestProject + "-9999"
		read("/api/v2/issues/"+missing+"/asks", http.StatusNotFound)
		read("/api/v2/answers?issue="+missing, http.StatusNotFound)
	}
	holds("no project is private", http.StatusOK)
	rig.MakePrivate(t)
	holds("one project is private", http.StatusNotFound)
}

func TestTheAnswersOfAnIssueAreThoseOfItsQuestionsAndArtifactsOnceEach(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Decided in many places", "Context\n\n:::ask{#region urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n")
	block := apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"region": "Which region goes first?"})["region"]
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n").Artifact.ID
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "# Notes\n\nOne.\n").Artifact.ID
	elsewhere := apitest.CreateAnswerListIssue(t, handler, "Another issue")

	apitest.ReviewDocument(t, handler, notes, "alice", "approved", "")
	request := apitest.RequestApprovalWithVerification(t, handler, issue.PrimaryArtifactID)
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "changes_requested", "Name the rollback path.")
	apitest.AnswerDecisionBlock(t, handler, block, "alice", []string{"East"}, "", nil)
	twice, declined := apitest.CreateIssueAsk(t, handler, issue.Key, "Is it tested?"), apitest.CreateIssueAsk(t, handler, issue.Key, "Is it needed?")
	first := apitest.AnswerAskV2(t, handler, twice, "alice", map[string]any{"selected": []string{"Yes"}})
	apitest.AnswerAskV2(t, handler, twice, "alice", map[string]any{"selected": []string{"No"}, "expected_answer_at": first.Answer.At})
	apitest.DeclineAskV2(t, handler, declined, "alice")
	apitest.ReviewDocument(t, handler, elsewhere.PrimaryArtifactID, "alice", "approved", "")
	apitest.AnswerAskV2(t, handler, apitest.CreateIssueAsk(t, handler, elsewhere.Key, "Is it elsewhere?"), "alice", map[string]any{"selected": []string{"Yes"}})
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)

	found := func() []string {
		t.Helper()
		var ids []string
		for _, filter := range []string{"ask=" + request.ID, "ask=" + block, "ask=" + twice, "ask=" + declined,
			"artifact=" + issue.PrimaryArtifactID, "artifact=" + verification, "artifact=" + notes} {
			for _, id := range idsOf(t, answersAbout(t, handler, filter)) {
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
		}
		return ids
	}
	listed := readListedPage(t, handler, "/api/v2/answers?limit=200&issue="+issue.Key, "alice")
	if want := found(); len(want) != 6 || listed.Total != len(want) {
		t.Fatalf("the questions and the artifacts hold the answers %v, and the issue %d, want the 6", want, listed.Total)
	}
	requireOneOfEach(t, "the issue", idsOf(t, listed.Items), found())
	requireNewestFirst(t, "the issue", listed.Items)
	for _, answer := range listed.Items {
		if string(answer["ask_id"]) != strconv.Quote(request.ID) {
			continue
		}
		for _, artifact := range []string{issue.PrimaryArtifactID, verification} {
			if got := textOf(t, artifactNamed(t, answer, artifact), "reason"); got != "Name the rollback path." {
				t.Errorf("the request for changes has the reason %q for %s", got, artifact)
			}
		}
	}
	if cut := readListedPage(t, handler, "/api/v2/answers?limit=2&issue="+issue.Key, "alice"); cut.Total != 6 || !slices.Equal(idsOf(t, cut.Items), idsOf(t, listed.Items[:2])) {
		t.Errorf("limit=2 answers %v of %d, want the first two of 6", idsOf(t, cut.Items), cut.Total)
	}

	gone := idsOf(t, answersAbout(t, handler, "artifact="+notes))
	apitest.MarkDeleted(t, database, notes, 1)
	left := readListedPage(t, handler, "/api/v2/answers?limit=200&issue="+issue.Key, "alice")
	if left.Total != 5 || len(left.Items) != 5 || slices.Contains(idsOf(t, left.Items), gone[0]) {
		t.Errorf("once the notes are deleted the issue holds %v of %d, want 5 without the approval of the notes %s", idsOf(t, left.Items), left.Total, gone[0])
	}
}

func TestAnswersOfOneTimeComeInTheOrderOfTheirIds(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Three of one time", "Context\n")
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Context", "Context, revised", 2)
	apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, "Context, revised", "Context", 3)
	answered, declined := apitest.CreateIssueAsk(t, handler, issue.Key, "Is it tested?"), apitest.CreateIssueAsk(t, handler, issue.Key, "Is it needed?")
	apitest.AnswerAskV2(t, handler, answered, "alice", map[string]any{"selected": []string{"Yes"}})
	apitest.DeclineAskV2(t, handler, declined, "alice")
	at := time.Date(2026, 3, 4, 5, 6, 7, 8000, time.UTC)
	for _, statement := range []string{
		`update events set created_at = $1 where type = 'ask.answered'`,
		`update events set payload = jsonb_set(payload, '{resolution,at}', to_jsonb($1::timestamptz)) where type = 'ask.resolved'`,
		`update asks set resolution = jsonb_set(resolution, '{at}', to_jsonb($1::timestamptz)) where resolution is not null`,
		`update artifact_reviews set created_at = $1 where carries_version is not null`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, filter := range []string{"", "issue=" + issue.Key} {
		answers := answersAbout(t, handler, filter)
		var together []listedObject
		for _, answer := range answers {
			if timeOf(t, answer).Equal(at) {
				together = append(together, answer)
			}
		}
		if len(answers) != 4 || len(together) != 3 {
			t.Fatalf("%q answers %s, want four and three of them of one time", filter, encoded(t, answers))
		}
		requireNewestFirst(t, filter, answers)
		for limit := range 5 {
			page := readListedPage(t, handler, "/api/v2/answers?limit="+strconv.Itoa(limit)+"&"+filter, "alice")
			if page.Total != 4 || !slices.Equal(idsOf(t, page.Items), idsOf(t, answers[:limit])) {
				t.Errorf("%q with the limit %d answers %v of %d, want the first %d of %v", filter, limit, idsOf(t, page.Items), page.Total, limit, idsOf(t, answers))
			}
		}
	}
}

type decidedWorld struct {
	handler                    http.Handler
	database                   *store.Store
	root, child, other, carrys string
	at                         []time.Time
}

func newDecidedWorld(t *testing.T) decidedWorld {
	t.Helper()
	handler, database, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := func(project, title, parent string) model.Issue {
		t.Helper()
		created := apitest.CreateIssue(t, handler, map[string]string{"project": project, "title": title, "spec": "Context\n"}, "alice")
		if parent != "" {
			apitest.RequireTaken(t, "place "+title, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"parent": parent}, "alice"), http.StatusOK)
		}
		return created
	}
	for _, project := range []string{"TEST", "OTHER"} {
		made := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project + " project"}, "alice")
		apitest.RequireTaken(t, "create "+project, made, http.StatusCreated)
	}
	root := issue("TEST", "The root", "")
	child := issue("TEST", "The child", root.Key)
	other := issue("OTHER", "The other project", "")
	document := testserver.CreateProjectDocument(t, handler, "OTHER", "A file of its own", "# A file\n").ID
	token := apitest.MintPersonalToken(t, handler, "alice", "decider", []string{model.ScopePerson, model.ScopeApprove}).Token
	w := decidedWorld{handler: handler, database: database, root: root.Key, child: child.Key, other: other.Key}
	for _, place := range []struct{ asks, artifact string }{
		{"/api/v1/issues/" + root.Key, root.PrimaryArtifactID}, {"/api/v1/issues/" + child.Key, child.PrimaryArtifactID},
		{"/api/v1/issues/" + other.Key, other.PrimaryArtifactID}, {"/api/v1/artifacts/" + document, document},
	} {
		send := func(what, method, target string, body map[string]any, taken int) {
			t.Helper()
			if place.artifact == child.PrimaryArtifactID {
				apitest.RequireTaken(t, what+" through the token", apitest.AgentRequest(t, handler, method, target, body, token), taken)
				return
			}
			apitest.RequireTaken(t, what, apitest.DispatchRequest(t, handler, method, target, body, "alice"), taken)
		}
		for _, state := range []map[string]any{{"state": "answered", "text": "An answer.", "expected_edited_at": nil}, {"state": "declined", "reason": "Not now."}} {
			asked := apitest.SessionRequest(t, handler, http.MethodPost, place.asks+"/asks", map[string]any{"question": "What of " + fmt.Sprint(state["state"]) + "?", "actor": apitest.SessionActor()})
			apitest.RequireTaken(t, "ask at "+place.asks, asked, http.StatusCreated)
			send("decide at "+place.asks, http.MethodPut, "/api/v2/asks/"+apitest.DecodeBody[model.Ask](t, asked).ID+"/state", state, http.StatusOK)
		}
		send("review "+place.artifact, http.MethodPost, "/api/v2/artifacts/"+place.artifact+"/reviews", map[string]any{"state": "changes_requested", "reason": "Name the path."}, http.StatusCreated)
	}
	commented := apitest.CreateIssueAsk(t, handler, root.Key, "What is a reply?")
	apitest.RequireTaken(t, "reply", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+root.Key+"/comments", map[string]any{"body": "A reply, not an answer.", "ask_id": commented}, "alice"), http.StatusCreated)
	apitest.AnswerAskV2(t, handler, commented, "bob", map[string]any{"selected": []string{"Yes"}})
	w.carrys = w.carriedUnderAnOpenRequest(t)
	for _, answer := range answersAbout(t, handler, "") {
		w.at = append(w.at, timeOf(t, answer))
	}
	return w
}

func (w decidedWorld) carriedUnderAnOpenRequest(t *testing.T) string {
	t.Helper()
	issue := apitest.CreateIssue(t, w.handler, map[string]string{"project": "TEST", "title": "Carried while open", "spec": "Context\n"}, "alice")
	apitest.UploadDocument(t, w.handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")
	apitest.ReviewDocument(t, w.handler, issue.PrimaryArtifactID, "alice", "approved", "")
	apitest.ReviseDocument(t, w.handler, issue.PrimaryArtifactID, "Context", "Context, revised", 2)
	apitest.RequestApprovalWithVerification(t, w.handler, issue.PrimaryArtifactID)
	apitest.ReviseDocument(t, w.handler, issue.PrimaryArtifactID, "Context, revised", "Context", 3)
	return issue.Key
}

func (w decidedWorld) inTheOldLists(t *testing.T, query string) []string {
	t.Helper()
	ids := []string{}
	for _, answer := range readListedPage(t, w.handler, "/api/v2/me/answers?limit=100&"+query, "alice").Items {
		if textOf(t, answer, "kind") == "answer" {
			ids = append(ids, string(answer["answer_event_id"]))
		}
	}
	return append(ids, idsOf(t, readListedPage(t, w.handler, "/api/v2/me/reviews?limit=100&"+query, "alice").Items)...)
}

func TestMyOwnAnswersAreThoseOfTheOldListsAndTheDeclines(t *testing.T) {
	t.Parallel()
	w := newDecidedWorld(t)
	at := func(when time.Time) string { return url.QueryEscape(when.Format(time.RFC3339Nano)) }
	middle := w.at[len(w.at)/2]
	for _, one := range []struct {
		query                     string
		old, declined, underOpens int
	}{
		{"", 9, 4, 1},
		{"project=TEST", 5, 2, 1},
		{"project=OTHER", 4, 2, 0},
		{"project=TEST&project=OTHER", 9, 4, 1},
		{"project=NONE", 0, 0, 0},
		{"root=" + w.root, 4, 2, 0},
		{"root=" + w.child, 2, 1, 0},
		{"root=" + w.carrys, 1, 0, 1},
		{"through_token=true", 2, 1, 0},
		{"through_token=false", 7, 3, 1},
		{"token_name=decider", 2, 1, 0},
		{"token_name=another", 0, 0, 0},
		{"project=TEST&root=" + w.root + "&token_name=decider", 2, 1, 0},
		{"from=" + at(middle), -1, -1, -1},
		{"to=" + at(middle), -1, -1, -1},
		{"from=" + at(middle) + "&to=" + at(middle.Add(time.Microsecond)), -1, -1, -1},
	} {
		page := readListedPage(t, w.handler, "/api/v2/answers?limit=200&"+one.query, "alice")
		requireNewestFirst(t, one.query, page.Items)
		old, rest := w.inTheOldLists(t, one.query), map[string]int{}
		for _, answer := range page.Items {
			id := textOf(t, answer, "id")
			if at := slices.Index(old, id); at >= 0 {
				old = slices.Delete(old, at, at+1)
				rest["old"]++
				continue
			}
			if _, err := uuid.Parse(id); err == nil && string(answer["carried"]) == "true" && string(answer["ask_id"]) != "null" {
				rest["carried under a request"]++
				continue
			}
			rest[textOf(t, answer, "outcome")]++
		}
		if len(old) != 0 {
			t.Errorf("%q leaves out %v, which the old lists hold", one.query, old)
		}
		if page.Total != len(page.Items) || rest["old"]+rest["declined"]+rest["carried under a request"] != len(page.Items) {
			t.Errorf("%q answers %d of %d: %v", one.query, len(page.Items), page.Total, rest)
		}
		if one.old >= 0 && (rest["old"] != one.old || rest["declined"] != one.declined || rest["carried under a request"] != one.underOpens) {
			t.Errorf("%q answers %v, want %d of the old lists, %d declines and %d carried under a request", one.query, rest, one.old, one.declined, one.underOpens)
		}
	}
	for index, when := range w.at {
		from, to := readListedPage(t, w.handler, "/api/v2/answers?limit=200&from="+at(when), "alice"), readListedPage(t, w.handler, "/api/v2/answers?limit=200&to="+at(when), "alice")
		if len(from.Items)+len(to.Items) != len(w.at) || len(from.Items) < index+1 {
			t.Errorf("from %s are %d and to it %d, want the %d cut in two, with that moment in the first part", when, len(from.Items), len(to.Items), len(w.at))
		}
	}
}

func TestEachOfMyOwnAnswersSaysWhereItStandsAndWhoGaveIt(t *testing.T) {
	t.Parallel()
	w := newDecidedWorld(t)
	places, outcomes := map[string]int{}, map[string]int{}
	for _, answer := range answersAbout(t, w.handler, "") {
		var root, project string
		if answer["root"] != nil {
			root, project = textOf(t, answer, "root"), textOf(t, answer, "project")
		}
		places[project+" "+root]++
		var token struct {
			Name   string   `json:"token_name"`
			Scopes []string `json:"scopes"`
		}
		if answer["through_token"] != nil {
			if err := json.Unmarshal(answer["through_token"], &token); err != nil {
				t.Fatal(err)
			}
			if token.Name != "decider" || !slices.Equal(token.Scopes, []string{model.ScopePerson, model.ScopeApprove}) {
				t.Errorf("the answer came through %s, want the token decider with its two scopes", answer["through_token"])
			}
			outcomes[textOf(t, answer, "outcome")]++
		}
		if string(answer["by_person"]) != "true" {
			t.Errorf("the answer %s is not by a person, want by_person true also through a token", answer["id"])
		}
		if textOf(t, answer, "outcome") == "declined" && textOf(t, answer, "text") != "Not now." {
			t.Errorf("the decline says %s, want the reason", answer["text"])
		}
	}
	if want := map[string]int{"TEST " + w.root: 6, "OTHER " + w.other: 3, " ": 3, "TEST " + w.carrys: 2}; !mapsEqual(places, want) {
		t.Errorf("the answers stand at %v, want %v", places, want)
	}
	if want := map[string]int{"answered": 1, "declined": 1, "changes_requested": 1}; !mapsEqual(outcomes, want) {
		t.Errorf("through the token came %v, want %v", outcomes, want)
	}
}

func mapsEqual(one, other map[string]int) bool {
	if len(one) != len(other) {
		return false
	}
	for key, value := range one {
		if other[key] != value {
			return false
		}
	}
	return true
}

func TestMyOwnAnswersHoldWhatMyReviewsHoldOfADeletedArtifact(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A deleted file", "A spec")
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "# Notes\n\nOne.\n").Artifact.ID
	apitest.ReviewDocument(t, handler, notes, "alice", "approved", "")
	apitest.MarkDeleted(t, database, notes, 1)
	reviews, answers := readListedPage(t, handler, "/api/v2/me/reviews", "alice"), readListedPage(t, handler, "/api/v2/answers", "alice")
	if len(reviews.Items) != 1 || answers.Total != 1 || !slices.Equal(idsOf(t, answers.Items), idsOf(t, reviews.Items)) {
		t.Fatalf("my answers are %s and my reviews %s, want the one review in both", encoded(t, answers.Items), encoded(t, reviews.Items))
	}
	artifactNamed(t, answers.Items[0], notes)
}

func TestTheParentsApprovalsOfMyIssuesAreAmongMyAnswers(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	child, verification := f.ChildWithParentApprovals(t)
	assigned := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"assignee": "alice"}, "alice")
	apitest.RequireTaken(t, "assign the child", assigned, http.StatusOK)
	var given []listedObject
	for _, answer := range answersAbout(t, f.Rig.Handler, "") {
		if textOf(t, answer, "kind") == "parent_owner" {
			given = append(given, answer)
		}
	}
	if len(given) != 1 {
		t.Fatalf("my answers hold the parent's approvals %s, want one for both artifacts", encoded(t, given))
	}
	artifactNamed(t, given[0], child.PrimaryArtifactID)
	artifactNamed(t, given[0], verification.Artifact.ID)
	if string(given[0]["by_person"]) != "false" || textOf(t, given[0], "parent_issue_key") != f.Parent.Key {
		t.Errorf("the parent's approval is by_person %s of the parent %s, want false of %s", given[0]["by_person"], given[0]["parent_issue_key"], f.Parent.Key)
	}
}

func TestMyOwnAnswersAreForMeAlone(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	for _, document := range []string{rig.Private.Document, rig.Public.Document} {
		apitest.ReviewDocument(t, rig.Handler, document, apitest.ListedPerson, "approved", "")
	}
	both := readListedPage(t, rig.Handler, "/api/v2/answers", apitest.ListedPerson)
	if both.Total != 2 || len(both.Items) != 2 {
		t.Fatalf("the giver reads %s, want both approvals", encoded(t, both.Items))
	}
	if others := readListedPage(t, rig.Handler, "/api/v2/answers", apitest.UnlistedPerson); others.Total != 0 || others.Items == nil || len(others.Items) != 0 {
		t.Errorf("another person reads %s of %d, want none of them", encoded(t, others.Items), others.Total)
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "restricted", "")
	refused := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/answers", nil, apitest.ListedPerson)
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.RestrictedMember.Name() {
		t.Errorf("a restricted member is answered %d %s, want 403 %s", refused.Code, refused.Body, apicode.RestrictedMember.Name())
	}
	if about := readListedPage(t, rig.Handler, "/api/v2/answers?artifact="+rig.Private.Document, apitest.ListedPerson); about.Total != 1 {
		t.Errorf("a restricted member whom the project names reads %d answers about its artifact, want 1", about.Total)
	}
	shared := apitest.SessionRequest(t, rig.Handler, http.MethodGet, "/api/v2/answers", nil)
	if code, _ := testserver.RefusalOf(t, shared); shared.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() {
		t.Errorf("a caller who is no person is answered %d %s, want 403 %s", shared.Code, shared.Body, apicode.OAuthScopeRequired.Name())
	}
}

func TestTheAnswersAreReadInOneSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
	writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	for nth, filter := range []string{"", "type=answer", "type=decline", "type=review", "ask=", "artifact=", "issue="} {
		project := "HUSH" + string(rune('A'+nth))
		ofOne := strings.HasSuffix(filter, "=")
		issue := apitest.CreateInteractionIssue(t, writer, project, "Release checklist", "A spec")
		answered, declined := apitest.CreateIssueAsk(t, writer, issue.Key, "Is it ready?"), apitest.CreateIssueAsk(t, writer, issue.Key, "Is it late?")
		switch filter {
		case "ask=":
			filter += answered
		case "artifact=":
			filter += issue.PrimaryArtifactID
		case "issue=":
			filter += issue.Key
		}
		decided := false
		commits.Arm(func() {
			apitest.AnswerAskV2(t, writer, answered, "bob", map[string]any{"selected": []string{"Yes"}})
			apitest.DeclineAskV2(t, writer, declined, "bob")
			apitest.ReviewDocument(t, writer, issue.PrimaryArtifactID, "bob", "approved", "")
			testserver.MakeProjectPrivate(t, database, deps, project)
			decided = true
		})
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/answers?"+filter, nil, "bob")
		if !decided {
			t.Fatalf("%q: nothing was decided while the request read what bob sees", filter)
		}
		if none := `{"items":[],"total":0}`; ofOne && response.Code != http.StatusNotFound || !ofOne && strings.TrimSpace(response.Body.String()) != none {
			t.Errorf("%q answers %d %s, want nothing of the project that bob does not see", filter, response.Code, response.Body)
		}
		if given := readListedPage(t, handler, "/api/v2/answers?issue="+issue.Key, "alice"); given.Total != 3 {
			t.Errorf("%q: the owner of the project reads %d answers, want bob's three", filter, given.Total)
		}
	}
}

func TestTheAnswersTakeOneTargetAndFiltersWithoutOneAlone(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "One target", "A spec")
	for query, want := range map[string]apicode.Code{
		"issue=" + issue.Key + "&artifact=" + issue.PrimaryArtifactID: apicode.InvalidQuery,
		"issue=" + issue.Key + "&project=TEST":                        apicode.InvalidQuery,
		"artifact=" + issue.PrimaryArtifactID + "&token_name=decider": apicode.InvalidQuery,
		"from=2027-01-02T00:00:00Z&to=2027-01-01T00:00:00Z":           apicode.InvalidInput,
		"project=":                       apicode.InvalidInput,
		"root=":                          apicode.InvalidInput,
		"token_name=%20":                 apicode.InvalidInput,
		"from=yesterday":                 apicode.InvalidQuery,
		"since=2027-01-01":               apicode.QueryKeyUnknown,
		"type=reply":                     apicode.InvalidQuery,
		"type=":                          apicode.InvalidQuery,
		"type=answer&issue=" + issue.Key: apicode.InvalidQuery,
		"type=review&artifact=" + issue.PrimaryArtifactID: apicode.InvalidQuery,
		"type=decline&ask=" + uuid.NewString():            apicode.InvalidQuery,
		"kind=reply":                                      apicode.QueryKeyUnknown,
		"limit=201":                                       apicode.InvalidLimit,
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/answers?"+query, nil, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != want.Name() {
			t.Errorf("GET /api/v2/answers?%s: %d %s, want 400 %s", query, response.Code, response.Body, want.Name())
		}
		if strings.HasPrefix(query, "type=") && !strings.Contains(response.Body.String(), "type") {
			t.Errorf("GET /api/v2/answers?%s: %s does not name type", query, response.Body)
		}
	}
}

func TestMyOwnAnswersOfATypeAreThoseThatTheTypeNames(t *testing.T) {
	t.Parallel()
	w := newDecidedWorld(t)
	var answers, declines []string
	for _, answer := range readListedPage(t, w.handler, "/api/v2/me/answers?limit=100", "alice").Items {
		if textOf(t, answer, "kind") == "answer" {
			answers = append(answers, string(answer["answer_event_id"]))
		}
	}
	reviews := idsOf(t, readListedPage(t, w.handler, "/api/v2/me/reviews?limit=100", "alice").Items)
	all := readListedPage(t, w.handler, "/api/v2/answers?limit=200", "alice")
	for _, answer := range all.Items {
		if id := textOf(t, answer, "id"); string(answer["carried"]) == "true" && !slices.Contains(reviews, id) {
			reviews = append(reviews, id)
		} else if textOf(t, answer, "outcome") == "declined" {
			declines = append(declines, id)
		}
	}
	if len(answers) != 4 || len(declines) != 4 || len(reviews) != 6 || all.Total != 14 {
		t.Fatalf("alice gave %d answers, %d declines and %d reviews, and the list counts %d, want 4, 4, 6 and 14", len(answers), len(declines), len(reviews), all.Total)
	}
	for _, one := range []struct {
		query string
		types []string
		want  []string
	}{
		{"type=answer", []string{"answer"}, answers},
		{"type=decline", []string{"decline"}, declines},
		{"type=review", []string{"review"}, reviews},
		{"type=answer&type=decline", []string{"answer", "decline"}, slices.Concat(answers, declines)},
		{"type=review&type=answer&type=decline", []string{"answer", "decline", "review"}, slices.Concat(answers, declines, reviews)},
	} {
		page := readListedPage(t, w.handler, "/api/v2/answers?limit=200&"+one.query, "alice")
		requireOneOfEach(t, one.query, idsOf(t, page.Items), one.want)
		requireNewestFirst(t, one.query, page.Items)
		for _, answer := range page.Items {
			if got := textOf(t, answer, "type"); !slices.Contains(one.types, got) {
				t.Errorf("%s holds %s of the type %s", one.query, answer["id"], got)
			}
		}
		if page.Total != len(one.want) {
			t.Errorf("%s counts %d, want %d", one.query, page.Total, len(one.want))
		}
		if cut := readListedPage(t, w.handler, "/api/v2/answers?limit=1&"+one.query, "alice"); cut.Total != len(one.want) || !slices.Equal(idsOf(t, cut.Items), idsOf(t, page.Items[:1])) {
			t.Errorf("%s with the limit 1 answers %v of %d, want the first of %d", one.query, idsOf(t, cut.Items), cut.Total, len(one.want))
		}
		if none := readListedPage(t, w.handler, "/api/v2/answers?limit=0&"+one.query, "alice"); none.Total != len(one.want) || len(none.Items) != 0 {
			t.Errorf("%s with the limit 0 answers %d of %d, want none of %d", one.query, len(none.Items), none.Total, len(one.want))
		}
	}
	if within := readListedPage(t, w.handler, "/api/v2/answers?type=decline&root="+w.root+"&token_name=decider", "alice"); within.Total != 1 || len(within.Items) != 1 || textOf(t, within.Items[0], "type") != "decline" {
		t.Errorf("the declines under the root through the token are %s of %d, want one", encoded(t, within.Items), within.Total)
	}
}

func TestADeclineIsOneRowWithTheTimeOfItsQuestionInEachList(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Declined once", "A spec")
	document := testserver.CreateProjectDocument(t, handler, "TEST", "A file of its own", "# A file\n").ID
	onDocument := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/asks", map[string]any{"question": "Is it needed there?", "actor": apitest.SessionActor()})
	apitest.RequireTaken(t, "ask on the document", onDocument, http.StatusCreated)
	onIssue := apitest.CreateIssueAsk(t, handler, issue.Key, "Is it needed?")
	for index, ask := range []string{onIssue, apitest.DecodeBody[model.Ask](t, onDocument).ID} {
		apitest.DeclineAskV2(t, handler, ask, "alice")
		shown := time.Date(2026, 3, 4, 5, 6, 7+index, 123456789, time.UTC)
		for _, statement := range []string{
			`update asks set resolution = jsonb_set(resolution, '{at}', to_jsonb($2::text)) where id::text = $1`,
			`update events set payload = jsonb_set(payload, '{resolution,at}', to_jsonb($2::text)) where type = 'ask.resolved' and payload->>'id' = $1`,
		} {
			if _, err := database.Pool.Exec(t.Context(), statement, ask, shown.Format(time.RFC3339Nano)); err != nil {
				t.Fatal(err)
			}
		}
		lists := []string{"ask=" + ask}
		if ask == onIssue {
			lists = append(lists, "issue="+issue.Key)
		}
		own := readListedPage(t, handler, "/api/v2/answers?type=decline&limit=1", "alice").Items[0]
		if got, want := timeOf(t, own), shown.Round(time.Microsecond); !got.Equal(want) {
			t.Errorf("the decline of %s has the time %s, want the %s of its question", ask, got, want)
		}
		for _, field := range []string{"project", "root"} {
			delete(own, field)
		}
		for _, list := range lists {
			if listed := answersAbout(t, handler, list); len(listed) != 1 || encoded(t, listed[0]) != encoded(t, own) {
				t.Errorf("%s lists the decline as %s, and the caller's own list as %s, want one row in both", list, encoded(t, listed), encoded(t, own))
			}
		}
		at := url.QueryEscape(textOf(t, own, "created_at"))
		if from := readListedPage(t, handler, "/api/v2/answers?from="+at, "alice"); from.Total != 1 || textOf(t, from.Items[0], "ask_id") != ask {
			t.Errorf("from the time that the decline shows are %s, want the decline", encoded(t, from.Items))
		}
		if to := readListedPage(t, handler, "/api/v2/answers?to="+at, "alice"); to.Total != index {
			t.Errorf("before the time that the decline shows are %s, want the %d before it", encoded(t, to.Items), index)
		}
	}
}

func TestADeclineAfterAWithdrawalIsTheEventOfTheDecline(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ask := apitest.CreateIssueAsk(t, handler, apitest.CreateInteractionIssue(t, handler, "TEST", "Closed twice", "A spec").Key, "Is it needed?")
	apitest.DeclineAskV2(t, handler, ask, "alice")
	event := decidedEvents(t, database, ask)[0]
	if _, err := database.Pool.Exec(t.Context(), `
		insert into events (id, issue_key, seq, type, actor, payload, notify, created_at)
		select (select min(id) from events) - 1, issue_key, (select max(seq) + 1 from events other where other.issue_key = events.issue_key), type, actor,
		       jsonb_set(jsonb_set(payload, '{resolution,kind}', '"withdrawn"'), '{resolution,at}', '"2026-03-04T05:06:07Z"'), false, created_at - interval '1 day'
		from events where id::text = $1`, event); err != nil {
		t.Fatal(err)
	}
	for _, list := range []string{"", "type=decline", "ask=" + ask} {
		if got := idsOf(t, answersAbout(t, handler, list)); !slices.Equal(got, []string{event}) {
			t.Errorf("%q answers the events %v, want the decline %s alone", list, got, event)
		}
	}
}

type sentStatements struct {
	storetest.StatementArgsRecorder
}

func (sent *sentStatements) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		sent.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: queued.SQL, Args: queued.Arguments})
	}
	return ctx
}

func (*sentStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*sentStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func listOfThree(t *testing.T) (*sentStatements, http.Handler, *store.Store) {
	t.Helper()
	sent := &sentStatements{}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: sent})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Found by an index", "A spec")
	apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
	apitest.DeclineAskV2(t, handler, apitest.CreateIssueAsk(t, handler, issue.Key, "Is it needed?"), "alice")
	apitest.AnswerAskV2(t, handler, apitest.CreateIssueAsk(t, handler, issue.Key, "Is it tested?"), "alice", map[string]any{"selected": []string{"Yes"}})
	return sent, handler, database
}

func ownReads() map[string][]string {
	return map[string][]string{
		"answer":  {"from person_answers mine", "counted.total"},
		"decline": {"'declined'", "user_threads_login(a.row_resolution", "counted.total"},
		"review":  {"from artifact_reviews review", "review.carries_version is not null", "counted.reviews"},
	}
}

func TestAListOfOneTypeSendsNoReadOfAnother(t *testing.T) {
	t.Parallel()
	sent, handler, _ := listOfThree(t)
	for _, one := range []struct {
		query string
		reads []string
	}{
		{"", []string{"answer", "decline", "review"}},
		{"type=answer", []string{"answer"}},
		{"type=decline", []string{"decline"}},
		{"type=review", []string{"review"}},
		{"type=answer&type=review", []string{"answer", "review"}},
	} {
		before := map[string]int{}
		for kind, holds := range ownReads() {
			before[kind] = len(sent.Matching(holds...))
		}
		if answers := answersAbout(t, handler, one.query); len(answers) != len(one.reads) {
			t.Errorf("%q answers %s, want one of each of %v", one.query, encoded(t, answers), one.reads)
		}
		for kind, holds := range ownReads() {
			want := 0
			if slices.Contains(one.reads, kind) {
				want = 1
			}
			if got := len(sent.Matching(holds...)) - before[kind]; got != want {
				t.Errorf("%q sends %d reads of the type %s, want %d", one.query, got, kind, want)
			}
		}
	}
}

func TestMyOwnAnswersAreFoundByTheirIndexes(t *testing.T) {
	t.Parallel()
	sent, handler, database := listOfThree(t)
	if answers := answersAbout(t, handler, ""); len(answers) != 3 {
		t.Fatalf("alice's answers are %s, want three", encoded(t, answers))
	}
	for kind, indexes := range map[string][]string{
		"answer":  {"person_answers_page"},
		"decline": {"asks_declined_by"},
		"review":  {"artifact_reviews_person_newest", "artifact_reviews_carried_under_request"},
	} {
		found := sent.Matching(ownReads()[kind]...)
		if len(found) != 1 {
			t.Errorf("%d statements read the type %s, want 1", len(found), kind)
			continue
		}
		var encoded []byte
		if err := storetest.Planned(t, database.Pool, storetest.IndexScan).
			QueryRow(t.Context(), "explain (format json) "+found[0].SQL, found[0].Args...).Scan(&encoded); err != nil {
			t.Fatalf("explain the read of the type %s: %v", kind, err)
		}
		var plans []struct {
			Plan json.RawMessage `json:"Plan"`
		}
		if err := json.Unmarshal(encoded, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("decode the plan of the type %s: %v (%s)", kind, err, encoded)
		}
		for _, index := range indexes {
			if !apitest.PlanReadsIndex(t, plans[0].Plan, index) {
				t.Errorf("the read of the type %s does not go through %s:\n%s", kind, index, encoded)
			}
		}
	}
}

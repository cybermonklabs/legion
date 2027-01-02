//go:build testhooks

package asks_test

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

const (
	askingInBothProjects = "session-asks-in-both-projects"
	wordOfEveryAnswer    = "settlement"
)

type answeredProject struct {
	apitest.ProjectFixture
	spec, block, closed, reopened string
	asked, waiting, declined      string
	session                       string
	marks                         []string
	shortAnswer                   string
}

func answerEveryWay(t *testing.T, rig *testserver.BrokerTokenRig, of apitest.ProjectFixture, word string) answeredProject {
	t.Helper()
	decider, follower := "decider-"+word+"@example.com", "session-follows-"+word
	testserver.SeedMember(t, rig.Database, rig.Deps, decider, "full", "")
	said := func(what string) string { return "The " + wordOfEveryAnswer + " " + word + " " + what + "." }
	put := func(what, method, target, login string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.WantStatus(t, what+" in "+of.Key, apitest.DispatchRequest(t, rig.Handler, method, target, body, login), http.StatusOK)
	}
	answer := func(ask, login, what string, replaces *string) string {
		t.Helper()
		body := map[string]any{"text": said(what), "expected_edited_at": nil}
		if replaces != nil {
			body["expected_answer_at"] = *replaces
		}
		return apitest.DecodeBody[struct {
			Answer struct {
				At string `json:"at"`
			} `json:"answer"`
		}](t, put(what, http.MethodPost, "/api/v1/asks/"+ask+"/answer", login, body)).Answer.At
	}
	open := func(issue, what string) string {
		t.Helper()
		return testserver.OpenAskAs(t, rig.Handler, issue, askingInBothProjects, "Is it "+word+" "+what+"?")
	}

	first := answer(of.Ask, apitest.SightOutsider, "first", nil)
	answer(of.Ask, apitest.SightOutsider, "second", &first)
	replied := open(of.Issue, "answered")
	apitest.ReplyToAskAs(t, rig.Handler, of.Issue, replied, follower, "A remark on it.")
	for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
		apitest.WantStatus(t, login+" replies in "+of.Key, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+of.Issue+"/comments",
			map[string]any{"body": "I take part in " + word + ".", "ask_id": replied}, login), http.StatusCreated)
	}
	byControl, byAgent := open(of.Issue, "answered by a member"), open(of.Issue, "answered by an agent")
	answer(byControl, apitest.SightControl, "from a member", nil)
	agent := testserver.NewPersonsAgent(t, rig, decider, of.Key)
	apitest.WantStatus(t, "an agent answers in "+of.Key, rig.Serve(agent.Broker.Presenting(t, http.MethodPost, "/api/v1/asks/"+byAgent+"/answer", agent.Token,
		map[string]any{"text": said("from an agent"), "expected_edited_at": nil})), http.StatusOK)
	answer(replied, decider, "third", nil)
	apitest.ReplyToAskAs(t, rig.Handler, of.Issue, replied, follower, "A later remark on it.")
	event := apitest.AnswerEventIDsOf(t, rig.Database, replied)[0]
	for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
		agreeWith(t, rig.Handler, login, replied, event, true)
	}

	resolved, declined, waiting := open(of.Issue, "resolved"), open(of.Issue, "declined"), open(of.Issue, "waiting")
	put("resolve", http.MethodPost, "/api/v1/asks/"+resolved+"/resolve", decider, map[string]any{"kind": "resolved", "reason": said("resolved")})
	put("decline", http.MethodPost, "/api/v1/asks/"+declined+"/decline", decider, map[string]any{"note": said("declined")})

	spec := apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, put("read the issue", http.MethodGet, "/api/v1/issues/"+of.Issue, "alice", nil)).PrimaryArtifactID
	block := "way-" + word
	blockAsk := apitest.WriteBlockAsk(t, rig.Handler, of.Issue, spec, block,
		strings.Replace(apitest.TransportAsk, "#decision", "#"+block, 1), "Which transport?")
	answer(blockAsk, decider, "in a block", nil)
	onDocument := apitest.CreateSnoozeAsk(t, rig.Handler, "/api/v2/artifacts/"+of.Document+"/asks", "Is it "+word+" on a document?")
	answer(onDocument, decider, "on a document", nil)
	session := "session-asks-in-" + strings.ToLower(of.Key)
	ofSession := testserver.OpenAskAs(t, rig.Handler, of.Issue, session, "Is it "+word+" asked by another session?")
	answer(ofSession, decider, "to another session", nil)

	other := apitest.CreatedIssue(t, "file "+of.Key+"'s issue to reopen", rig.AsPerson(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": of.Key, "title": "To close and to open again", "force": true})).Key
	reopened := open(other, "reopened")
	apitest.CloseIssue(t, rig.Handler, other)
	put("reopen", http.MethodPatch, "/api/v2/issues/"+other, "alice", map[string]any{"status": "todo"})
	withdrawn := apitest.CreatedIssue(t, "file "+of.Key+"'s issue to close", rig.AsPerson(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": of.Key, "title": "To close", "force": true})).Key
	ended := open(withdrawn, "withdrawn")
	apitest.CloseIssue(t, rig.Handler, withdrawn)

	return answeredProject{ProjectFixture: of, spec: spec, block: block, closed: withdrawn, reopened: other, asked: reopened, waiting: waiting, declined: declined, session: session,
		marks: []string{word, of.Ask, replied, byControl, byAgent, resolved, declined, waiting, blockAsk, onDocument, ofSession, reopened, ended}}
}

type answerList struct {
	target                        string
	person, atPast, ofTwoProjects bool
	finds                         func(answeredProject) string
	hiddenAs                      int
}

var answerListsOfEveryProject = []answerList{
	{target: "/api/v1/asks/open?author_session=" + askingInBothProjects, atPast: true, finds: reopenedIn},
	{target: "/api/v1/inbox", person: true, atPast: true, finds: reopenedIn},
	{target: "/api/v2/me/inbox?waiting_on=anyone", person: true, atPast: true, finds: reopenedIn},
	{target: "/api/v1/me/replies?state=inbox&limit=200", person: true, finds: wordOf},
	{target: "/api/v1/me/answers?limit=200", person: true, finds: wordOf},
	{target: "/api/v2/me/answers?limit=200", person: true, finds: wordOf},
	{target: "/api/v1/me/agreements?limit=200", person: true, finds: func(of answeredProject) string { return of.marks[2] }},
	{target: "/api/v1/agents/" + askingInBothProjects + "/answers", atPast: true, ofTwoProjects: true, finds: wordOf},
	{target: "/api/v2/agents/" + askingInBothProjects + "/answers", ofTwoProjects: true, finds: wordOf},
	{target: "/api/v1/search?q=" + wordOfEveryAnswer + "&limit=50", finds: wordOf},
	{target: "/api/v1/search/results?kind=ask&limit=50&q=" + wordOfEveryAnswer, atPast: true, finds: wordOf},
}

func wordOf(of answeredProject) string { return of.marks[0] }

func reopenedIn(of answeredProject) string { return of.asked }

func answerListsOf(of answeredProject) []answerList {
	issue, ask := "/issues/"+of.Issue, "/asks/"+of.Ask
	return []answerList{
		{target: "/api/v1" + issue + "/asks?state=all", atPast: true, finds: wordOf},
		{target: "/api/v2" + issue + "/asks?state=all&limit=200", finds: wordOf},
		{target: "/api/v2" + issue + "/ask-threads?state=all&include=thread", finds: wordOf},
		{target: "/api/v2" + issue + "/tree", finds: wordOf},
		{target: "/api/v1" + issue + "/decisions", finds: wordOf},
		{target: "/api/v2" + issue + "/decisions?include=open_questions", finds: wordOf},
		{target: "/api/v2" + issue + "/workflow", finds: wordOf},
		{target: "/api/v1/issues/" + of.closed + "/asks?state=all", atPast: true, finds: wordOf},
		{target: "/api/v1/issues/" + of.reopened + "/asks?state=all", atPast: true, finds: reopenedIn},
		{target: "/api/v1" + ask, atPast: true, finds: wordOf},
		{target: "/api/v2" + ask + "?include=thread", finds: wordOf},
		{target: "/api/v2/asks/" + of.marks[2] + "?include=thread", finds: wordOf},
		{target: "/api/v1/artifacts/" + of.Document + "/asks?state=all", atPast: true, finds: wordOf},
		{target: "/api/v1/agents/" + of.session + "/answers", atPast: true, finds: wordOf, hiddenAs: http.StatusOK},
		{target: "/api/v1/artifacts/" + of.spec + "/blocks", finds: wordOf},
		{target: "/api/v1/artifacts/" + of.spec + "/text", atPast: true, finds: wordOf},
	}
}

func countedRows(t *testing.T, target, body string) (total, rows int, counted bool) {
	t.Helper()
	var page map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &page) != nil || page["total"] == nil {
		return 0, 0, false
	}
	if err := json.Unmarshal(page["total"], &total); err != nil {
		t.Fatalf("GET %s: read the total: %v", target, err)
	}
	for _, list := range []string{"rows", "items", "results"} {
		var listed []json.RawMessage
		if page[list] != nil && json.Unmarshal(page[list], &listed) == nil {
			rows += len(listed)
		}
	}
	return total, rows, true
}

func TestAPrivateAnswerStaysPrivate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	var seen, hidden answeredProject
	var past asof.Cut
	f := routedrives.SightFixtureOn(t, rig, func(f *routedrives.SightFixture) {
		seen, hidden = answerEveryWay(t, rig, f.Seen, "marshlantern"), answerEveryWay(t, rig, f.Hidden, "quillfeather")
		past = apitest.DatabaseCut(t, rig.Database)
	})
	apitest.FillTextVersionsPast(t, rig.Database, past)

	type reader struct {
		name   string
		person bool
		get    func(target string) *httptest.ResponseRecorder
	}
	person := func(login string) reader {
		return reader{name: login, person: true, get: func(target string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login)
		}}
	}
	agent := func(login string, projects ...string) reader {
		held := testserver.NewPersonsAgent(t, rig, login, projects...)
		return reader{name: "an agent of " + login, get: func(target string) *httptest.ResponseRecorder {
			return rig.Serve(held.Broker.Presenting(t, http.MethodGet, target, held.Token, nil))
		}}
	}
	members := []reader{person(apitest.SightControl), agent(apitest.SightControl, apitest.SightHidden, apitest.SightSeen)}
	others := []reader{person(apitest.SightOutsider), agent(apitest.SightOutsider)}

	read := func(by reader, asked answerList, each func(target string, response *httptest.ResponseRecorder)) {
		if asked.person && !by.person {
			return
		}
		each(asked.target, by.get(asked.target))
		if asked.atPast {
			target := testserver.WithAsOf(t, asked.target, past)
			each(target, by.get(target))
		}
	}
	finds := func(when string, by reader, asked answerList, projects ...answeredProject) {
		t.Helper()
		read(by, asked, func(target string, response *httptest.ResponseRecorder) {
			t.Helper()
			for _, of := range projects {
				if mark := asked.finds(of); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), mark) {
					t.Errorf("%s, GET %s as %s: %d, want %s's %q in it: %.1500s", when, target, by.name, response.Code, of.Key, mark, response.Body.String())
				}
			}
		})
	}
	findsNothing := func(by reader, asked answerList, want int) {
		t.Helper()
		read(by, asked, func(target string, response *httptest.ResponseRecorder) {
			t.Helper()
			body := response.Body.String()
			if response.Code != want {
				t.Errorf("GET %s as %s: %d %.600s, want %d", target, by.name, response.Code, body, want)
			}
			for _, mark := range slices.Concat(hidden.marks, []string{hidden.Issue, hidden.closed, hidden.reopened, hidden.block, apitest.SightHidden}) {
				if mark = strings.ToLower(mark); !strings.Contains(strings.ToLower(target), mark) && strings.Contains(strings.ToLower(body), mark) {
					t.Errorf("GET %s as %s names %q of HIDDEN: %.1500s", target, by.name, mark, body)
				}
			}
			if total, rows, counted := countedRows(t, target, body); counted && total != rows {
				t.Errorf("GET %s as %s counts %d and lists %d: %.1500s", target, by.name, total, rows, body)
			}
		})
	}

	for _, member := range members {
		for _, asked := range answerListsOfEveryProject {
			finds("while HIDDEN is private", member, asked, seen, hidden)
		}
		for _, of := range []answeredProject{seen, hidden} {
			for _, asked := range answerListsOf(of) {
				finds("while HIDDEN is private", member, asked, of)
			}
		}
	}
	for _, other := range others {
		for _, asked := range answerListsOfEveryProject {
			if !asked.ofTwoProjects {
				finds("while HIDDEN is private", other, asked, seen)
			}
			findsNothing(other, asked, http.StatusOK)
		}
		for _, asked := range answerListsOf(seen) {
			finds("while HIDDEN is private", other, asked, seen)
			findsNothing(other, asked, http.StatusOK)
		}
		for _, asked := range answerListsOf(hidden) {
			findsNothing(other, asked, cmp.Or(asked.hiddenAs, http.StatusNotFound))
		}
	}
	f.HiddenNoLonger(t)
	for _, other := range others {
		for _, asked := range answerListsOfEveryProject {
			finds("once HIDDEN is public", other, asked, seen, hidden)
		}
	}
}

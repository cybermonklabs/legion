//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type askedPlace struct{ project, issue, spec, document, session string }

func (place askedPlace) in(address string) string {
	return strings.NewReplacer("{project}", place.project, "{issue}", place.issue, "{spec}", place.spec,
		"{document}", place.document, "{session}", place.session).Replace(address)
}

func (place askedPlace) without(body string) string {
	return strings.NewReplacer(place.issue, "{issue}", place.spec, "{spec}", place.document, "{document}",
		place.session, "{session}", place.project, "{project}").Replace(body)
}

func askAt(t *testing.T, w *callerfixture.CallerWorld, project string) askedPlace {
	t.Helper()
	created := apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": project, "title": "Asked by alice", "spec": "# Spec\n\nA passage.", "assignee": "alice", "force": true}, "alice")
	apitest.RequireTaken(t, "create an issue of "+project, created, http.StatusCreated)
	issue := apitest.DecodeBody[apitest.TourIssue](t, created)
	place := askedPlace{project: project, issue: issue.Key, spec: issue.Document, session: "session-asks-of-" + strings.ToLower(project),
		document: testserver.CreateProjectDocument(t, w.Handler, project, "asked.md", "# Plan\n\nA passage.").ID}
	ask := func(owner string, body map[string]any) string {
		t.Helper()
		asked := apitest.DispatchRequest(t, w.Handler, http.MethodPost, place.in(owner), body, "alice")
		apitest.RequireTaken(t, "ask on "+place.in(owner), asked, http.StatusCreated)
		return apitest.DecodeBody[model.Ask](t, asked).ID
	}
	const onIssue, onDocument = "/api/v1/issues/{issue}/asks", "/api/v1/artifacts/{document}/asks"
	first := ask(onIssue, map[string]any{"question": "Which region?"})
	apitest.SeedExec(t, w.Database, "ask as the session", `update asks set author = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1::uuid`,
		ask(onIssue, map[string]any{"question": "Which day?"}), place.session)
	ask(onIssue, map[string]any{"question": "Is the passage right?", "anchor": map[string]any{"artifact": "spec", "quote": "A passage."}})
	apitest.AnswerAskV2(t, w.Handler, ask(onIssue, map[string]any{"question": "Which colour?"}), "alice", map[string]any{"text": "Blue."})
	apitest.RequireTaken(t, "put an ask off", apitest.DispatchRequest(t, w.Handler, http.MethodPatch, "/api/v2/me/marks/ask/"+ask(onIssue, map[string]any{"question": "Which month?"}),
		map[string]any{"snoozed_until": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)}, "alice"), http.StatusOK)
	ask(onDocument, map[string]any{"question": "Is the plan right?"})
	apitest.AnswerAskV2(t, w.Handler, ask(onDocument, map[string]any{"question": "Is the plan whole?"}), "alice", map[string]any{"text": "Yes."})
	apitest.CreateThreadComment(t, w.Handler, place.issue, map[string]any{"ask_id": first, "body": "The east, I think."}, "alice")
	testserver.AwaitSettled(t, w.Database, place.spec)
	testserver.AwaitSettled(t, w.Database, place.document)
	return place
}

func askedMembers(t *testing.T, body []byte) ([]json.RawMessage, map[string]json.RawMessage) {
	t.Helper()
	var rows []json.RawMessage
	if json.Unmarshal(body, &rows) == nil {
		return rows, nil
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("read the asks of %s: %v", apitest.CutBody(string(body)), err)
	}
	for _, list := range []string{"items", "asks", "threads"} {
		if raw := answer[list]; raw != nil {
			if err := json.Unmarshal(raw, &rows); err != nil {
				t.Fatalf("read %s of %s: %v", list, apitest.CutBody(string(body)), err)
			}
		}
	}
	return rows, answer
}

func askedIDs(t *testing.T, body []byte) []string {
	t.Helper()
	rows, _ := askedMembers(t, body)
	ids := make([]string, len(rows))
	for index, row := range rows {
		var ask struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(row, &ask); err != nil {
			t.Fatal(err)
		}
		ids[index] = ask.ID
	}
	return ids
}

func askedRows(t *testing.T, body []byte) []string {
	t.Helper()
	rows, _ := askedMembers(t, body)
	whole := make([]string, len(rows))
	for index, row := range rows {
		var members map[string]any
		if err := json.Unmarshal(row, &members); err != nil {
			t.Fatal(err)
		}
		written, err := json.Marshal(members)
		if err != nil {
			t.Fatal(err)
		}
		whole[index] = string(written)
	}
	return whole
}

func askedOfDocuments(t *testing.T, body []byte) []string {
	t.Helper()
	return slices.DeleteFunc(askedRows(t, body), func(row string) bool {
		var ask struct {
			Anchor *json.RawMessage `json:"anchor"`
		}
		if err := json.Unmarshal([]byte(row), &ask); err != nil {
			t.Fatal(err)
		}
		return ask.Anchor == nil
	})
}

func askedCounts(t *testing.T, body []byte) []string {
	t.Helper()
	_, answer := askedMembers(t, body)
	counts := slices.Sorted(slices.Values(askedIDs(t, body)))
	counts = append(counts, "total "+string(slices.Concat(answer["count"], answer["total"])))
	for _, member := range []string{"waiting_on_human", "waiting_on_agent"} {
		counts = append(counts, member+" "+string(answer[member]))
	}
	return counts
}

func askedCount(member string) func(*testing.T, []byte) []string {
	return func(t *testing.T, body []byte) []string {
		t.Helper()
		_, answer := askedMembers(t, body)
		return []string{string(answer[member])}
	}
}

type askedOld struct {
	address     string
	held, given func(t *testing.T, body []byte) []string
}

type asksMove struct {
	name, is string
	old      []askedOld
	person   bool
}

var asksMoves = []asksMove{
	{name: "the asks of an issue", is: "/api/v2/asks?issue={issue}", old: []askedOld{
		{"/api/v1/issues/{issue}/asks", askedIDs, askedIDs},
		{"/api/v2/issues/{issue}/asks", askedRows, askedRows},
	}},
	{name: "the threads of an issue's asks", is: "/api/v2/asks?issue={issue}&sort=-last_activity_at&include=thread", old: []askedOld{
		{"/api/v1/issues/{issue}/asks?order=activity&thread=1", askedIDs, askedIDs},
		{"/api/v2/issues/{issue}/ask-threads?include=thread", askedRows, askedRows},
	}},
	{name: "the threads that a session wrote in", is: "/api/v2/asks?issue={issue}&sort=-last_activity_at&participant={session}", old: []askedOld{
		{"/api/v2/issues/{issue}/ask-threads?author={session}", askedRows, askedRows},
	}},
	{name: "the asks about an issue's document", is: "/api/v2/asks?artifact={spec}&include=issue_open", old: []askedOld{
		{"/api/v1/issues/{issue}/asks?document={spec}&include_issue_open=1", askedIDs, askedIDs},
	}},
	{name: "the asks on an issue's document", is: "/api/v2/asks?artifact={spec}", old: []askedOld{
		{"/api/v2/issues/{issue}/asks", askedOfDocuments, askedRows},
		{"/api/v1/artifacts/{spec}/asks", askedIDs, askedIDs},
		{"/api/v2/artifacts/{spec}/asks", askedRows, askedRows},
	}},
	{name: "the asks on a project's document", is: "/api/v2/asks?artifact={document}", old: []askedOld{
		{"/api/v1/artifacts/{document}/asks", askedIDs, askedIDs},
		{"/api/v2/artifacts/{document}/asks", askedRows, askedRows},
	}},
	{name: "the open asks of a project", is: "/api/v2/asks?project={project}", old: []askedOld{
		{"/api/v1/asks/open?project={project}", askedCounts, askedCounts},
	}},
	{name: "the open asks of a session", is: "/api/v2/asks?agent={session}", old: []askedOld{
		{"/api/v1/asks/open?author_session={session}", askedCounts, askedCounts},
	}},
	{name: "how many asks of a project wait on me", is: "/api/v2/asks?waiting_on=me&project={project}&limit=0", person: true, old: []askedOld{
		{"/api/v1/projects/{project}/asks/waiting-count", askedCount("count"), askedCount("waiting_on_human")},
		{"/api/v2/projects/{project}/asks/waiting-count", askedCount("count"), askedCount("waiting_on_human")},
	}},
	{name: "how many asks wait on me", is: "/api/v2/asks?waiting_on=me&limit=0", person: true, old: []askedOld{
		{"/api/v2/me/asks/waiting-count", askedCount("count"), askedCount("waiting_on_human")},
	}},
}

type asksDifference struct{ old, was, is, reason, world string }

const (
	hiddenProjectKeepsNone = "a project that the caller does not see keeps no ask, as in any list of /asks"
	servedToFullMembers    = "the asks across projects are served to no restricted member"
	answersAPastTime       = "the list answers a past time, and then too says 404 of what the caller does not see as of what nobody made"
	refusesByName          = "the list answers a past time, and refuses by its name what no past time holds"
	namesTheDocument       = "the refusal names what the request names, a document and no issue"
	noHistoryOfCopies      = "no history holds what was copied into the document, so a past time lists the asks of its issue alone"
	servesAnIssuesDocument = "the list serves an issue's document to who sees the issue"
)

var asksDifferences = []asksDifference{
	{"/api/v1/projects/", "404 PROJECT_NOT_FOUND", "taken", hiddenProjectKeepsNone, "private"},
	{"/api/v2/projects/", "404 PROJECT_NOT_FOUND", "taken", hiddenProjectKeepsNone, "private"},
	{"/api/v1/projects/", "404 PROJECT_NOT_FOUND", "403 RESTRICTED_MEMBER", servedToFullMembers, ""},
	{"/api/v2/projects/", "404 PROJECT_NOT_FOUND", "403 RESTRICTED_MEMBER", servedToFullMembers, ""},
	{"/api/v1/projects/", "taken", "403 RESTRICTED_MEMBER", servedToFullMembers, ""},
	{"/api/v2/projects/", "taken", "403 RESTRICTED_MEMBER", servedToFullMembers, ""},
	{"/api/v1/projects/", "403 AS_OF_TOKEN_NOT_SERVED", "400 AS_OF_NOT_SERVED", refusesByName, ""},
	{"/api/v2/projects/", "403 AS_OF_TOKEN_NOT_SERVED", "400 AS_OF_NOT_SERVED", refusesByName, ""},
	{"/api/v2/me/asks/waiting-count", "403 AS_OF_TOKEN_NOT_SERVED", "400 AS_OF_NOT_SERVED", refusesByName, ""},
	{"/api/v2/issues/{issue}/ask-threads", "403 AS_OF_TOKEN_NOT_SERVED", "400 AS_OF_NOT_SERVED", refusesByName, ""},
	{"/api/v2/issues/{issue}/ask-threads", "403 AS_OF_TOKEN_NOT_SERVED", "404 ISSUE_NOT_FOUND", answersAPastTime, "private"},
	{"/api/v2/issues/{issue}/asks", "403 AS_OF_TOKEN_NOT_SERVED", "taken", answersAPastTime, ""},
	{"/api/v2/issues/{issue}/asks", "403 AS_OF_TOKEN_NOT_SERVED", "404 ISSUE_NOT_FOUND", answersAPastTime, "private"},
	{"/api/v2/artifacts/{document}/asks", "403 AS_OF_TOKEN_NOT_SERVED", "taken", answersAPastTime, ""},
	{"/api/v2/artifacts/{document}/asks", "403 AS_OF_TOKEN_NOT_SERVED", "404 ARTIFACT_NOT_FOUND", answersAPastTime, "private"},
	{"/api/v2/issues/{issue}/asks", "403 AS_OF_TOKEN_NOT_SERVED", "400 AS_OF_NOT_SERVED", noHistoryOfCopies, ""},
	{"/api/v2/issues/{issue}/asks", "403 AS_OF_TOKEN_NOT_SERVED", "404 ARTIFACT_NOT_FOUND", answersAPastTime, "private"},
	{"/api/v2/issues/{issue}/asks", "404 ISSUE_NOT_FOUND", "404 ARTIFACT_NOT_FOUND", namesTheDocument, ""},
	{"/api/v1/artifacts/{spec}/asks", "400 ARTIFACT_LINKED", "taken", servesAnIssuesDocument, ""},
	{"/api/v1/artifacts/{spec}/asks", "400 ARTIFACT_LINKED", "400 AS_OF_NOT_SERVED", noHistoryOfCopies, ""},
	{"/api/v2/artifacts/{spec}/asks", "400 ARTIFACT_LINKED", "taken", servesAnIssuesDocument, ""},
	{"/api/v2/artifacts/{spec}/asks", "403 AS_OF_TOKEN_NOT_SERVED", "400 AS_OF_NOT_SERVED", noHistoryOfCopies, ""},
	{"/api/v2/artifacts/{spec}/asks", "403 AS_OF_TOKEN_NOT_SERVED", "404 ARTIFACT_NOT_FOUND", answersAPastTime, "private"},
	{"/api/v1/issues/{issue}/asks?document=", "taken", "400 AS_OF_NOT_SERVED", noHistoryOfCopies, ""},
	{"/api/v1/issues/{issue}/asks?document=", "404 ISSUE_NOT_FOUND", "404 ARTIFACT_NOT_FOUND", namesTheDocument, ""},
}

var asksRefusedCallers = map[string]string{
	"approve-only": "403 APPROVE_ONLY_TOKEN", "none": "401 NO_IDENTITY", "results": "403 RESULTS_ONLY_TOKEN",
	"service-account-listed": "401 UNAUTHORIZED", "service-account-unlisted": "401 UNAUTHORIZED", "session-none": "401 BROKER_TOKEN_NOT_A_SESSION",
}

const (
	personalTokenListsNone = "a personal token lists no project, so it sees no private one"
	tokenNamesNobody       = "the token names no person and no project"
)

var asksUnseenCallers = map[string]string{
	"account-entry": tokenNamesNobody, "service-only": tokenNamesNobody, "service-only-login": tokenNamesNobody, "shared": tokenNamesNobody,
	"outsider":         "no private project lists the person",
	"personal-noscope": personalTokenListsNone, "personal-person": personalTokenListsNone, "personal-person-approve": personalTokenListsNone, "personal-person-login": personalTokenListsNone,
}

var asOfMember = regexp.MustCompile(`"as_of":"[^"]*"`)

// TestEveryCallerIsAnsweredAtTheAsksAsAtTheRoutesTheyReplace sends each kind of caller (callerfixture.CapturedCallers), the agent of a
// restricted member and the agent of somebody who sees one of the two projects that its token lists, to each old list and count of asks,
// and to /asks in its place, in a world whose projects are private and in one whose projects are public, about the project
// that the caller's token names and about another one. The token that is bound to a time is bound to one after the last of
// those asks. Both are taken, or both are refused with one status and one code, but for
// asksDifferences, each of which occurs. A refusal counts only of a caller who is shown a row at an old address and at /asks too, except
// asksRefusedCallers, whom no address takes, and asksUnseenCallers, who are taken and see no row of a private project in a list where the
// cookie's person sees one. Where both are taken they tell the same asks in the same order, each row of /api/v2 alike in
// every member, and the same counts, and a caller who sends back the tag of an answer of /api/v2 is answered 304 at both. What the caller does not see is answered as what does not exist, byte for byte and header
// for header.
func TestEveryCallerIsAnsweredAtTheAsksAsAtTheRoutesTheyReplace(t *testing.T) {
	t.Parallel()
	captured := callerfixture.CapturedCallers()
	cookie := captured[slices.IndexFunc(captured, func(caller callerfixture.CapturedCaller) bool { return caller.Id == "cookie" })]
	headed := func(name, header, value string) callerfixture.CapturedCaller {
		return callerfixture.CapturedCaller{Id: name, Present: func(t *testing.T, w *callerfixture.CallerWorld, send callerfixture.CallerSend, target callerfixture.CallerTarget) *http.Request {
			request := cookie.Present(t, w, send, target)
			request.Header.Set(header, value)
			return request
		}}
	}
	const seesTheOther = "sees-the-other@example.com"
	agentFor := func(name, session, person string) callerfixture.CapturedCaller {
		return callerfixture.CapturedCaller{Id: name, Present: callerfixture.CallerBrokered(func(_ *testing.T, w *callerfixture.CallerWorld, target callerfixture.CallerTarget) string {
			return w.PersonSessionToken(session, person, slices.Sorted(slices.Values([]string{target.Project, callerfixture.CallerOtherProject})), false)
		})}
	}
	callers := slices.DeleteFunc(slices.Clone(captured), func(caller callerfixture.CapturedCaller) bool { return caller.Only != nil })
	callers = append(callers, headed("cookie-if-match", "If-Match", `"another"`), headed("cookie-run", contracts.GoingRunHeader, uuid.NewString()),
		agentFor("agent-of-restricted", "ses_caller_limited1", callerfixture.CallerRestricted), agentFor("agent-sees-one-of-two", "ses_caller_oneoftwo", seesTheOther))
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for projects, server := range map[string]callerfixture.CallerServer{"private": {}, "public": {Public: true}} {
		t.Run(projects, func(t *testing.T) {
			t.Parallel()
			logged, logs := apitest.ServerLog()
			w := callerfixture.NewCallerWrites(t, server, service, iap, logs)
			testserver.SeedMember(t, w.Database, w.Deps, seesTheOther, "full", callerfixture.CallerOtherProject)
			project := w.Tour.Project(t)
			here, there := askAt(t, w, project), askAt(t, w, callerfixture.CallerOtherProject)
			gone := askedPlace{project: "NOSUCH", issue: project + "-9999", spec: uuid.NewString(), document: uuid.NewString(), session: "session-nobody"}
			w.Privatize(t)
			w.Cut = apitest.DatabaseCut(t, w.Database).String()
			sent, outcomes, differed := 0, map[string]int{}, map[int]bool{}
			answered, listed := map[string]map[string]bool{}, map[string]map[string]int{}
			for _, move := range asksMoves {
				askHolding := func(caller callerfixture.CapturedCaller, address string, place askedPlace, tag string) *httptest.ResponseRecorder {
					t.Helper()
					request := caller.Present(t, w, callerfixture.CallerSend{Method: http.MethodGet, Target: place.in(address)},
						callerfixture.CallerTarget{Project: project, Projects: []string{project}, Person: move.person})
					if tag != "" {
						request.Header.Set("If-None-Match", tag)
					}
					response := httptest.NewRecorder()
					w.Handler.ServeHTTP(response, request)
					if strings.HasPrefix(address, "/api/v2/asks") {
						sent++
					}
					return response
				}
				ask := func(caller callerfixture.CapturedCaller, address string, place askedPlace) *httptest.ResponseRecorder {
					t.Helper()
					return askHolding(caller, address, place, "")
				}
				said := func(response *httptest.ResponseRecorder) string {
					if response.Code < http.StatusBadRequest {
						return "taken"
					}
					return fmt.Sprint(response.Code, " ", apitest.GateRefusalOf(response).Code)
				}
				for _, caller := range callers {
					for _, place := range []askedPlace{here, there} {
						what := fmt.Sprintf("%s in %s as %s", move.name, place.project, caller.Id)
						answer := ask(caller, move.is, place)
						is := said(answer)
						outcomes[is]++
						if answered[caller.Id] == nil {
							answered[caller.Id], listed[caller.Id] = map[string]bool{}, map[string]int{}
						}
						answered[caller.Id][is] = true
						for _, route := range move.old {
							old := ask(caller, route.address, place)
							was := said(old)
							answered[caller.Id][was] = true
							if was != is {
								at := slices.IndexFunc(asksDifferences, func(d asksDifference) bool {
									return strings.HasPrefix(route.address, d.old) && d.was == was && d.is == is && (d.world == "" || d.world == projects)
								})
								if at < 0 {
									t.Errorf("%s is answered %s at %s and %s at /asks: %s", what, was, route.address, is, apitest.CutBody(answer.Body.String()))
									continue
								}
								differed[at] = true
								continue
							}
							if is != "taken" {
								continue
							}
							if strings.HasPrefix(route.address, "/api/v2/") {
								for address, tag := range map[string]string{route.address: old.Header().Get("ETag"), move.is: answer.Header().Get("ETag")} {
									if again := askHolding(caller, address, place, tag); tag == "" || again.Code != http.StatusNotModified || again.Header().Get("ETag") != tag || again.Body.Len() != 0 {
										t.Errorf("%s: %s is answered %d and tag %q with %d bytes to its tag %q, want 304 and no body", what, address, again.Code, again.Header().Get("ETag"), again.Body.Len(), tag)
									}
								}
							}
							if !strings.Contains(move.is, "limit=0") {
								listed[caller.Id][move.name+" of "+place.project] = min(len(askedIDs(t, old.Body.Bytes())), len(askedIDs(t, answer.Body.Bytes())))
							}
							held, given := route.held(t, old.Body.Bytes()), route.given(t, answer.Body.Bytes())
							if !slices.Equal(held, given) {
								t.Errorf("%s: %s tells %s\nand /asks %s", what, route.address, strings.Join(held, "\n"), strings.Join(given, "\n"))
							}
							if caller.Id == "cookie" && (len(held) == 0 || held[0] == "0") {
								t.Errorf("%s: %s tells of no ask: %s", what, route.address, apitest.CutBody(old.Body.String()))
							}
						}
						if answer.Code != http.StatusNotFound && (is != "taken" || len(askedIDs(t, answer.Body.Bytes())) > 0 || caller.Id != "outsider") {
							continue
						}
						missing := ask(caller, move.is, gone)
						for _, response := range []*httptest.ResponseRecorder{answer, missing} {
							response.Header().Del("Date")
							response.Header().Del(contracts.DispatchAsOfHeader)
						}
						got, want := asOfMember.ReplaceAllString(place.without(answer.Body.String()), ""), asOfMember.ReplaceAllString(gone.without(missing.Body.String()), "")
						if got != want || answer.Code != missing.Code || !maps.EqualFunc(answer.Header(), missing.Header(), slices.Equal) {
							t.Errorf("%s is answered %v %s, and of what does not exist %v %s, want the same", what, answer.Header(), got, missing.Header(), want)
						}
					}
				}
			}
			t.Logf("/asks says %v", outcomes)
			for _, want := range []string{"taken", "401 NO_IDENTITY", "403 RESTRICTED_MEMBER"} {
				if outcomes[want] == 0 {
					t.Errorf("no caller was answered %s, among %v", want, outcomes)
				}
			}
			for _, caller := range callers {
				code, refused := asksRefusedCallers[caller.Id]
				reason, unseen := asksUnseenCallers[caller.Id]
				answers := slices.Sorted(maps.Keys(answered[caller.Id]))
				switch {
				case refused:
					if !slices.Equal(answers, []string{code}) {
						t.Errorf("%s is answered %v, want %s at every address", caller.Id, answers, code)
					}
				case unseen && projects == "private":
					if len(listed[caller.Id]) == 0 {
						t.Errorf("%s is answered %v, want it taken by one list at least", caller.Id, answers)
					}
					for list, rows := range listed[caller.Id] {
						if all := listed["cookie"][list]; rows != 0 || all == 0 {
							t.Errorf("%s is shown %d rows of %s and the cookie's person %d, want none of one at least: %s", caller.Id, rows, list, all, reason)
						}
					}
				case slices.Max(append(slices.Collect(maps.Values(listed[caller.Id])), 0)) == 0:
					t.Errorf("%s is shown no row at an old address and at /asks, so its refusals prove nothing: it is answered %v", caller.Id, answers)
				}
			}
			for index, difference := range asksDifferences {
				if !differed[index] && (difference.world == "" || difference.world == projects) {
					t.Errorf("no caller met the wanted difference of %s, %s and then %s: %s", difference.old, difference.was, difference.is, difference.reason)
				}
			}
			lines := 0
			for _, line := range apitest.AccessLines(t, logged) {
				if accesslogtest.Field(line, "method")+" "+accesslogtest.Field(line, "route") == "GET /api/v2/asks" {
					lines++
				}
			}
			if sent == 0 || lines != sent {
				t.Errorf("the access log names GET /api/v2/asks on %d lines, want one for each of the %d requests", lines, sent)
			}
		})
	}
}

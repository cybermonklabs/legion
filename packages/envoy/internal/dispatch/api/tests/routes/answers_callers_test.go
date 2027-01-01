//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// answersMove is a read of an old route beside the one of /answers that takes its place. held are the ids
// that the old answer gives of what was decided, and given the same ids in the new one, which has others too where more says so.
type answersMove struct {
	name         string
	old          []string
	is           string
	targets      [2]string
	gone, wrong  string
	person, more bool
	held, given  func(t *testing.T, body []byte) []string
}

// answersDifference is an answer of /answers that is not the one of the old route, and why it is wanted.
// world is the one world that has it, or "" where both do.
type answersDifference struct{ old, was, is, reason, world string }

var answersDifferences = []answersDifference{
	{"GET /api/v1/asks/", "404 NOT_FOUND", "404 ASK_NOT_FOUND", "the code names the kind of the thing that is missing, as /api/v2 does", ""},
	{"GET /api/v1/asks/", "404 NOT_FOUND", "403 AS_OF_TOKEN_NOT_SERVED", "/answers holds no past answer, so it refuses a token of a past moment", ""},
	{"GET /api/v2/asks/", "404 ASK_NOT_FOUND", "403 AS_OF_TOKEN_NOT_SERVED", "/answers holds no past answer, where GET /asks/{id} answers at the moment of the token", ""},
	{"GET /api/v1/issues/", "taken", "403 AS_OF_TOKEN_NOT_SERVED", "/answers holds no past answer, so it refuses a token of a past moment", ""},
	{"GET /api/v1/issues/", "404 ISSUE_NOT_FOUND", "403 AS_OF_TOKEN_NOT_SERVED", "a token of a past moment is refused before its target is looked up", "private"},
}

type decidedPlace struct{ issue, document, ask, declined string }

func decideAt(t *testing.T, w *callerfixture.CallerWorld, project string) decidedPlace {
	t.Helper()
	created := apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": project, "title": "Decided by alice", "spec": "# Spec\n\nA passage.", "force": true}, "alice")
	apitest.RequireTaken(t, "create an issue of "+project, created, http.StatusCreated)
	issue := apitest.DecodeBody[apitest.TourIssue](t, created)
	ask := func() string {
		t.Helper()
		asked := apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Which region?"}, "alice")
		apitest.RequireTaken(t, "ask on "+issue.Key, asked, http.StatusCreated)
		return apitest.DecodeBody[model.Ask](t, asked).ID
	}
	place := decidedPlace{issue: issue.Key, document: issue.Document, ask: ask(), declined: ask()}
	apitest.AnswerAskV2(t, w.Handler, place.ask, "alice", map[string]any{"text": "The east."})
	apitest.DeclineAskV2(t, w.Handler, place.declined, "alice")
	apitest.ReviewDocument(t, w.Handler, place.document, "alice", "approved", "")
	testserver.AwaitSettled(t, w.Database, place.document)
	return place
}

func listedIn(t *testing.T, body []byte) []map[string]json.RawMessage {
	t.Helper()
	var rows []map[string]json.RawMessage
	if json.Unmarshal(body, &rows) == nil {
		return rows
	}
	var page struct{ Items, Rows []map[string]json.RawMessage }
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("read a list from %s: %v", apitest.CutBody(string(body)), err)
	}
	return append(page.Items, page.Rows...)
}

func fieldOf(t *testing.T, row map[string]json.RawMessage, field string) string {
	t.Helper()
	var text string
	if raw := row[field]; raw != nil && string(raw) != "null" {
		if err := json.Unmarshal(raw, &text); err != nil {
			t.Fatalf("%s is %s, want a string: %v", field, raw, err)
		}
	}
	return text
}

func idsIn(field string) func(*testing.T, []byte) []string {
	return func(t *testing.T, body []byte) []string {
		t.Helper()
		var ids []string
		for _, row := range listedIn(t, body) {
			if id := fieldOf(t, row, field); id != "" {
				ids = append(ids, id)
			}
		}
		return ids
	}
}

func reviewsGiven(t *testing.T, body []byte) []string {
	t.Helper()
	var ids []string
	for _, row := range listedIn(t, body) {
		var artifacts []struct {
			Review string `json:"review_id"`
		}
		if err := json.Unmarshal(row["artifacts"], &artifacts); err != nil {
			t.Fatal(err)
		}
		for _, artifact := range artifacts {
			ids = append(ids, artifact.Review)
		}
	}
	return ids
}

func decidedAsksIn(t *testing.T, body []byte) []string {
	t.Helper()
	var ids []string
	var one map[string]json.RawMessage
	rows := []map[string]json.RawMessage{}
	if json.Unmarshal(body, &one) == nil && one["ask"] != nil {
		if err := json.Unmarshal(one["ask"], &one); err != nil {
			t.Fatal(err)
		}
	}
	if one["question"] != nil {
		rows = append(rows, one)
	} else {
		rows = listedIn(t, body)
	}
	for _, row := range rows {
		if state := fieldOf(t, row, "state"); state == "answered" || state == "resolved" {
			ids = append(ids, fieldOf(t, row, "id"))
		}
	}
	return ids
}

func answersMoves(t *testing.T, w *callerfixture.CallerWorld, here, there decidedPlace) []answersMove {
	t.Helper()
	asksGiven := idsIn("ask_id")
	return []answersMove{
		{name: "my answers", old: []string{"/api/v1/me/answers", "/api/v2/me/answers"}, is: "/api/v2/answers", person: true, more: true,
			held: idsIn("ask_id"), given: asksGiven},
		{name: "my answers alone", old: []string{"/api/v1/me/answers", "/api/v2/me/answers"}, is: "/api/v2/answers?type=answer", person: true,
			held: idsIn("ask_id"), given: asksGiven},
		{name: "my reviews", old: []string{"/api/v1/me/reviews", "/api/v2/me/reviews"}, is: "/api/v2/answers", person: true, more: true,
			held: idsIn("id"), given: reviewsGiven},
		{name: "my reviews alone", old: []string{"/api/v1/me/reviews", "/api/v2/me/reviews"}, is: "/api/v2/answers?type=review", person: true,
			held: idsIn("id"), given: reviewsGiven},
		{name: "the reviews of a document", old: []string{"/api/v1/artifacts/%s/reviews", "/api/v2/artifacts/%s/reviews"}, is: "/api/v2/answers?artifact=%s",
			targets: [2]string{here.document, there.document}, gone: uuid.NewString(), wrong: here.ask, held: idsIn("id"), given: reviewsGiven},
		{name: "an answered question", old: []string{"/api/v1/asks/%s", "/api/v2/asks/%s"}, is: "/api/v2/answers?ask=%s",
			targets: [2]string{here.ask, there.ask}, gone: uuid.NewString(), wrong: here.document, held: decidedAsksIn, given: asksGiven},
		{name: "a declined question", old: []string{"/api/v1/asks/%s", "/api/v2/asks/%s"}, is: "/api/v2/answers?ask=%s",
			targets: [2]string{here.declined, there.declined}, gone: uuid.NewString(), held: decidedAsksIn, given: asksGiven},
		{name: "the questions of an issue", old: []string{"/api/v1/issues/%s/asks", "/api/v2/issues/%s/asks"}, is: "/api/v2/answers?issue=%s",
			targets: [2]string{here.issue, there.issue}, gone: strings.Split(here.issue, "-")[0] + "-9999", held: decidedAsksIn, given: asksGiven},
	}
}

func signedInCaller(t *testing.T) callerfixture.CapturedCaller {
	t.Helper()
	callers := callerfixture.CapturedCallers()
	at := slices.IndexFunc(callers, func(caller callerfixture.CapturedCaller) bool { return caller.Id == "cookie" })
	if at < 0 {
		t.Fatal("no captured caller is the cookie's")
	}
	return callers[at]
}

// answersCallers are each kind of caller (callerfixture.CapturedCallers), on whatever route the other walks send it, and those that no other
// walk needs: agents whose token names a project that their person does not see, and a person whom no member's row names.
func answersCallers(t *testing.T, w *callerfixture.CallerWorld) []callerfixture.CapturedCaller {
	t.Helper()
	cookie := signedInCaller(t)
	headed := func(name, header, value string) callerfixture.CapturedCaller {
		return callerfixture.CapturedCaller{Id: name, Present: func(t *testing.T, w *callerfixture.CallerWorld, send callerfixture.CallerSend, target callerfixture.CallerTarget) *http.Request {
			request := cookie.Present(t, w, send, target)
			request.Header.Set(header, value)
			return request
		}}
	}
	agentOf := func(name, session, person string) callerfixture.CapturedCaller {
		return callerfixture.CapturedCaller{Id: name, Present: callerfixture.CallerBrokered(func(_ *testing.T, w *callerfixture.CallerWorld, target callerfixture.CallerTarget) string {
			return w.PersonSessionToken(session, person, []string{target.Project, callerfixture.CallerOtherProject}, false)
		})}
	}
	const unknownPerson = "unknown@example.com"
	unknown := testserver.PersonalTokenOwnedBy(t, w.Database, unknownPerson, model.ScopePerson)
	return append(slices.Clone(callerfixture.CapturedCallers()),
		headed("cookie-if-match", "If-Match", `"another"`), headed("cookie-run", contracts.GoingRunHeader, uuid.NewString()),
		agentOf("agent-of-restricted", "ses_caller_limited01", callerfixture.CallerRestricted), agentOf("agent-of-outsider", "ses_caller_outside01", callerfixture.CallerOutsider),
		agentOf("agent-of-unknown", "ses_caller_unknown01", unknownPerson),
		callerfixture.CapturedCaller{Id: "unknown", Present: callerfixture.CallerPresentsBearer(func(*testing.T, *callerfixture.CallerWorld, callerfixture.CallerTarget) string { return unknown })})
}

// TestEveryCallerIsAnsweredAtTheAnswersAsAtTheRoutesTheyReplace sends each kind of caller (answersCallers) to each old read of
// what was decided, and the read of /answers that takes its place, in a world whose projects are private and in one whose
// projects are public, about a thing of the project that the caller's token names and about one of another project. Both are
// taken, or both are refused with one status and one code, but for answersDifferences, each of which occurs. Where both are
// taken, /answers names each question and each review that the old read names, and none besides, but for the other types of act in
// the caller's own list. A caller that is answered 404 is answered the same, byte for byte and header for header, about a thing
// that does not exist.
func TestEveryCallerIsAnsweredAtTheAnswersAsAtTheRoutesTheyReplace(t *testing.T) {
	t.Parallel()
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for projects, server := range map[string]callerfixture.CallerServer{"private": {}, "public": {Public: true}} {
		t.Run(projects, func(t *testing.T) {
			t.Parallel()
			logged, logs := apitest.ServerLog()
			w := callerfixture.NewCallerWrites(t, server, service, iap, logs)
			project := w.Tour.Project(t)
			moves := answersMoves(t, w, decideAt(t, w, project), decideAt(t, w, callerfixture.CallerOtherProject))
			w.Privatize(t)
			callers := answersCallers(t, w)
			sent, differed := 0, map[string]bool{}
			outcomes := map[string]int{}
			for _, move := range moves {
				ask := func(caller callerfixture.CapturedCaller, address, id string) *httptest.ResponseRecorder {
					t.Helper()
					if strings.Contains(address, "%s") {
						address = fmt.Sprintf(address, id)
					}
					response := httptest.NewRecorder()
					w.Handler.ServeHTTP(response, caller.Present(t, w, callerfixture.CallerSend{Method: http.MethodGet, Target: address},
						callerfixture.CallerTarget{Project: project, Projects: []string{project}, Person: move.person}))
					if strings.HasPrefix(address, "/api/v2/answers") {
						sent++
					}
					return response
				}
				said := func(response *httptest.ResponseRecorder) string {
					if response.Code < http.StatusBadRequest {
						return "taken"
					}
					return fmt.Sprint(response.Code, " ", apitest.GateRefusalOf(response).Code)
				}
				hold := func(caller callerfixture.CapturedCaller, id string) {
					t.Helper()
					what := fmt.Sprintf("%s of %q as %s", move.name, id, caller.Id)
					answer := ask(caller, move.is, id)
					is := said(answer)
					outcomes[is]++
					for _, address := range move.old {
						old := ask(caller, address, id)
						was := said(old)
						if was != is {
							at := slices.IndexFunc(answersDifferences, func(d answersDifference) bool {
								return strings.HasPrefix("GET "+address, d.old) && d.was == was && d.is == is
							})
							if at < 0 {
								t.Errorf("%s is answered %s at %s and %s at /answers: %s", what, was, address, is, apitest.CutBody(answer.Body.String()))
								continue
							}
							differed[answersDifferences[at].reason] = true
						}
						if is != "taken" {
							continue
						}
						held, given := move.held(t, old.Body.Bytes()), move.given(t, answer.Body.Bytes())
						for _, one := range held {
							if !slices.Contains(given, one) {
								t.Errorf("%s: /answers leaves out %s, which %s gives", what, one, address)
							}
						}
						for _, one := range given {
							if !move.more && !slices.Contains(held, one) {
								t.Errorf("%s: /answers gives %s, which %s leaves out", what, one, address)
							}
						}
						if len(held) == 0 && caller.Id == "cookie" && id != move.wrong {
							t.Errorf("%s: %s gives nothing that was decided: %s", what, address, apitest.CutBody(old.Body.String()))
						}
					}
					if answer.Code != http.StatusNotFound {
						return
					}
					missing := ask(caller, move.is, move.gone)
					for _, response := range []*httptest.ResponseRecorder{answer, missing} {
						response.Header().Del("Date")
					}
					got, want := strings.ReplaceAll(answer.Body.String(), id, "the id"), strings.ReplaceAll(missing.Body.String(), move.gone, "the id")
					if got != want || answer.Code != missing.Code || !maps.EqualFunc(answer.Header(), missing.Header(), slices.Equal) {
						t.Errorf("%s is answered %v %s, and of a thing that does not exist %v %s, want the same", what, answer.Header(), got, missing.Header(), want)
					}
				}
				for _, caller := range callers {
					if move.person {
						hold(caller, "")
						continue
					}
					for _, target := range move.targets {
						hold(caller, target)
					}
				}
				if move.wrong != "" {
					hold(signedInCaller(t), move.wrong)
				}
			}
			t.Logf("/answers says %v", outcomes)
			for _, want := range []string{"taken", "401 NO_IDENTITY", "403 RESTRICTED_MEMBER"} {
				if outcomes[want] == 0 {
					t.Errorf("no caller was answered %s, among %v", want, outcomes)
				}
			}
			for _, difference := range answersDifferences {
				if !differed[difference.reason] && (difference.world == "" || difference.world == projects) {
					t.Errorf("no caller met the wanted difference of %s: %s", difference.old, difference.reason)
				}
			}
			lines := 0
			for _, line := range apitest.AccessLines(t, logged) {
				if accesslogtest.Field(line, "method")+" "+accesslogtest.Field(line, "route") == "GET /api/v2/answers" {
					lines++
				}
			}
			if sent == 0 || lines != sent {
				t.Errorf("the access log names GET /api/v2/answers on %d lines, want one for each of the %d requests", lines, sent)
			}
		})
	}
}

// TestTheAnswersLeaveOutWhatTheOldListsLeaveOut compares the own list with the two old lists, before and after a change of what
// its person may read.
func TestTheAnswersLeaveOutWhatTheOldListsLeaveOut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	for _, place := range []testserver.DocumentPlace{rig.Private, rig.Public} {
		apitest.ReviewDocument(t, rig.Handler, place.Document, apitest.ListedPerson, "approved", "")
		asked := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+place.Issue+"/asks", map[string]any{"question": "Which region?"}, apitest.ListedPerson)
		apitest.RequireTaken(t, "ask on "+place.Issue, asked, http.StatusCreated)
		apitest.AnswerAskV2(t, rig.Handler, apitest.DecodeBody[model.Ask](t, asked).ID, apitest.ListedPerson, map[string]any{"text": "The east."})
	}
	read := func(target string) []map[string]json.RawMessage {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, apitest.ListedPerson)
		apitest.RequireTaken(t, "GET "+target, response, http.StatusOK)
		return listedIn(t, response.Body.Bytes())
	}
	apitest.SeedExec(t, rig.Database, "hang the public review on the private issue",
		`update artifact_reviews set parent_issue_key = $2 where artifact_id = $1::uuid`, rig.Public.Document, rig.Private.Issue)
	parents := func() int {
		t.Helper()
		named := 0
		for _, answer := range append(read("/api/v2/answers"), read("/api/v2/answers?artifact="+rig.Public.Document)...) {
			if answer["parent_issue_key"] != nil {
				named++
			}
		}
		return named
	}
	both := func() (int, int) {
		t.Helper()
		return len(read("/api/v2/me/answers")) + len(read("/api/v2/me/reviews")), len(read("/api/v2/answers"))
	}
	if old, now := both(); old != 4 || now != 4 {
		t.Fatalf("the old lists hold %d and /answers %d, want 4 in both", old, now)
	}
	if named := parents(); named != 2 {
		t.Fatalf("/answers names the parent of the public review %d times, want it in both reads", named)
	}
	apitest.AccessWrite(t, rig.Database, "take the person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, rig.Private.Project, access.PrincipalPerson, apitest.ListedPerson, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	if old, now := both(); old != 2 || now != 2 {
		t.Errorf("off the list the old lists hold %d and /answers %d, want the 2 of the public project in both", old, now)
	}
	if named := parents(); named != 0 {
		t.Errorf("off the list /answers names the parent of the public review %d times, want it left out", named)
	}
	for _, answer := range read("/api/v2/answers") {
		if strings.Contains(string(answer["artifacts"])+string(answer["ask"]), rig.Private.Project+"-") {
			t.Errorf("/answers names the hidden project in %s", answer["id"])
		}
	}
}

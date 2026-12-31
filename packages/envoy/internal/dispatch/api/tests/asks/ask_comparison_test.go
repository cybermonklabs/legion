//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	askingSession  = "session-that-asks"
	anotherSession = "session-beside-it"
	madeUpCode     = "hunter2hunter2"
	askedAgain     = "May I push the rebased branch?"
	settlesFirst   = `The earlier answer covers it. {"answered": true, "by": [1]}`
	settlesNone    = `{"answered": false, "by": []}`
)

type comparisonWorld struct {
	*testing.T
	handler       http.Handler
	database      *store.Store
	deps          core.Deps
	embedder      *apitest.FakeEmbedder
	stand         *modeltest.Model
	logged        *apitest.LogBuffer
	earlier, next string
}

func newComparisonWorld(t *testing.T, reply modeltest.Reply, change ...func(*testserver.TestServerOptions)) *comparisonWorld {
	t.Helper()
	w := &comparisonWorld{T: t, embedder: &apitest.FakeEmbedder{}, logged: &apitest.LogBuffer{},
		stand: modeltest.New(t, modeltest.Rule{Contains: "NEW QUESTION (asked ", Reply: reply})}
	options := testserver.TestServerOptions{
		AskCompare: &core.AskCompare{Model: apitest.StandInModel(w.stand.URL)}, BuildCommit: "abc123",
		Logger: slog.New(slog.NewTextHandler(w.logged, nil)),
	}
	options.Embedder = w.embedder
	for _, set := range change {
		set(&options)
	}
	w.handler, w.database, w.deps = testserver.NewTestServer(t, options)
	apitest.CreateSuggestionProject(t, w.handler, "DEMO")
	w.earlier = apitest.CreateSearchIssue(t, w.handler, "DEMO", "Rebase the branch", "How the branch is rebased.")
	w.next = apitest.CreateSearchIssue(t, w.handler, "DEMO", "Ship the branch", "How the branch is shipped.")
	return w
}

func (w *comparisonWorld) answered(issue, question, words string) string {
	w.Helper()
	ask := apitest.CreateSearchAsk(w.T, w.handler, issue, question, "Yes, always", "No")
	apitest.AnswerSearchAsk(w.T, w.handler, ask, map[string]any{"selected": []string{"Yes, always"}, "text": words})
	apitest.WindowOwedItems(w.T, w.database)
	apitest.ProcessAllPending(w.T, w.database, w.embedder)
	return ask
}

func (w *comparisonWorld) body(more map[string]any) map[string]any {
	body := map[string]any{
		"question": askedAgain, "options": []map[string]string{{"label": "Yes", "description": "Push it now."}, {"label": "No"}},
		"actor": map[string]any{"kind": "session", "id": askingSession},
	}
	maps.Copy(body, more)
	return body
}

func (w *comparisonWorld) send(method, target string, body map[string]any) *httptest.ResponseRecorder {
	w.Helper()
	return apitest.AgentRequest(w.T, w.handler, method, target, body, "agent-token")
}

func (w *comparisonWorld) keyed(token, target, key string, body map[string]any) *httptest.ResponseRecorder {
	w.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		w.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(string(data)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Idempotency-Key", key)
	response := httptest.NewRecorder()
	w.handler.ServeHTTP(response, request)
	return response
}

func (w *comparisonWorld) tokenInDemo(person string) string {
	w.Helper()
	minted := apitest.DispatchRequest(w.T, w.handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "helper", "projects": []string{"DEMO"}}, person)
	if minted.Code != http.StatusCreated {
		w.Fatalf("mint %s's token: %d %s", person, minted.Code, minted.Body.String())
	}
	return apitest.DecodeBody[apitest.AgentTokenResponse](w.T, minted).Token
}

func (w *comparisonWorld) startOn(owner, id string, more map[string]any) *httptest.ResponseRecorder {
	w.Helper()
	body := w.body(more)
	body["id"] = id
	return w.send(http.MethodPost, "/api/v2/"+owner+"/ask-comparisons", body)
}

func (w *comparisonWorld) begin(more map[string]any) (id string) {
	w.Helper()
	id = uuid.NewString()
	w.wantBody(w.startOn("issues/"+w.next, id, more), http.StatusCreated, fmt.Sprintf(`{"id":%q,"state":"running"}`, id))
	return id
}

func (w *comparisonWorld) wantBody(response *httptest.ResponseRecorder, status int, want string) {
	w.Helper()
	const toldNobody = `,"write_recipients":{"known":true,"items":[],"event_ids":[]}`
	if got := strings.Replace(strings.TrimSpace(response.Body.String()), toldNobody, "", 1); response.Code != status || got != want {
		w.Fatalf("the answer is %d %s, want %d %s", response.Code, got, status, want)
	}
}

type comparisonRead struct {
	ID        string           `json:"id"`
	State     string           `json:"state"`
	Reason    string           `json:"reason"`
	WouldGoTo string           `json:"would_go_to"`
	Matches   []map[string]any `json:"matches"`
}

func readPath(id, session string) string {
	return "/api/v2/ask-comparisons/" + id + "?session=" + session
}

func (w *comparisonWorld) ended(id string) comparisonRead {
	w.Helper()
	return testwait.Until(w.T, "the comparison ended", func() (comparisonRead, bool) {
		response := apitest.DispatchRequestBearer(w.T, w.handler, readPath(id, askingSession))
		if response.Code != http.StatusOK {
			w.Fatalf("read the comparison: %d %s", response.Code, response.Body.String())
		}
		read := apitest.DecodeBody[comparisonRead](w.T, response)
		return read, read.State != "running"
	})
}

type createdAsk struct {
	ID         string         `json:"id"`
	Comparison map[string]any `json:"comparison"`
}

func (w *comparisonWorld) createAt(target string, more map[string]any) createdAsk {
	w.Helper()
	response := w.send(http.MethodPost, target, w.body(more))
	if response.Code != http.StatusCreated {
		w.Fatalf("create the question with %v: %d %s, want 201", more, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[createdAsk](w.T, response)
}

func (w *comparisonWorld) create(more map[string]any) createdAsk {
	w.Helper()
	return w.createAt("/api/v2/issues/"+w.next+"/asks", more)
}

type comparisonRow struct {
	outcome, reason, ask, refusal string
	unknown                       bool
	named                         []string
}

func (w *comparisonWorld) row(id string) comparisonRow {
	w.Helper()
	var row comparisonRow
	if err := w.database.Pool.QueryRow(w.Context(), `
		select coalesce(outcome, ''), coalesce(reason, ''), coalesce(ask_id::text, ''), coalesce(refusal_id::text, ''), refusal_unknown, named::text[]
		from ask_comparisons where id = $1`, id).Scan(&row.outcome, &row.reason, &row.ask, &row.refusal, &row.unknown, &row.named); err != nil {
		w.Fatalf("read the row of the comparison %s: %v", id, err)
	}
	return row
}

func (w *comparisonWorld) count(from string, args ...any) int {
	w.Helper()
	var count int
	if err := w.database.Pool.QueryRow(w.Context(), `select count(*) from `+from, args...).Scan(&count); err != nil {
		w.Fatalf("count %s: %v", from, err)
	}
	return count
}

func (w *comparisonWorld) wantTied(created createdAsk, id string, want map[string]any) {
	w.Helper()
	want = maps.Clone(want)
	want["id"] = id
	if fmt.Sprint(created.Comparison) != fmt.Sprint(want) {
		w.Errorf("the create says %v of the comparison, want %v", created.Comparison, want)
	}
	if row := w.row(id); row.ask != created.ID || row.outcome != want["outcome"] {
		w.Errorf("the row is %+v, want the outcome %v and the question %s", row, want["outcome"], created.ID)
	}
}

func TestAskComparisonRefusesARepeatAndLeavesNoQuestion(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	earlier := w.answered(w.earlier, "May I push the branch with password: "+madeUpCode+"?", "Push it, the password: "+madeUpCode+" still holds.")
	asked, events := w.count("asks"), w.count("events")

	id := w.begin(map[string]any{"question": "May I push the rebased branch with password: " + madeUpCode + "?"})
	read := w.ended(id)
	if read.State != "repeat" || len(read.Matches) != 1 {
		t.Fatalf("the comparison reads %+v, want a repeat with one match", read)
	}
	match := read.Matches[0]
	if match["ask"] != earlier || match["issue_key"] != w.earlier || match["href"] != "dispatch://"+w.earlier+"/ask/"+earlier ||
		fmt.Sprint(match["chosen"]) != "[Yes, always]" || match["written"] == nil {
		t.Errorf("the match is %v, want the question %s of %s with its answer", match, earlier, w.earlier)
	}
	if by, _ := match["answered_by"].(map[string]any); by["user"] != "alice" || by["act"] != nil {
		t.Errorf("answered_by is %v, want alice alone", match["answered_by"])
	}
	if shown, _ := json.Marshal(read); strings.Contains(string(shown), madeUpCode) {
		t.Errorf("the answer shows the code: %s", shown)
	}
	requests := w.stand.Requests()
	if len(requests) != 1 {
		t.Fatalf("the model got %d requests, want 1", len(requests))
	}
	for _, held := range []string{"May I push the rebased branch with", "May I push the branch with", "Chose: Yes, always", "Wrote: Push it, the"} {
		if !strings.Contains(requests[0].Text, held) {
			t.Errorf("the model's request lacks %q", held)
		}
	}
	if strings.Contains(string(requests[0].Body), madeUpCode) {
		t.Error("the model's request holds the code")
	}
	if nowAsked, nowEvents := w.count("asks"), w.count("events"); nowAsked != asked || nowEvents != events {
		t.Errorf("after the refusal there are %d questions and %d events, want the %d and %d from before", nowAsked, nowEvents, asked, events)
	}
	if row := w.row(id); row.outcome != "refused" || row.ask != "" || !slices.Equal(row.named, []string{earlier}) {
		t.Errorf("the row is %+v, want refused, by %s and with no question", row, earlier)
	}
	runs := testwait.Until(t, "the model's run is logged", func() ([]map[string]string, bool) {
		runs := apitest.RunRecords(t, w.logged, "ask-compare")
		return runs, len(runs) > 0
	})
	if runs[0]["run"] != id || runs[0]["outcome"] != "compared" || runs[0]["build"] != "abc123" || runs[0]["input_tokens"] == "0" {
		t.Errorf("the model's run is logged as %v, want run %s, compared, with its tokens", runs[0], id)
	}
	if strings.Contains(w.logged.String(), madeUpCode) {
		t.Error("the log holds the code")
	}
}

func TestAskComparisonOfAProjectDocument(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n")
	id := uuid.NewString()
	w.wantBody(w.startOn("artifacts/"+document.ID, id, nil), http.StatusCreated, fmt.Sprintf(`{"id":%q,"state":"running"}`, id))
	if read := w.ended(id); read.State != "clear" {
		t.Fatalf("the comparison reads %+v, want clear", read)
	}
	if text := w.stand.Requests()[0].Text; !strings.Contains(text, " on a project document)") {
		t.Errorf("the model reads no place of the new question: %s", text)
	}
	for _, version := range []string{"v1", "v2"} {
		w.createAt("/api/"+version+"/artifacts/"+document.ID+"/asks", nil)
	}
	w.wantTied(w.createAt("/api/v2/artifacts/"+document.ID+"/asks", map[string]any{"comparison": id}), id, map[string]any{"outcome": "no_match"})
}

func TestAskComparisonTiesACreateOfEachVersion(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	for _, version := range []string{"v1", "v2"} {
		id := w.begin(nil)
		if read := w.ended(id); read.State != "clear" {
			t.Fatalf("the comparison reads %+v, want clear", read)
		}
		w.wantTied(w.createAt("/api/"+version+"/issues/"+w.next+"/asks", map[string]any{"comparison": id}), id, map[string]any{"outcome": "no_match"})
		if line := "outcome=no_match"; strings.Count(w.logged.String(), "id="+id+" "+line) != 1 {
			t.Errorf("the log of %s holds %q not once:\n%s", id, line, w.logged.String())
		}
	}
}

func TestAskComparisonOfAnAgentsAnswerRefusesNothing(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	ask := apitest.CreateSearchAsk(t, w.handler, w.earlier, "May I push the branch?", "Yes, always", "No")
	token := apitest.MintPersonalToken(t, w.handler, "alice", "helper", nil).Token
	if answered := apitest.AnswerAsToken(t, w.handler, ask, token, anotherSession, map[string]any{"selected": []string{"Yes, always"}}); answered.Code != http.StatusOK {
		t.Fatalf("answer through a token: %d %s", answered.Code, answered.Body.String())
	}
	apitest.WindowOwedItems(t, w.database)
	apitest.ProcessAllPending(t, w.database, w.embedder)

	id := w.begin(nil)
	if read := w.ended(id); read.State != "clear" {
		t.Fatalf("the comparison reads %+v, want clear: an agent gave the answer", read)
	}
	w.wantTied(w.create(map[string]any{"comparison": id}), id, map[string]any{"outcome": "agent_only"})
}

func TestAskComparisonNamesNothingHiddenFromTheAsker(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	apitest.CreateSuggestionProject(t, w.handler, "ELDER")
	parent := apitest.CreateSearchIssue(t, w.handler, "ELDER", "Release the tool", "How the tool is released.")
	apitest.SeedExec(t, w.database, "the parent in another project", `update issues set parent_key = $2 where key = $1`, w.next, parent)
	w.answered(parent, "May I push the hidden branch?", "Push it.")
	const member = "robin@example.com"
	testserver.SeedMember(t, w.database, w.deps, member, "restricted", "DEMO")
	token := w.tokenInDemo(member)

	id := uuid.NewString()
	body := w.body(map[string]any{"id": id})
	if started := apitest.AgentRequest(t, w.handler, http.MethodPost, "/api/v2/issues/"+w.next+"/ask-comparisons", body, token); started.Code != http.StatusCreated {
		t.Fatalf("start as the restricted member: %d %s", started.Code, started.Body.String())
	}
	if read := w.ended(id); read.State != "clear" {
		t.Errorf("the restricted member's comparison reads %+v, want clear", read)
	}
	if requests := w.stand.Requests(); len(requests) != 0 {
		t.Errorf("the model got the hidden question: %s", requests[0].Text)
	}
	if read := w.ended(w.begin(nil)); read.State != "repeat" {
		t.Errorf("the comparison of a caller who reads both projects is %+v, want a repeat", read)
	}
}

func TestAskComparisonIsReadByItsOwnSessionAlone(t *testing.T) {
	t.Parallel()
	rig := &comparisonWorld{T: t, embedder: &apitest.FakeEmbedder{}, stand: modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: settlesNone}})}
	options := testserver.TestServerOptions{AskCompare: &core.AskCompare{Model: apitest.StandInModel(rig.stand.URL)}}
	options.Embedder = rig.embedder
	broker := testserver.NewBrokerTokenRigOn(t, options)
	rig.handler, rig.database, rig.deps = broker.Handler, broker.Database, broker.Deps
	apitest.CreateSuggestionProject(t, rig.handler, apitest.BrokerTestProject)
	rig.next = apitest.CreateSearchIssue(t, rig.handler, apitest.BrokerTestProject, "Ship the branch", "How the branch is shipped.")

	id := rig.begin(nil)
	missing := func(id string) string {
		return strings.ReplaceAll(apitest.DispatchRequestBearer(t, rig.handler, readPath(id, anotherSession)).Body.String(), id, "the id")
	}
	refused := func(what string, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if response.Code != status {
			t.Errorf("%s: %d %s, want %d", what, response.Code, response.Body.String(), status)
		}
		apitest.WantCode(t, response, code)
	}
	refused("another session's read", apitest.DispatchRequestBearer(t, rig.handler, readPath(id, anotherSession)), http.StatusNotFound, "ASK_COMPARISON_NOT_FOUND")
	if own, unknown := missing(id), missing(uuid.NewString()); own != unknown {
		t.Errorf("another session's comparison answers %s, and an unknown one %s: want the same", own, unknown)
	}
	refused("a read of no uuid", apitest.DispatchRequestBearer(t, rig.handler, readPath("a-comparison", askingSession)), http.StatusNotFound, "ASK_COMPARISON_NOT_FOUND")
	refused("a read that names no session", apitest.DispatchRequestBearer(t, rig.handler, "/api/v2/ask-comparisons/"+id), http.StatusBadRequest, "SESSION_REQUIRED")
	refused("another session's start with the id", rig.startOn("issues/"+rig.next, id, map[string]any{"actor": map[string]any{"kind": "session", "id": anotherSession}}),
		http.StatusNotFound, "ASK_COMPARISON_NOT_FOUND")
	refused("a start with an id that is no uuid", rig.startOn("issues/"+rig.next, "a-comparison", nil), http.StatusBadRequest, "INVALID_ASK")
	started := rig.body(map[string]any{"id": uuid.NewString()})
	delete(started, "actor")
	refused("a person's start in the browser", apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.next+"/ask-comparisons", started, "alice"),
		http.StatusBadRequest, "SESSION_REQUIRED")

	token := apitest.MintPersonalToken(t, rig.handler, "alice", "helper", nil).Token
	if read := apitest.AgentRequest(t, rig.handler, http.MethodGet, readPath(id, askingSession), nil, token); read.Code != http.StatusOK {
		t.Errorf("a personal token that names the session: %d %s, want 200", read.Code, read.Body.String())
	}
	apitest.SeedExec(t, rig.database, "a session that acts for somebody else",
		`insert into session_owners (session_id, login) values ($1, 'robin@example.com')`, askingSession)
	refused("a personal token that names the session of another person",
		apitest.AgentRequest(t, rig.handler, http.MethodGet, readPath(id, askingSession), nil, token), http.StatusForbidden, "ACTOR_SESSION_MISMATCH")

	caller := testserver.NewBrokerCaller(t)
	broker.Broker.Says("a-proven-session", apitest.LiveNamedToken(caller.Jkt))
	proven := uuid.NewString()
	body := rig.body(map[string]any{"id": proven})
	delete(body, "actor")
	if started := broker.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+rig.next+"/ask-comparisons", "a-proven-session", body)); started.Code != http.StatusCreated {
		t.Fatalf("start by a proven session: %d %s", started.Code, started.Body.String())
	}
	if read := broker.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/ask-comparisons/"+proven, "a-proven-session", nil)); read.Code != http.StatusOK {
		t.Errorf("a proven session reads its own without naming it: %d %s, want 200", read.Code, read.Body.String())
	}
	refused("a proven session's read of another's", broker.Serve(caller.Presenting(t, http.MethodGet, readPath(id, askingSession), "a-proven-session", nil)),
		http.StatusNotFound, "ASK_COMPARISON_NOT_FOUND")
}

func TestAskComparisonStartRecordsTheUseOfItsSession(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	started := apitest.AgentRequest(t, w.handler, http.MethodPost, "/api/v2/issues/"+w.next+"/ask-comparisons",
		w.body(map[string]any{"id": uuid.NewString()}), w.tokenInDemo("alice"))
	if started.Code != http.StatusCreated {
		t.Fatalf("start through a person's token: %d %s", started.Code, started.Body.String())
	}
	testserver.WantSessionUse(t, w.database, askingSession, "", "", "alice", "DEMO")
}

func TestAskComparisonStartRefusesWhatTheCreateRefuses(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	closed := apitest.CreateSearchIssue(t, w.handler, "DEMO", "Closed work", "How it was closed.")
	apitest.SeedExec(t, w.database, "a closed issue", `update issues set status = 'done', closed_at = now() where key = $1`, closed)
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n")
	deleted := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Old handbook", "# Old\n\nHow the tools were kept.\n")
	apitest.SeedExec(t, w.database, "a deleted document", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, deleted.ID)
	spec := testserver.CreateAdviceIssue(t, w.handler, "DEMO", "Has a spec", new("# Spec\n\nHow it is built.\n"))
	absent := "dispatch://" + w.next + "/comment/" + uuid.NewString()
	issue, asked := "issues/"+w.next, w.count("asks")
	for _, c := range []struct {
		what, owner string
		more        map[string]any
	}{
		{"a closed issue", "issues/" + closed, nil},
		{"a missing issue", "issues/DEMO-999", nil},
		{"a missing document", "artifacts/" + uuid.NewString(), nil},
		{"a deleted document", "artifacts/" + deleted.ID, nil},
		{"an issue's document", "artifacts/" + spec.PrimaryArtifactID, nil},
		{"no question", issue, map[string]any{"question": " "}},
		{"a question past its length", issue, map[string]any{"question": strings.Repeat("a", 1001)}},
		{"two options of one label", issue, map[string]any{"options": []map[string]string{{"label": "Yes"}, {"label": "Yes"}}}},
		{"an option without a label", issue, map[string]any{"options": []map[string]string{{"label": ""}}}},
		{"nine options", issue, map[string]any{"options": slices.Repeat([]map[string]string{{"label": "Yes"}}, 9)}},
		{"a kind that is no question", issue, map[string]any{"kind": "approval"}},
		{"an unknown urgency", issue, map[string]any{"urgency": "now"}},
		{"a person who never signed in", issue, map[string]any{"asked_of": "nobody@example.com"}},
		{"an anchor in no document", issue, map[string]any{"anchor": map[string]any{"artifact": uuid.NewString(), "quote": "the tools"}}},
		{"no writer", issue, map[string]any{"actor": nil}},
		{"a place after a node and under none", issue, map[string]any{"after": "dispatch://" + w.next}},
		{"a place under a node that is not there", issue, map[string]any{"under": absent}},
		{"a place after a node that is not there", issue, map[string]any{"under": "dispatch://" + w.next, "after": absent}},
		{"an answer to a node that is not there", issue, map[string]any{"responds_to": absent}},
		{"a place under a node on a document", "artifacts/" + document.ID, map[string]any{"under": "dispatch://" + w.next}},
	} {
		t.Run(c.what, func(t *testing.T) {
			created := w.send(http.MethodPost, "/api/v2/"+c.owner+"/asks", w.body(c.more))
			started := w.startOn(c.owner, uuid.NewString(), c.more)
			if created.Code/100 != 4 {
				t.Fatalf("the create answers %d %s, want a refusal to compare with", created.Code, created.Body.String())
			}
			type refusal struct {
				Code, Error, Title, Detail string
				Status                     int
			}
			if want, got := apitest.DecodeBody[refusal](t, created), apitest.DecodeBody[refusal](t, started); started.Code != created.Code || got != want {
				t.Errorf("the start answers %d %+v, want the create's %d %+v", started.Code, got, created.Code, want)
			}
		})
	}
	if now := w.count("asks"); now != asked {
		t.Errorf("there are %d questions, want the %d from before", now, asked)
	}
	if rows := w.count("ask_comparisons"); rows != 0 {
		t.Errorf("the refused starts left %d rows, want none", rows)
	}
	w.begin(map[string]any{"under": "dispatch://" + w.next})
	id := uuid.NewString()
	w.wantBody(w.startOn("artifacts/"+document.ID, id, nil), http.StatusCreated, fmt.Sprintf(`{"id":%q,"state":"running"}`, id))
}

func TestAskComparisonNotMadeCreatesTheQuestion(t *testing.T) {
	t.Parallel()
	private := func(w *comparisonWorld) { testserver.MakeProjectPrivate(w.T, w.database, w.deps, "DEMO") }
	for _, c := range []struct {
		reason, state string
		reply         modeltest.Reply
		options       func(*testserver.TestServerOptions)
		change        func(*comparisonWorld)
		create        map[string]any
	}{
		{reason: "off", state: "not_made", options: func(o *testserver.TestServerOptions) { o.AskCompare = nil }},
		{reason: "private", state: "not_made", change: private},
		{reason: "search", state: "running", change: func(w *comparisonWorld) { w.embedder.Err = errors.New("no vector today") }},
		{reason: "model", state: "running", reply: modeltest.Reply{Text: "I cannot say."}},
		{reason: "time", state: "running", reply: modeltest.Reply{Text: settlesFirst}, options: func(o *testserver.TestServerOptions) {
			share := modelpace.Share{Deployment: modelpace.Deployment{Kind: "azure", Host: "models.example", Name: "reviewer"}, TokensPerMinute: reviewer.SettleReplyBound + 1}
			o.AskCompare.Model.Pace = modelpace.New(modelpace.Config{}).Join(share)
		}},
		{reason: "unread", state: "running", reply: modeltest.Reply{Text: settlesNone}, create: map[string]any{"unread": true}},
	} {
		t.Run(c.reason, func(t *testing.T) {
			t.Parallel()
			var options []func(*testserver.TestServerOptions)
			if c.options != nil {
				options = append(options, c.options)
			}
			w := newComparisonWorld(t, c.reply, options...)
			w.answered(w.earlier, "May I push the branch?", "Push it.")
			if c.change != nil {
				c.change(w)
			}
			id := uuid.NewString()
			owner := "issues/" + w.next
			send := w.send
			if c.reason == "private" {
				token := w.tokenInDemo("alice")
				send = func(method, target string, body map[string]any) *httptest.ResponseRecorder {
					return apitest.AgentRequest(t, w.handler, method, target, body, token)
				}
			}
			started := send(http.MethodPost, "/api/v2/"+owner+"/ask-comparisons", w.body(map[string]any{"id": id}))
			want := fmt.Sprintf(`{"id":%q,"state":%q}`, id, c.state)
			if c.state == "not_made" {
				want = fmt.Sprintf(`{"id":%q,"state":"not_made","reason":%q}`, id, c.reason)
			}
			w.wantBody(started, http.StatusCreated, want)
			read := testwait.Until(t, "the comparison ended", func() (comparisonRead, bool) {
				read := apitest.DecodeBody[comparisonRead](t, send(http.MethodGet, readPath(id, askingSession), nil))
				return read, read.State != "running"
			})
			if c.create == nil && (read.State != "not_made" || read.Reason != c.reason) {
				t.Errorf("the comparison reads %+v, want not_made for %s", read, c.reason)
			}
			body := w.body(map[string]any{"comparison": id})
			maps.Copy(body, c.create)
			created := send(http.MethodPost, "/api/v2/"+owner+"/asks", body)
			if created.Code != http.StatusCreated {
				t.Fatalf("create the question: %d %s, want 201", created.Code, created.Body.String())
			}
			w.wantTied(apitest.DecodeBody[createdAsk](t, created), id, map[string]any{"outcome": "not_made", "reason": c.reason})
		})
	}
}

func TestAskComparisonLogsNothingThatTheModelsProviderWrote(t *testing.T) {
	t.Parallel()
	const provider = "no such key at https://models.example"
	for _, c := range []struct {
		what, logged string
		reply        modeltest.Reply
	}{
		{"a status", "the settle call ended on provider_error: status 401", modeltest.Reply{Status: http.StatusUnauthorized, Text: provider}},
		{"a reply it cannot read", "the settle call ended on malformed: no detail", modeltest.Reply{Text: provider}},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			w := newComparisonWorld(t, c.reply)
			w.answered(w.earlier, "May I push the branch?", "Push it.")
			if read := w.ended(w.begin(nil)); read.State != "not_made" || read.Reason != "model" {
				t.Errorf("the comparison reads %+v, want not_made for model", read)
			}
			if logged := w.logged.String(); strings.Contains(logged, "models.example") || !strings.Contains(logged, c.logged) {
				t.Errorf("want a line with %q and nothing that the provider wrote, got:\n%s", c.logged, logged)
			}
		})
	}
}

func TestAskComparisonStopsWithTheServer(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	defer close(release)
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: settlesFirst, Hold: release}})
	w := &comparisonWorld{T: t, embedder: &apitest.FakeEmbedder{}, stand: stand}
	options := testserver.TestServerOptions{AskCompare: &core.AskCompare{Model: apitest.StandInModel(stand.URL)}}
	options.Embedder = w.embedder
	handler, deps, _, stop := testserver.NewStoppableTestServer(t, options)
	w.handler, w.deps, w.database = handler, deps, deps.Store
	apitest.CreateSuggestionProject(t, handler, "DEMO")
	w.earlier = apitest.CreateSearchIssue(t, handler, "DEMO", "Rebase the branch", "How the branch is rebased.")
	w.next = apitest.CreateSearchIssue(t, handler, "DEMO", "Ship the branch", "How the branch is shipped.")
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	id := w.begin(nil)
	testwait.Until(t, "the model holds the comparison", func() (int, bool) {
		requests := len(stand.Requests())
		return requests, requests == 1
	})
	stop()
	if row := w.row(id); row.outcome != "" {
		t.Fatalf("the stopped server left the row as %+v, want no outcome", row)
	}
	w.handler, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: w.database})
	apitest.SeedExec(t, w.database, "a comparison of a minute ago", `update ask_comparisons set created_at = created_at - interval '1 minute' where id = $1`, id)
	if read := w.ended(id); read.State != "not_made" || read.Reason != "time" {
		t.Errorf("the comparison that the server left reads %+v, want not_made for time", read)
	}
}

func TestAskComparisonValuesRefuseNoCreate(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	for _, value := range []string{"", " ", "%", "a-comparison", "12345678", uuid.NewString(), strings.Repeat("é", 5000)} {
		for _, more := range []map[string]any{{}, {"force": true}, {"unread": true}, {"force": true, "unread": true}} {
			more = maps.Clone(more)
			more["comparison"] = value
			for _, version := range []string{"v1", "v2"} {
				w.createAt("/api/"+version+"/issues/"+w.next+"/asks", more)
			}
		}
	}
	unknown := uuid.NewString()
	w.wantTied(w.create(map[string]any{"comparison": unknown}), unknown, map[string]any{"outcome": "not_made", "reason": "start"})

	browser := w.body(map[string]any{"comparison": uuid.NewString()})
	delete(browser, "actor")
	if created := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v2/issues/"+w.next+"/asks", browser, "alice"); created.Code != http.StatusCreated {
		t.Errorf("a person's create that names a comparison: %d %s, want 201", created.Code, created.Body.String())
	}
}

func TestAskComparisonThatFailsLosesNoQuestion(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	apitest.SeedExec(t, w.database, "no table of comparisons", `alter table ask_comparisons rename to ask_comparisons_gone`)
	for _, more := range []map[string]any{{"comparison": uuid.NewString()}, {"force": true}} {
		created := w.create(more)
		if created.Comparison != nil {
			t.Errorf("the create says %v of a comparison that no table holds", created.Comparison)
		}
		if stored := w.count("asks where id = $1", created.ID); stored != 1 {
			t.Errorf("the created question is stored %d times, want once", stored)
		}
	}
	if warned := strings.Count(w.logged.String(), "dispatch: could not tie an ask comparison to its question"); warned != 2 {
		t.Errorf("the log holds %d warnings of the two failed ties, want 2:\n%s", warned, w.logged.String())
	}
}

func TestAskComparisonCreateWithoutItsFieldsWritesNoRow(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	for _, version := range []string{"v1", "v2"} {
		for _, more := range []map[string]any{nil, {"unread": true}, {"comparison": "", "force": false, "unread": false}} {
			if created := w.createAt("/api/"+version+"/issues/"+w.next+"/asks", more); created.Comparison != nil {
				t.Errorf("%s: a create with %v answers the comparison %v, want none", version, more, created.Comparison)
			}
		}
	}
	if rows := w.count("ask_comparisons"); rows != 0 {
		t.Errorf("the creates left %d rows, want none", rows)
	}
}

func TestAskComparisonForcedPastARefusal(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	id := w.begin(nil)
	if read := w.ended(id); read.State != "repeat" {
		t.Fatalf("the comparison reads %+v, want a repeat", read)
	}
	for _, c := range []struct {
		named, refusal string
		unknown        bool
	}{{id, id, false}, {id[:8], id, false}, {"", "", false}, {uuid.NewString(), "", true}} {
		created := w.create(map[string]any{"comparison": c.named, "force": true})
		tied, _ := created.Comparison["id"].(string)
		want := map[string]any{"outcome": "forced"}
		if c.unknown {
			want["refusal_unknown"] = true
		}
		w.wantTied(created, tied, want)
		if row := w.row(tied); row.refusal != c.refusal || row.unknown != c.unknown {
			t.Errorf("past %q the row is %+v, want the refusal %q and unknown %t", c.named, row, c.refusal, c.unknown)
		}
	}
	if row := w.row(id); row.ask != "" || row.outcome != "refused" {
		t.Errorf("the refusal's own row is now %+v, want it as it was", row)
	}
}

func TestAskComparisonIsTiedOnceByARepeatedCreate(t *testing.T) {
	t.Parallel()
	const secretAnswer = "Push it before the lantern festival."
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	w.answered(w.earlier, "May I push the branch?", secretAnswer)
	token := apitest.MintPersonalToken(t, w.handler, "alice", "helper", nil).Token
	keyed := func(target, key string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return w.keyed(token, target, key, body)
	}
	id := uuid.NewString()
	start := w.body(map[string]any{"id": id})
	for range 2 {
		w.wantBody(keyed("/api/v2/issues/"+w.next+"/ask-comparisons", "the-start", start), http.StatusCreated, fmt.Sprintf(`{"id":%q,"state":"running"}`, id))
	}
	if read := w.ended(id); read.State != "repeat" {
		t.Fatalf("the comparison reads %+v, want a repeat", read)
	}
	if requests := len(w.stand.Requests()); requests != 1 {
		t.Errorf("the model got %d requests, want 1", requests)
	}

	asked := w.count("asks")
	create := w.body(map[string]any{"comparison": id, "force": true})
	first := keyed("/api/v2/issues/"+w.next+"/asks", "the-create", create)
	again := keyed("/api/v2/issues/"+w.next+"/asks", "the-create", create)
	if first.Code != http.StatusCreated || again.Code != http.StatusCreated {
		t.Fatalf("the create and its repeat answer %d %s and %d %s, want 201", first.Code, first.Body.String(), again.Code, again.Body.String())
	}
	created, repeated := apitest.DecodeBody[createdAsk](t, first), apitest.DecodeBody[createdAsk](t, again)
	if created.ID != repeated.ID || fmt.Sprint(created.Comparison) != fmt.Sprint(repeated.Comparison) || created.Comparison["outcome"] != "forced" {
		t.Errorf("the create answers %+v and its repeat %+v, want the same forced one", created, repeated)
	}
	if now := w.count("asks"); now != asked+1 {
		t.Errorf("the repeated create made %d questions, want 1", now-asked)
	}
	if forced := w.count("ask_comparisons where outcome = 'forced'"); forced != 1 {
		t.Errorf("the repeated create left %d forced rows, want 1", forced)
	}
	if kept := w.count("request_keys where idempotency_key in ('the-start', 'the-create')"); kept != 2 {
		t.Fatalf("%d answers are kept, want the start's and the create's", kept)
	}
	if held := w.count("request_keys k where k::text like '%lantern festival%' or k::text like '%May I push the branch?%'"); held != 0 {
		t.Errorf("%d kept answers hold the earlier question or its answer", held)
	}
}

func TestAskComparisonIsSaidAgainAfterALostAnswer(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n")
	token := apitest.MintPersonalToken(t, w.handler, "alice", "helper", nil).Token
	for _, owner := range []struct{ name, target string }{
		{"an issue, v1", "/api/v1/issues/" + w.next}, {"an issue, v2", "/api/v2/issues/" + w.next},
		{"a document, v1", "/api/v1/artifacts/" + document.ID}, {"a document, v2", "/api/v2/artifacts/" + document.ID},
	} {
		for outcome, more := range map[string]map[string]any{
			"not_made": {"comparison": uuid.NewString()},
			"forced":   {"force": true},
		} {
			t.Run(owner.name+", "+outcome, func(t *testing.T) {
				target := owner.target + "/asks"
				key, asked, rows := uuid.NewString(), w.count("asks"), w.count("ask_comparisons")
				first := w.keyed(token, target, key, w.body(more))
				apitest.RequireTaken(t, "the create", first, http.StatusCreated)
				created := apitest.DecodeBody[createdAsk](t, first)
				if created.Comparison["outcome"] != outcome {
					t.Fatalf("the create says %v of the comparison, want %s", created.Comparison, outcome)
				}
				apitest.LoseAnswer(t, w.database, key)
				again := w.keyed(token, target, key, w.body(more))
				if again.Code != http.StatusCreated || !apitest.Replayed(again) {
					t.Fatalf("the repeat: %d, replayed %t, %s, want 201 replayed", again.Code, apitest.Replayed(again), again.Body.String())
				}
				if repeated := apitest.DecodeBody[createdAsk](t, again); repeated.ID != created.ID || !maps.Equal(repeated.Comparison, created.Comparison) {
					t.Errorf("the repeat answers %+v, want %+v as the create", repeated, created)
				}
				if nowAsked, nowRows := w.count("asks"), w.count("ask_comparisons"); nowAsked != asked+1 || nowRows != rows+1 {
					t.Errorf("the create and its repeat left %d questions and %d rows, want one of each", nowAsked-asked, nowRows-rows)
				}
				if logged := strings.Count(w.logged.String(), "id="+fmt.Sprint(created.Comparison["id"])+" outcome="+outcome); logged != 1 {
					t.Errorf("the comparison is logged %d times, want once", logged)
				}
			})
		}
	}
}

type comparisonStatements struct {
	mu   sync.Mutex
	sent map[*pgx.Conn][]string
}

func (s *comparisonStatements) note(conn *pgx.Conn, sql string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent == nil {
		s.sent = map[*pgx.Conn][]string{}
	}
	s.sent[conn] = append(s.sent[conn], strings.ToLower(strings.Join(strings.Fields(sql), " ")))
}

func (s *comparisonStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.note(conn, data.SQL)
	return ctx
}

func (*comparisonStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*comparisonStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *comparisonStatements) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.note(conn, data.SQL)
}

func (*comparisonStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *comparisonStatements) transactionOf(t *testing.T, marker string) []string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sent := range s.sent {
		at := slices.IndexFunc(sent, func(sql string) bool { return strings.Contains(sql, marker) })
		if at < 0 {
			continue
		}
		from, to := at, at
		for from > 0 && !strings.HasPrefix(sent[from], "begin") {
			from--
		}
		for to < len(sent)-1 && sent[to] != "commit" {
			to++
		}
		return sent[from : to+1]
	}
	t.Fatalf("no connection sent %q", marker)
	return nil
}

func TestAskComparisonIsTiedInTheCreatesTransaction(t *testing.T) {
	t.Parallel()
	statements := &comparisonStatements{}
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone}, func(o *testserver.TestServerOptions) { o.Tracer = statements })
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	id := w.begin(nil)
	if read := w.ended(id); read.State != "clear" {
		t.Fatalf("the comparison reads %+v, want clear", read)
	}
	w.create(map[string]any{"comparison": id})
	const tie = "coalesce(finished_at, $5), ask_id = $3"
	sent := statements.transactionOf(t, tie)
	if !slices.ContainsFunc(sent, func(sql string) bool { return strings.Contains(sql, "insert into asks") }) || sent[len(sent)-1] != "commit" {
		t.Fatalf("the transaction that ties the comparison does not commit the question too:\n%s", strings.Join(sent, "\n"))
	}
	tied := slices.IndexFunc(sent, func(sql string) bool { return strings.Contains(sql, tie) })
	if !strings.HasPrefix(sent[tied-1], "savepoint") || !strings.HasPrefix(sent[tied+1], "release savepoint") {
		t.Fatalf("the tie is not one statement on a savepoint of its own:\n%s", strings.Join(sent, "\n"))
	}
}

func TestAskComparisonRefusedCreateTiesNothing(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	id := w.begin(nil)
	if read := w.ended(id); read.State != "clear" {
		t.Fatalf("the comparison reads %+v, want clear", read)
	}
	apitest.SeedExec(t, w.database, "a closed issue", `update issues set status = 'done', closed_at = now() where key = $1`, w.next)
	refused := w.send(http.MethodPost, "/api/v2/issues/"+w.next+"/asks", w.body(map[string]any{"comparison": id}))
	if refused.Code != http.StatusConflict {
		t.Fatalf("a create on the closed issue: %d %s, want 409", refused.Code, refused.Body.String())
	}
	if row := w.row(id); row.ask != "" || row.outcome != "no_match" {
		t.Errorf("after the refused create the row is %+v, want it as it was", row)
	}
}

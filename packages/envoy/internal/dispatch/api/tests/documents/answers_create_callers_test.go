//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func decisionOf(t *testing.T, login, key string, body map[string]any) *http.Request {
	t.Helper()
	request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, answersRoute, body, "", ""), login)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

func decidedIn(t *testing.T, rig *testserver.PrivateProjectRig, project string) decided {
	t.Helper()
	created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues",
		map[string]string{"project": project, "title": t.Name(), "spec": "A spec.\n"}, apitest.BrokerTestPerson)
	apitest.RequireTaken(t, "create an issue in "+project, created, http.StatusCreated)
	issue := apitest.DecodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	return decided{handler: rig.Handler, database: rig.Database, issue: issue.Key, spec: issue.PrimaryArtifactID}
}

func TestAHiddenDecisionIsRefusedAsOneThatIsNotThere(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	d := decidedIn(t, rig, apitest.PrivateTestProject)
	given := requireDecided(t, "the hidden review", d.send(t, d.body(t, "changes_requested", nil)), http.StatusCreated)
	question := testserver.OpenAskAs(t, rig.Handler, d.issue, "session-asking", "Which option?")
	rig.MakePrivate(t)
	before := d.written(t)
	for _, c := range []struct {
		name, hidden, code string
		body               func(id string) map[string]any
	}{
		{"an answer", question, "ASK_NOT_FOUND", func(id string) map[string]any {
			return map[string]any{"outcome": "answered", "ask": id, "expected_edited_at": nil, "selected": []string{"Yes"}}
		}},
		{"a review", d.spec, "ARTIFACT_NOT_FOUND", func(id string) map[string]any {
			return map[string]any{"outcome": "approved", "artifacts": []map[string]any{{"id": id, "version": 1}}}
		}},
		{"a correction", given.ID, "ANSWER_NOT_FOUND", func(id string) map[string]any {
			return map[string]any{"outcome": "approved", "replaces": id}
		}},
	} {
		missing := uuid.NewString()
		var words [2]string
		for index, id := range []string{c.hidden, missing} {
			requireAnswerRefused(t, c.name+" on "+id, rig.Serve(decisionOf(t, "bob", "", c.body(id))), http.StatusNotFound, c.code)
			words[index] = strings.ReplaceAll(rig.Serve(decisionOf(t, "bob", "", c.body(id))).Body.String(), id, "the id")
		}
		if words[0] != words[1] {
			t.Errorf("%s on a hidden row answers %s, and on no row %s, want the same", c.name, words[0], words[1])
		}
	}
	if after := d.written(t); after != before {
		t.Fatalf("the refusals wrote %s, want %s", after, before)
	}
}

func TestATokenThatNamesAProjectDecidesWhereTheOldRouteLetsIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	d := newDecided(t, rig.Handler, rig.Database, "")
	asPerson := func(what, path string, body map[string]any) *httptest.ResponseRecorder {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, body, apitest.BrokerTestPerson)
		apitest.RequireTaken(t, what, response, http.StatusCreated)
		return response
	}
	asPerson("create another project", "/api/v2/projects", map[string]any{"key": "OTHER", "name": "OTHER"})
	refused, taken := 0, 0
	for _, project := range []string{"OTHER", "BRK"} {
		personal := "Bearer " + apitest.DecodeBody[apitest.AgentTokenResponse](t, asPerson("mint a token", "/api/v1/me/agent-tokens",
			map[string]any{"name": "names " + project, "scopes": []string{"person"}, "projects": []string{project}})).Token
		brokers, answer := "a broker's token that names "+project, apitest.LiveNamedToken(rig.Caller.Jkt)
		answer.Projects = []string{project}
		rig.Broker.Says(brokers, answer)
		for name, request := range map[string]func(method, path string, body map[string]any) *http.Request{
			"a personal token": func(method, path string, body map[string]any) *http.Request {
				return apitest.BrokerRequest(t, method, path, body, personal, "")
			},
			"a broker's token": func(method, path string, body map[string]any) *http.Request {
				return rig.Caller.Presenting(t, method, path, brokers, body)
			},
		} {
			old := testserver.OpenAskAs(t, rig.Handler, d.issue, "session-asking", "Which option?")
			now := testserver.OpenAskAs(t, rig.Handler, d.issue, "session-asking", "Which other option?")
			before := rig.Serve(request(http.MethodPut, "/api/v2/asks/"+old+"/state", map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil}))
			after := rig.Serve(request(http.MethodPost, answersRoute, map[string]any{"outcome": "answered", "ask": now, "text": "Yes.", "expected_edited_at": nil}))
			want, _ := apitest.UnreadableRowRefusal(before)
			if got, _ := apitest.UnreadableRowRefusal(after); got != want || before.Code >= http.StatusBadRequest && before.Code != after.Code {
				t.Errorf("%s that names %s: %d %s, and on the old route %d %s", name, project, after.Code, after.Body, before.Code, before.Body)
			}
			t.Logf("%s that names %s is answered %d %s", name, project, after.Code, want)
			if after.Code >= http.StatusBadRequest {
				refused++
			} else {
				taken++
			}
		}
	}
	if refused == 0 || taken == 0 {
		t.Errorf("%d decisions were refused and %d taken, want some of each", refused, taken)
	}
}

func TestAKeptDecisionIsReadOnlyWhileItsCallerSeesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	d := decidedIn(t, rig, apitest.PrivateTestProject)
	question := testserver.OpenAskAs(t, rig.Handler, d.issue, "session-asking", "Which option?")
	for _, c := range []struct {
		key, code string
		body      map[string]any
	}{
		{"a-kept-answer", "ASK_NOT_FOUND", map[string]any{"outcome": "answered", "ask": question, "expected_edited_at": nil, "text": "The kept words."}},
		{"a-kept-review", "ARTIFACT_NOT_FOUND", map[string]any{"outcome": "changes_requested", "reason": "The kept words.",
			"artifacts": []map[string]any{{"id": d.spec, "version": 1}}}},
	} {
		requireDecided(t, c.key, rig.Serve(decisionOf(t, "bob", c.key, c.body)), http.StatusCreated)
		defer func() {
			refused := rig.Serve(decisionOf(t, "bob", c.key, c.body))
			requireAnswerRefused(t, c.key+" after its caller lost the project", refused, http.StatusNotFound, c.code)
			if strings.Contains(refused.Body.String(), "kept words") {
				t.Errorf("the refusal holds the kept decision: %s", refused.Body)
			}
		}()
	}
	rig.MakePrivate(t)
}

// TestARepeatedRequestDecidesNothingAgain gives a newer decision between a request and its repeat. The newer one has to stand, and the
// repeat gets the decision of its own request, also where that request had found it standing and wrote nothing.
func TestARepeatedRequestDecidesNothingAgain(t *testing.T) {
	t.Parallel()
	const key = "a-decision-sent-again"
	for _, c := range []struct{ on, outcome, newer string }{
		{"question", "answered", "answered"}, {"request", "approved", "changes_requested"}, {"", "approved", "changes_requested"},
	} {
		for status, first := range map[int]string{http.StatusCreated: "recorded it", http.StatusOK: "found it standing"} {
			for kept, answer := range map[bool]string{true: "kept", false: "lost"} {
				t.Run(strings.TrimSpace(c.on+" "+c.outcome)+", the request "+first+", its answer "+answer, func(t *testing.T) {
					t.Parallel()
					handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
					d := newDecided(t, handler, database, c.on)
					body := d.body(t, c.outcome, nil)
					if status == http.StatusOK {
						requireDecided(t, "the decision before the request", d.send(t, body), http.StatusCreated)
					}
					send := func() *httptest.ResponseRecorder {
						response := httptest.NewRecorder()
						handler.ServeHTTP(response, decisionOf(t, apitest.BrokerTestPerson, key, body))
						return response
					}
					given := requireDecided(t, "the request", send(), status)
					correction := map[string]any{"replaces": given.ID, "artifacts": left}
					if c.newer == "answered" {
						correction["text"] = "The newer words."
					}
					newer := requireDecided(t, "the newer decision", d.send(t, d.body(t, c.newer, correction)), http.StatusCreated)
					held, gate := d.written(t), d.gate(t)
					if !kept {
						apitest.LoseAnswer(t, database, key)
					}
					repeat := send()
					again := requireDecided(t, "the repeat", repeat, status)
					if again.ID != given.ID || again.Outcome != c.outcome || again.ID == newer.ID || repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
						t.Errorf("the repeat answered %s with %v, want the decision %s as a replay", repeat.Body, repeat.Header(), given.ID)
					}
					if after := d.written(t); after != held || d.gate(t) != gate {
						t.Errorf("after the repeat the decisions are %s and the document is %s, want %s and %s", after, d.gate(t), held, gate)
					}
				})
			}
		}
	}
}

func TestADecisionThatFailedIsWrittenOnceUnderItsKey(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	d := newDecided(t, handler, database, "request")
	body := d.body(t, "approved", nil)
	before := d.written(t)
	apitest.SeedExec(t, database, "a database that takes no review", `
		create function refuse_reviews() returns trigger language plpgsql as $$ begin raise exception 'no review now'; end $$;
		create trigger refuse_reviews before insert on artifact_reviews for each row execute function refuse_reviews()`)
	send := func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, decisionOf(t, apitest.BrokerTestPerson, "a-decision-that-fails", body))
		return response
	}
	if failed := send(); failed.Code < http.StatusInternalServerError {
		t.Fatalf("the decision that the database refuses = %d %s, want a failure of the server", failed.Code, failed.Body)
	}
	if after := d.written(t); after != before {
		t.Fatalf("the failed decision wrote %s, want %s: all of its reviews and its answer, or none", after, before)
	}
	apitest.SeedExec(t, database, "a database that takes reviews", `drop trigger refuse_reviews on artifact_reviews`)
	given := requireDecided(t, "the decision again under its key", send(), http.StatusCreated)
	held := d.written(t)
	if kept := requireDecided(t, "the kept decision", send(), http.StatusCreated); kept.ID != given.ID || d.written(t) != held {
		t.Fatalf("the kept decision = %s with %s, want %s and nothing more than %s", kept.ID, d.written(t), given.ID, held)
	}
}

func TestOneDecisionSentTwiceAtOnceIsWrittenOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, key string
		other     int
	}{
		{"without a key", "", http.StatusOK}, {"under one key", "one-decision-twice", http.StatusConflict},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			d := newDecided(t, handler, database, "request")
			body := d.body(t, "approved", nil)
			var sent sync.WaitGroup
			var responses [2]*httptest.ResponseRecorder
			for index := range responses {
				request := decisionOf(t, apitest.BrokerTestPerson, c.key, body)
				responses[index] = httptest.NewRecorder()
				sent.Go(func() { handler.ServeHTTP(responses[index], request) })
			}
			sent.Wait()
			statuses := map[int]int{}
			for _, response := range responses {
				statuses[response.Code]++
			}
			// The second request under a key is refused while the first one runs, and gets its answer once that has ended.
			if created := statuses[http.StatusCreated]; created == 0 || created+statuses[c.other] != 2 || created == 2 && c.key == "" {
				t.Fatalf("the two answers are %d %s and %d %s, want one 201 and one %d", responses[0].Code, responses[0].Body, responses[1].Code, responses[1].Body, c.other)
			}
			for _, response := range responses {
				if response.Code == http.StatusConflict {
					requireAnswerRefused(t, "the second request under the key", response, http.StatusConflict, contracts.IdempotencyKeyInFlight)
				}
			}
			if reviews := apitest.ListReviews(t, handler, d.spec); len(reviews) != 1 {
				t.Fatalf("the document has the reviews %+v, want one", reviews)
			}
		})
	}
}

func TestAPersonNamedInADecisionIsTold(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ on, outcome, member string }{
		{"question", "answered", "text"}, {"request", "changes_requested", "reason"},
	} {
		t.Run(c.on+" "+c.outcome, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			apitest.SeedPeople(t, database, apitest.MentionBob)
			d := newDecided(t, handler, database, c.on)
			words := "As [@Bob](dispatch://person/" + apitest.MentionBob + ") said."
			requireDecided(t, "the decision", d.send(t, d.body(t, c.outcome, map[string]any{c.member: words})), http.StatusCreated)
			told := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/threads?state=unread", nil, apitest.MentionBob)
			if told.Code != http.StatusOK || !strings.Contains(told.Body.String(), d.ask) {
				t.Fatalf("the unread threads of %s = %d %s, want the ask %s", apitest.MentionBob, told.Code, told.Body, d.ask)
			}
		})
	}
}

func TestADecisionRecordsItsSessionAndTokenAsTheOldRoutesDo(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	old := newDecided(t, rig.Handler, rig.Database, "")
	now := old
	personal := "Bearer " + testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.BrokerTestPerson, model.ScopePerson)
	recorded := func(ask string) string {
		t.Helper()
		var held string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select string_agg(actor::text || ' ' || coalesce((payload->'answer'->'act')::text, 'no act'), ', ' order by id) from events
			where type = 'ask.answered' and payload->>'id' = $1`, ask).Scan(&held); err != nil {
			t.Fatalf("read the record of the answer to %s: %v", ask, err)
		}
		return held
	}
	for _, c := range []struct {
		name, records string
		request       func(method, path string, body map[string]any) *http.Request
	}{
		{"a broker's token", `"session"`, func(method, path string, body map[string]any) *http.Request {
			return rig.Caller.Presenting(t, method, path, rig.Person, body)
		}},
		{"a personal token", `"token_id"`, func(method, path string, body map[string]any) *http.Request {
			return apitest.BrokerRequest(t, method, path, body, personal, "")
		}},
	} {
		old.ask = testserver.OpenAskAs(t, rig.Handler, old.issue, "session-asking", "Which option?")
		now.ask = testserver.OpenAskAs(t, rig.Handler, now.issue, "session-asking", "Which other option?")
		apitest.RequireTaken(t, "the old route for "+c.name, rig.Serve(c.request(http.MethodPut, "/api/v2/asks/"+old.ask+"/state",
			map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil})), http.StatusOK)
		requireDecided(t, "the decision of "+c.name, rig.Serve(c.request(http.MethodPost, answersRoute, now.body(t, "answered", nil))), http.StatusCreated)
		if was, is := recorded(old.ask), recorded(now.ask); was != is || !strings.Contains(is, c.records) {
			t.Errorf("the decision of %s records %s, want %s with %s", c.name, is, was, c.records)
		}
	}
}

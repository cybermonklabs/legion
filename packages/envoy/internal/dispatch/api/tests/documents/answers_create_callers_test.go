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
)

func decisionOf(t *testing.T, login, key string, body map[string]any) *http.Request {
	t.Helper()
	request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, answersRoute, body, "", ""), login)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

func TestAHiddenDecisionIsRefusedAsOneThatIsNotThere(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.PrivateTestProject, "A hidden decision", "A spec.\n")
	d := decided{handler: rig.Handler, database: rig.Database, issue: issue.Key, spec: issue.PrimaryArtifactID}
	given := requireDecided(t, "the hidden review", d.send(t, d.body(t, "changes_requested", nil)), http.StatusCreated)
	question := testserver.OpenAskAs(t, rig.Handler, issue.Key, "session-asking", "Which option?")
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

func TestAKeptDecisionIsReadOnlyWhileItsCallerSeesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.PrivateTestProject, "A kept decision", "A spec.\n")
	question := testserver.OpenAskAs(t, rig.Handler, issue.Key, "session-asking", "Which option?")
	for _, c := range []struct {
		key, code string
		body      map[string]any
	}{
		{"a-kept-answer", "ASK_NOT_FOUND", map[string]any{"outcome": "answered", "ask": question, "expected_edited_at": nil, "text": "The kept words."}},
		{"a-kept-review", "ARTIFACT_NOT_FOUND", map[string]any{"outcome": "changes_requested", "reason": "The kept words.",
			"artifacts": []map[string]any{{"id": issue.PrimaryArtifactID, "version": 1}}}},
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
		want      map[int]int
	}{
		{"without a key", "", map[int]int{http.StatusCreated: 1, http.StatusOK: 1}},
		{"under one key", "one-decision-twice", map[int]int{http.StatusCreated: 2}},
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
			for status, count := range c.want {
				if statuses[status] != count {
					t.Fatalf("the two answers are %s and %s, want statuses %v", responses[0].Body, responses[1].Body, c.want)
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
		{"question", "answered", "text"}, {"question", "declined", "reason"}, {"request", "changes_requested", "reason"},
	} {
		t.Run(c.on+" "+c.outcome, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			apitest.SeedPeople(t, database, apitest.MentionBob)
			d := newDecided(t, handler, database, c.on)
			words := "As [@Bob](dispatch://person/" + apitest.MentionBob + ") said."
			requireDecided(t, "the decision", d.send(t, d.body(t, c.outcome, map[string]any{c.member: words})), http.StatusCreated)
			told := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/mentions", nil, apitest.MentionBob)
			if told.Code != http.StatusOK || !strings.Contains(told.Body.String(), d.ask) {
				t.Fatalf("the mentions of %s = %d %s, want the ask %s", apitest.MentionBob, told.Code, told.Body, d.ask)
			}
		})
	}
}

func TestADecisionRecordsItsSessionAndTokenAsTheOldRoutesDo(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	personal := "Bearer " + testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.BrokerTestPerson)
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
		old, now := newDecided(t, rig.Handler, rig.Database, "question"), newDecided(t, rig.Handler, rig.Database, "question")
		apitest.RequireTaken(t, "the old route for "+c.name, rig.Serve(c.request(http.MethodPut, "/api/v2/asks/"+old.ask+"/state",
			map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil})), http.StatusOK)
		requireDecided(t, "the decision of "+c.name, rig.Serve(c.request(http.MethodPost, answersRoute, now.body(t, "answered", nil))), http.StatusCreated)
		if was, is := recorded(old.ask), recorded(now.ask); was != is || !strings.Contains(is, c.records) {
			t.Errorf("the decision of %s records %s, want %s with %s", c.name, is, was, c.records)
		}
	}
}

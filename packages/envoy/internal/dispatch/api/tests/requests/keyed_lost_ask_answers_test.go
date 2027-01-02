//go:build testhooks

package requests_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
)

func withoutSuggestions(t *testing.T, response *httptest.ResponseRecorder) (answer map[string]any, suggestions map[string]any) {
	t.Helper()
	answer = apitest.DecodeBody[map[string]any](t, response)
	advice, _ := answer["advice"].(map[string]any)
	if advice == nil {
		t.Fatalf("the answer holds no advice: %s", response.Body.String())
	}
	suggestions, _ = advice["suggestions"].(map[string]any)
	delete(advice, "suggestions")
	return answer, suggestions
}

func TestAnAskWhoseAnswerWasLostReplaysTheAskItOpened(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key
	document := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n").ID
	holder := apitest.CreateIssue(t, handler, map[string]string{"project": "CORE", "title": "Where the rollout order was argued"}, "alice").Key
	for _, create := range []struct {
		name, route string
		body        map[string]any
		exact       bool
	}{
		{"an ask under an issue's node, /api/v2", "/api/v2/issues/" + issue + "/asks", map[string]any{"question": "Which region goes first?", "under": "dispatch://" + issue}, true},
		{"an ask on a project document, /api/v2", "/api/v2/artifacts/" + document + "/asks", map[string]any{"question": "Which design goes first?"}, true},
		{"an ask under an issue's node, the one address", "/api/v2/asks", map[string]any{"issue": issue, "question": "Which cluster goes first?", "under": "dispatch://" + issue}, true},
		{"an ask on a project document, the one address", "/api/v2/asks", map[string]any{"artifact": document, "question": "Which draft goes first?"}, true},
		{"an ask on an issue, /api/v1", "/api/v1/issues/" + issue + "/asks", map[string]any{"question": "Which zone goes first?"}, false},
		{"an ask on a project document, /api/v1", "/api/v1/artifacts/" + document + "/asks", map[string]any{"question": "Which page goes first?"}, false},
	} {
		t.Run(create.name, func(t *testing.T) {
			apitest.CreateThreadComment(t, handler, holder, map[string]any{"body": create.body["question"].(string) + " The one with the most load."}, "alice")
			key := uuid.NewString()
			send := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, handler, http.MethodPost, create.route, create.body, "alice", key)
			}
			first := send()
			if first.Code != http.StatusCreated || apitest.Replayed(first) {
				t.Fatalf("first: status=%d replayed=%v body=%s, want 201 run fresh", first.Code, apitest.Replayed(first), first.Body.String())
			}
			want, offered := withoutSuggestions(t, first)
			listed, _ := offered["related"].([]any)
			if len(listed) == 0 {
				t.Fatalf("the first answer suggests no related item: %s, want one, so the repeat's check can fail", first.Body.String())
			}
			if id, _ := want["id"].(string); id == "" {
				t.Fatalf("the first answer names no ask: %s", first.Body.String())
			}
			if under, named := create.body["under"]; named && want["under"] != under {
				t.Fatalf("the first answer stands under %v, want %v", want["under"], under)
			}

			kept := send()
			if kept.Code != http.StatusCreated || !apitest.Replayed(kept) || kept.Body.String() != first.Body.String() {
				t.Fatalf("a repeat of the kept answer: status=%d replayed=%v body=%s, want the first bytes %s",
					kept.Code, apitest.Replayed(kept), kept.Body.String(), first.Body.String())
			}

			again := repeatAfterLostAnswer(t, database, key, send)
			if again.Code != http.StatusCreated || !apitest.Replayed(again) {
				t.Fatalf("a repeat after the lost answer: status=%d replayed=%v body=%s, want 201 replayed", again.Code, apitest.Replayed(again), again.Body.String())
			}
			got, suggestions := withoutSuggestions(t, again)
			if recipients, _ := got["write_recipients"].(map[string]any); recipients != nil && recipients["known"] != false {
				t.Fatalf("the repeat claims to know its write's recipients: %v", recipients)
			}
			delete(got, "write_recipients")
			delete(want, "write_recipients")
			members := maps.Clone(want)
			if create.exact {
				maps.Copy(members, got)
			}
			for _, name := range slices.Sorted(maps.Keys(members)) {
				if !reflect.DeepEqual(got[name], want[name]) {
					t.Errorf("a repeat after the lost answer gives %s = %v, want the first answer's %v", name, got[name], want[name])
				}
			}
			if t.Failed() {
				t.FailNow()
			}
			if related, made := suggestions["related"].([]any); !made || len(related) != 0 ||
				suggestions["outcome"] != searchkit.RelatedNotMade || suggestions["missing"] != searchkit.ReplayedSuggestions().Missing {
				t.Fatalf("the repeat's suggestions = %v, want no related item, %s, and why none was made: %q",
					suggestions, searchkit.RelatedNotMade, searchkit.ReplayedSuggestions().Missing)
			}
			for _, item := range listed {
				if id, _ := item.(map[string]any)["id"].(string); id == "" || strings.Contains(again.Body.String(), id) {
					t.Fatalf("the repeat names the related item %v of the first answer, whose check nothing keeps: %s", item, again.Body.String())
				}
			}
			if rows := apitest.CountRows(t, database, `select count(*) from asks where question = $1`, create.body["question"]); rows != 1 {
				t.Fatalf("the store holds %d asks of the question, want 1", rows)
			}
		})
	}
}

// The route refuses this caller before it looks at the key, so the kept answer is never read.
func TestAnAskRepeatedByACallerWhoLostTheIssueLearnsNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "A private question", nil)
	rig.MakePrivate(t)
	path := "/api/v2/issues/" + issue + "/asks"
	body := map[string]any{"question": "Which region goes first?"}
	key := uuid.NewString()
	first := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, body, apitest.BrokerTestPerson, key)
	apitest.RequireTaken(t, "the person's own ask", first, http.StatusCreated)
	id := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, first).ID
	scoped := func(key string) *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPost, path, apitest.ScopedToken, body)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	fresh := scoped(uuid.NewString())
	again := repeatAfterLostAnswer(t, rig.Database, key, func() *httptest.ResponseRecorder { return scoped(key) })
	freshCode, _ := testserver.RefusalOf(t, fresh)
	againCode, _ := testserver.RefusalOf(t, again)
	if fresh.Code < 400 || again.Code != fresh.Code || againCode != freshCode || apitest.Replayed(again) || strings.Contains(again.Body.String(), id) {
		t.Fatalf("the scoped repeat: status=%d code=%s replayed=%v body=%s, want the refusal of a fresh scoped ask, %d %s, naming no ask",
			again.Code, againCode, apitest.Replayed(again), again.Body.String(), fresh.Code, freshCode)
	}
}

const anotherSessionID = "ses_a1b2c3d4e5f6"

var anotherSession = map[string]any{"kind": "session", "id": anotherSessionID}

func TestAnAskRepeatedByATokenThatMayNotWriteAsItsActorLearnsNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "A question two credentials read", nil)
	document := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Design notes", "# Design notes\n").ID
	for _, create := range []struct {
		name, route, question string
		place                 map[string]any
	}{
		{"an ask on an issue, /api/v2", "/api/v2/issues/" + issue + "/asks", "Which region goes first?", nil},
		{"an ask on a project document, /api/v2", "/api/v2/artifacts/" + document + "/asks", "Which design goes first?", nil},
		{"an ask on an issue, the one address", "/api/v2/asks", "Which cluster goes first?", map[string]any{"issue": issue}},
		{"an ask on a project document, the one address", "/api/v2/asks", "Which draft goes first?", map[string]any{"artifact": document}},
		{"an ask on an issue, /api/v1", "/api/v1/issues/" + issue + "/asks", "Which zone goes first?", nil},
		{"an ask on a project document, /api/v1", "/api/v1/artifacts/" + document + "/asks", "Which page goes first?", nil},
	} {
		t.Run(create.name, func(t *testing.T) {
			body := map[string]any{"question": create.question, "actor": anotherSession}
			maps.Copy(body, create.place)
			key := uuid.NewString()
			browser := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, create.route, body, apitest.BrokerTestPerson, key)
			}
			token := func(key string) *httptest.ResponseRecorder {
				request := rig.Caller.Presenting(t, http.MethodPost, create.route, apitest.ScopedToken, body)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			first := browser()
			apitest.RequireTaken(t, "the browser's ask", first, http.StatusCreated)
			id := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, first).ID
			mismatch := apicode.ActorSessionMismatch.Name()
			fresh := token(uuid.NewString())
			if code, _ := testserver.RefusalOf(t, fresh); fresh.Code != http.StatusForbidden || code != mismatch {
				t.Fatalf("the token's own ask: status=%d body=%s, want 403 %s", fresh.Code, fresh.Body.String(), mismatch)
			}
			again := repeatAfterLostAnswer(t, rig.Database, key, func() *httptest.ResponseRecorder { return token(key) })
			if code, _ := testserver.RefusalOf(t, again); again.Code != fresh.Code || code != mismatch || apitest.Replayed(again) || strings.Contains(again.Body.String(), id) {
				t.Fatalf("the token's repeat: status=%d replayed=%v body=%s, want the refusal of its own ask, 403 %s, naming no ask",
					again.Code, apitest.Replayed(again), again.Body.String(), mismatch)
			}
			own := browser()
			if got := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, own).ID; own.Code != http.StatusCreated || !apitest.Replayed(own) || got != id {
				t.Fatalf("the browser's repeat: status=%d replayed=%v body=%s, want 201 replayed with ask %s", own.Code, apitest.Replayed(own), own.Body.String(), id)
			}
		})
	}
}

func TestAnAskRepeatedWhileItsAnswerIsBeingLostIsAnsweredFromTheAsk(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key
	document := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n").ID
	for _, create := range []struct{ name, route string }{
		{"an ask on an issue, /api/v2", "/api/v2/issues/" + issue + "/asks"},
		{"an ask on a project document, /api/v2", "/api/v2/artifacts/" + document + "/asks"},
		{"an ask on an issue, /api/v1", "/api/v1/issues/" + issue + "/asks"},
		{"an ask on a project document, /api/v1", "/api/v1/artifacts/" + document + "/asks"},
	} {
		t.Run(create.name, func(t *testing.T) {
			key := uuid.NewString()
			send := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, handler, http.MethodPost, create.route, map[string]any{"question": "Which region goes first?"}, "alice", key)
			}
			first := send()
			apitest.RequireTaken(t, "the ask", first, http.StatusCreated)
			held, err := database.Pool.Exec(t.Context(), `update request_keys set status = null, headers = null, response = null, leased_at = now() where idempotency_key = $1`, key)
			if err != nil || held.RowsAffected() != 1 {
				t.Fatalf("put the first request back in flight: %v (%d rows)", err, held.RowsAffected())
			}
			waited := 0
			(*api.ServerRepeatFoundInFlightForTest(served)) = func() { waited++; apitest.LoseAnswer(t, database, key) }
			again := send()
			(*api.ServerRepeatFoundInFlightForTest(served)) = nil
			if waited != 1 {
				t.Fatalf("the repeat found the first request in flight %d times, want once", waited)
			}
			opened, repeated := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, first).ID, apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, again).ID
			if again.Code != http.StatusCreated || !apitest.Replayed(again) || repeated != opened {
				t.Fatalf("the repeat: status=%d replayed=%v body=%s, want 201 replayed with ask %s", again.Code, apitest.Replayed(again), again.Body.String(), opened)
			}
		})
	}
}

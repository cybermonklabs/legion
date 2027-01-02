//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func newDeliveryHandler(t *testing.T) (http.Handler, *store.Store, string) {
	t.Helper()
	listener, _ := apitest.NewMentionListener(t)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastAnyRun, Relay: true,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Rebuild the quay", "before").Key
	apitest.CreateInteractionIssue(t, handler, "OTHER", "Dredge the basin", "before")
	testserver.SeedMember(t, database, deps, limitedMember, "restricted", "TEST")
	return handler, database, issue
}

const limitedMember = "bob@example.com"

func attemptsPath(post, target string) string {
	return "/api/v2/deliveries/" + displaymodel.DeliveryID(post, target) + "/attempts"
}

type deliveryAnswer struct {
	displaymodel.DeliveryItem
	Recipients *model.WriteRecipients `json:"write_recipients"`
}

func requireAttempts(t *testing.T, what string, response *httptest.ResponseRecorder, want ...int) deliveryAnswer {
	t.Helper()
	answer := apitest.DecodeBody[deliveryAnswer](t, apitest.WantStatus(t, what, response, http.StatusCreated))
	got := []int{}
	for _, attempt := range answer.Attempts {
		got = append(got, attempt.Attempt)
	}
	if len(got) != len(want) {
		t.Fatalf("%s: the attempts %v, want %v: %s", what, got, want, response.Body)
	}
	for at := range want {
		if got[at] != want[at] {
			t.Fatalf("%s: the attempts %v, want %v: %s", what, got, want, response.Body)
		}
	}
	return answer
}

func TestARepeatedRetryAnswersTheAttemptsOfItsFirstAnswer(t *testing.T) {
	t.Parallel()
	handler, database, issue := newDeliveryHandler(t)
	for name, created := range map[string]*httptest.ResponseRecorder{
		"a comment": apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments",
			map[string]any{"body": "Is it dry?", "mentions": []map[string]any{{"target": "session:s1"}}}, "alice"),
		"a message": apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/messages",
			map[string]any{"body": "Is it dry?", "target": "session:s1", "delivery": "btw"}, "alice"),
	} {
		post := testserver.CreatedID(t, created)
		testserver.AwaitIntentsSettled(t, database, post)
		path, key := attemptsPath(post, "session:s1"), uuid.NewString()
		send := func(key string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, handler, http.MethodPost, path, map[string]any{"delivery": "steer"}, "alice", key)
		}
		first := requireAttempts(t, name+", sent again", send(key), 1, 2)
		if sent := first.Attempts[1]; sent.Delivery != "steer" || sent.State != model.DeliveryStateSent || sent.Agent == nil || *sent.Agent != "s1" {
			t.Errorf("the new attempt of %s is %+v, want a steer that s1 got", name, sent)
		}
		requireAttempts(t, name+", sent a third time", send(uuid.NewString()), 1, 2, 3)
		repeat := send(key)
		if !apitest.Replayed(repeat) {
			t.Errorf("the repeat for %s is no kept answer: %d %s", name, repeat.Code, repeat.Body)
		}
		if again := requireAttempts(t, "the repeat for "+name, repeat, 1, 2); again.Recipients == nil || first.Recipients == nil || again.Recipients.Known != first.Recipients.Known ||
			len(again.Recipients.Items) != len(first.Recipients.Items) {
			t.Errorf("the repeat for %s names the recipients %+v, want those of the first answer, %+v", name, again.Recipients, first.Recipients)
		}
		requireAttempts(t, name+", sent after the repeat", send(uuid.NewString()), 1, 2, 3, 4)
	}
}

func TestAKeyOfAnOlderAddressSendsNothingAtTheDeliverysOwn(t *testing.T) {
	t.Parallel()
	handler, database, issue := newDeliveryHandler(t)
	for _, kind := range []struct {
		name, posts, lock string
		create, older     map[string]any
	}{
		{"comment", "comments", `select 1 from comments where id = $1 for update`,
			map[string]any{"body": "Is it dry?", "mentions": []map[string]any{{"target": "session:s1"}}},
			map[string]any{"delivery": "steer", "target": "session:s1"}},
		{"message", "messages", `select 1 from comments where id = $1 for update`,
			map[string]any{"body": "Is it dry?", "target": "session:s1", "delivery": "btw"},
			map[string]any{"delivery": "steer"}},
	} {
		t.Run(kind.name, func(t *testing.T) {
			post := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/"+kind.posts, kind.create, "alice"))
			testserver.AwaitIntentsSettled(t, database, post)
			atOlder := func(key string) *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/"+kind.posts+"/"+post+"/deliveries", kind.older, "alice", key)
			}
			atDelivery := func(key string) *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, handler, http.MethodPost, attemptsPath(post, "session:s1"), map[string]any{"delivery": "steer"}, "alice", key)
			}
			requireReused := func(what, key string) {
				t.Helper()
				if response := atDelivery(key); response.Code != http.StatusUnprocessableEntity || apitest.RefusalCode(response.Body.Bytes()) != contracts.IdempotencyKeyReused {
					t.Errorf("%s: %d %s, want 422 %s", what, response.Code, response.Body, contracts.IdempotencyKeyReused)
				}
			}

			neverArrived := uuid.NewString()
			requireAttempts(t, "a key that no request used", atDelivery(neverArrived), 1, 2)
			requireAttempts(t, "the repeat of it", atDelivery(neverArrived), 1, 2)

			committed := uuid.NewString()
			apitest.WantStatus(t, "the retry at the older address", atOlder(committed), http.StatusCreated)
			requireReused("the key of a retry that the older address stored", committed)
			requireAttempts(t, "the same retry under another key", atDelivery(uuid.NewString()), 1, 2, 3, 4)

			running, release := uuid.NewString(), apitest.HoldLock(t, database, kind.lock, post)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- atOlder(running) }()
			apitest.AwaitLockWaiters(t, database, 1)
			requireReused("the key of a retry that the older address still runs", running)
			release()
			apitest.WantStatus(t, "the retry that was held", apitest.AwaitAnswer(t, answered, "the retry that was held"), http.StatusCreated)
			requireReused("the key of the retry that was held", running)
			requireAttempts(t, "the same retry under one more key", atDelivery(uuid.NewString()), 1, 2, 3, 4, 5, 6)
		})
	}
}

func TestARetryToAnAgentThatTheReaderLostSightOfTellsNothingOfIt(t *testing.T) {
	t.Parallel()
	handler, database, issue := newDeliveryHandler(t)
	seedLogins(t, database, "s1", "{TEST}")
	apitest.SeedExec(t, database, "the agents' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	post := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/messages",
		map[string]any{"body": "Is it dry?", "target": "session:s1", "delivery": "btw"}, limitedMember))
	testserver.AwaitIntentsSettled(t, database, post)
	send := func(key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, attemptsPath(post, "session:s1"), map[string]any{"delivery": "steer"}, limitedMember, key)
	}
	seen := uuid.NewString()
	if first := requireAttempts(t, "the retry to an agent of the project", send(seen), 1, 2); first.Recipients == nil || len(first.Recipients.EventIDs) != 1 {
		t.Fatalf("the retry names the recipients %+v, want the one event that it wrote", first.Recipients)
	}

	seedLogins(t, database, "s1", "{OTHER}")
	hidden := uuid.NewString()
	for name, response := range map[string]*httptest.ResponseRecorder{
		"the repeat":                send(seen),
		"a new retry":               send(hidden),
		"the repeat of a new retry": send(hidden),
	} {
		answer := apitest.DecodeBody[deliveryAnswer](t, apitest.WantStatus(t, name, response, http.StatusCreated))
		if answer.Recipients == nil || answer.Recipients.Known || len(answer.Recipients.Items) != 0 || len(answer.Recipients.EventIDs) != 0 {
			t.Errorf("%s names the recipients %+v, want none, no event and known false", name, answer.Recipients)
		}
		for _, attempt := range answer.Attempts {
			if attempt.State != model.DeliveryStatePending || attempt.EnvelopeID != nil {
				t.Errorf("%s tells what became of an attempt: %+v", name, attempt)
			}
		}
	}
}

func TestADeliveryToARoleIsSentAgainToTheRole(t *testing.T) {
	t.Parallel()
	handler, database, issue := newDeliveryHandler(t)
	for target, holder := range map[string]string{"role:reviewer": "s1", "role:unheld": ""} {
		post := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments",
			map[string]any{"body": "Is it dry?", "mentions": []map[string]any{{"target": target}, {"target": "session:s2"}}}, "alice"))
		testserver.AwaitIntentsSettled(t, database, post)
		answer := requireAttempts(t, "the retry to "+target, apitest.DispatchRequest(t, handler, http.MethodPost, attemptsPath(post, target),
			map[string]any{"delivery": "steer"}, "alice"), 1, 2)
		if answer.ID != post+":"+target || answer.Target != target {
			t.Errorf("the answer is delivery %s to %s, want %s:%s", answer.ID, answer.Target, post, target)
		}
		if got := answer.Attempts[1].Agent; (got == nil) != (holder == "") || got != nil && *got != holder {
			t.Errorf("the new attempt to %s went to %v, want %q", target, got, holder)
		}
	}
}

func TestADeliveryThatCannotBeSentAgainIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, issue := newDeliveryHandler(t)
	create := func(kind string, body map[string]any) string {
		t.Helper()
		body["body"] = "Is it dry?"
		post := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/"+kind, body, "alice"))
		if len(body) > 1 {
			testserver.AwaitIntentsSettled(t, database, post)
		}
		return post
	}
	comment := create("comments", map[string]any{"mentions": []map[string]any{{"target": "session:s1"}}})
	message := create("messages", map[string]any{"target": "session:s1", "delivery": "btw"})
	toNobody := create("comments", map[string]any{})
	deleted := map[string]string{
		"comments": create("comments", map[string]any{"mentions": []map[string]any{{"target": "session:s1"}}}),
		"messages": create("messages", map[string]any{"target": "session:s1", "delivery": "btw"}),
	}
	for kind, post := range deleted {
		apitest.WantStatus(t, "delete one of the "+kind, apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/"+kind+"/"+post, nil, "alice"), http.StatusOK)
	}
	steer := map[string]any{"delivery": "steer"}
	for _, row := range []struct {
		name, path string
		body       map[string]any
		status     int
		code       string
		says       string
	}{
		{"a deleted comment", attemptsPath(deleted["comments"], "session:s1"), steer, http.StatusGone, "COMMENT_DELETED", "deleted"},
		{"a deleted message", attemptsPath(deleted["messages"], "session:s1"), steer, http.StatusGone, "COMMENT_DELETED", "deleted"},
		{"a comment to nobody", attemptsPath(toNobody, "session:s1"), steer, http.StatusNotFound, "DELIVERY_NOT_FOUND", toNobody},
		{"a receiver that the comment does not name", attemptsPath(comment, "session:s2"), steer, http.StatusNotFound, "DELIVERY_NOT_FOUND", "session:s2"},
		{"a receiver that the message does not name", attemptsPath(message, "session:s2"), steer, http.StatusNotFound, "DELIVERY_NOT_FOUND", "session:s2"},
		{"a comment with no receiver named", "/api/v2/deliveries/" + comment + "/attempts", steer, http.StatusNotFound, "DELIVERY_NOT_FOUND", comment},
		{"an id of no form", "/api/v2/deliveries/the-last-one/attempts", steer, http.StatusNotFound, "DELIVERY_NOT_FOUND", "the-last-one"},
		{"a mode that is none", attemptsPath(comment, "session:s1"), map[string]any{"delivery": "shout"}, http.StatusBadRequest, "INVALID_INPUT", "delivery"},
		{"no mode", attemptsPath(comment, "session:s1"), map[string]any{}, http.StatusBadRequest, "INVALID_INPUT", "delivery"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, row.path, row.body, "alice")
		if response.Code != row.status || apitest.RefusalCode(response.Body.Bytes()) != row.code || !strings.Contains(response.Body.String(), row.says) {
			t.Errorf("%s: %d %s, want %d %s that says %q", row.name, response.Code, response.Body, row.status, row.code, row.says)
		}
	}
	for _, post := range []string{comment, message} {
		answer := requireAttempts(t, "the first retry after the refusals", apitest.DispatchRequest(t, handler, http.MethodPost, attemptsPath(post, "session:s1"),
			map[string]any{"delivery": "steer", "target": "session:s2"}, "alice"), 1, 2)
		if sent := answer.Attempts[1]; answer.Target != "session:s1" || sent.Agent == nil || *sent.Agent != "s1" {
			t.Errorf("a target beside the id sent %+v to %s, want the receiver that the id names", sent, answer.Target)
		}
	}
}

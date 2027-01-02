//go:build testhooks

package rest_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

const directTarget = "session:" + apitest.DirectSession

func newDeliveryRig(t *testing.T) *testserver.DirectPostRig {
	t.Helper()
	return testserver.NewDirectPostRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
}

func deliveryPath(post, target string) string {
	return "/api/v2/deliveries/" + displaymodel.DeliveryID(post, target)
}

type changedDelivery struct {
	displaymodel.DeliveryItem
	Body            *string `json:"body"`
	AlreadyAccepted bool    `json:"already_accepted"`
}

func requireChanged(t *testing.T, what string, response *httptest.ResponseRecorder, id, target string, attempts int) changedDelivery {
	t.Helper()
	delivery := apitest.DecodeBody[changedDelivery](t, apitest.WantStatus(t, what, response, http.StatusOK))
	if delivery.ID != id+":"+target || delivery.Target != target || delivery.Attempts == nil || len(delivery.Attempts) != attempts {
		t.Fatalf("%s answers %s, want the delivery %s:%s with %d attempts", what, response.Body, id, target, attempts)
	}
	return delivery
}

func changeAs(t *testing.T, rig *testserver.DirectPostRig, by, post, state string, members map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"state": state, "attempt": 1, "actor": apitest.SessionActorOf(by)}
	maps.Copy(body, members)
	return apitest.BearerRequest(t, rig.Handler, http.MethodPatch, deliveryPath(post, directTarget), body)
}

func TestASessionTakesItsDeliveryOnce(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t)
	token, text := rig.SessionToken(apitest.DirectSession, false), apitest.DirectText("A direct post to S")
	for _, state := range []string{"accepted", "saved"} {
		t.Run(state, func(t *testing.T) {
			post, key := rig.Post(t, apitest.DirectSession, text), uuid.NewString()
			take := func(key string) *httptest.ResponseRecorder {
				return rig.SendUnderKey(t, token, http.MethodPatch, deliveryPath(post, directTarget), key, map[string]any{"state": state, "attempt": 1})
			}
			first := take(key)
			taken := requireChanged(t, "the take", first, post, directTarget, 1)
			if at := taken.Attempts[0]; at.AcceptedAt == nil || at.AcceptedAs == nil || *at.AcceptedAs != "user_turn" ||
				at.Agent == nil || *at.Agent != apitest.DirectSession || at.Delivery != "steer" {
				t.Errorf("the take answers %s, want the attempt that S took as its user's turn", first.Body)
			}
			if taken.Body == nil || *taken.Body != text || taken.AlreadyAccepted {
				t.Errorf("the take answers %s, want the text, and no word of an earlier take", first.Body)
			}
			repeat := take(key)
			if again := requireChanged(t, "the repeat under the key", repeat, post, directTarget, 1); !apitest.Replayed(repeat) ||
				again.Body == nil || *again.Body != text || again.AlreadyAccepted || again.Attempts[0].AcceptedAt == nil {
				t.Errorf("the repeat under the key answers %s (replayed: %t), want the first answer", repeat.Body, apitest.Replayed(repeat))
			}
			another := take(uuid.NewString())
			if again := requireChanged(t, "the take under another key", another, post, directTarget, 1); again.Body == nil || *again.Body != text || !again.AlreadyAccepted {
				t.Errorf("the take under another key answers %s, want the text and already_accepted", another.Body)
			}
			if events := commentEvents(t, rig.Database, "comment.accepted", post); len(events) != 1 {
				t.Errorf("the post has %d comment.accepted, want one", len(events))
			}
		})
	}
}

func TestASessionReportsThatADeliveryFailed(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t)
	token, text := rig.SessionToken(apitest.DirectSession, false), apitest.DirectText("A direct post to S")
	post, key := rig.Post(t, apitest.DirectSession, text), uuid.NewString()
	before := len(commentEvents(t, rig.Database, "comment.delivery", post))
	report := func(key, why string) *httptest.ResponseRecorder {
		return rig.SendUnderKey(t, token, http.MethodPatch, deliveryPath(post, directTarget), key, map[string]any{"state": "failed", "attempt": 1, "error": why})
	}
	for what, response := range map[string]*httptest.ResponseRecorder{
		"the report":             report(key, "the tool is missing"),
		"the repeat":             report(key, "the tool is missing"),
		"a report of its own":    report(uuid.NewString(), "another reason"),
		"a report after another": report(uuid.NewString(), "one more reason"),
	} {
		failed := requireChanged(t, what, response, post, directTarget, 1)
		if at := failed.Attempts[0]; at.State != "failed" || at.Error == nil || *at.Error != "the tool is missing" {
			t.Errorf("%s answers %+v, want the attempt failed with the first reason", what, at)
		}
		if failed.Body != nil || failed.AlreadyAccepted {
			t.Errorf("%s answers %s, want no text of the post", what, response.Body)
		}
	}
	if events := commentEvents(t, rig.Database, "comment.delivery", post); len(events) != before+1 {
		t.Errorf("the reports appended %d comment.delivery, want one", len(events)-before)
	}

	answered := rig.Post(t, apitest.DirectSession, text)
	requireGatePassed(t, "S's answer", rig.DirectAnswer(t, "v2", answered, apitest.DirectSession, map[string]any{"attempt": 1, "body": "An answer."}))
	state := testserver.DirectPostState(t, rig, answered)
	late := requireChanged(t, "a report on an answered attempt", changeAs(t, rig, apitest.DirectSession, answered, "failed", map[string]any{"error": "too late"}), answered, directTarget, 1)
	if at := late.Attempts[0]; at.State != "sent" || at.Error != nil || at.ReplyID == nil {
		t.Errorf("a report on an answered attempt answers %+v, want the attempt with its reply", at)
	}
	if after := testserver.DirectPostState(t, rig, answered); after != state {
		t.Errorf("a report on an answered attempt turned\n%s\ninto\n%s", state, after)
	}
}

func TestAFailureOfASideQuestionStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t)
	token := rig.SessionToken(apitest.DirectSession, false)
	question, late := rig.DefinitionFor(t, apitest.DirectSession, true), rig.DefinitionFor(t, apitest.DirectSession, false)
	written := func() (stored string) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select concat_ws(' | ',
				(select string_agg(definitions::text, ',' order by id) from definitions),
				(select count(*) from comments), (select count(*) from comment_mentions), (select count(*) from comment_deliveries))`).Scan(&stored); err != nil {
			t.Fatalf("read what is stored: %v", err)
		}
		return stored
	}
	before, key := written(), uuid.NewString()
	fail := func(key string) *httptest.ResponseRecorder {
		return rig.SendUnderKey(t, token, http.MethodPatch, deliveryPath(question, directTarget), key, map[string]any{"state": "failed", "attempt": 1, "error": "no time"})
	}
	for _, report := range []struct {
		name, key string
		replayed  bool
	}{{"the report", key, false}, {"its repeat", key, true}, {"a second report", uuid.NewString(), false}} {
		response := fail(report.key)
		if delivery := requireChanged(t, report.name, response, question, directTarget, 0); delivery.Body != nil || apitest.Replayed(response) != report.replayed {
			t.Errorf("%s answers %s (replayed: %t), want no text, and replayed: %t", report.name, response.Body, apitest.Replayed(response), report.replayed)
		}
	}
	shared := func(by, id string, attempt int, state string, members map[string]any) *httptest.ResponseRecorder {
		body := map[string]any{"attempt": attempt}
		maps.Copy(body, members)
		return changeAs(t, rig, by, id, state, body)
	}
	why := map[string]any{"error": "no time"}
	apitest.RequireDirectRefusal(t, "a report after the wait", shared(apitest.DirectSession, late, 1, "failed", why), http.StatusConflict, "DEFINITION_ANSWER_LATE", "")
	for what, response := range map[string]*httptest.ResponseRecorder{
		"T's report":                     shared(apitest.StrangerSession, question, 1, "failed", why),
		"S's report on a second attempt": shared(apitest.DirectSession, question, 2, "failed", why),
		"S's take":                       shared(apitest.DirectSession, question, 1, "accepted", nil),
	} {
		apitest.RequireDirectRefusal(t, what, response, http.StatusNotFound, "DELIVERY_NOT_FOUND", "")
	}
	if after := written(); after != before {
		t.Errorf("the reports turned\n%s\ninto\n%s", before, after)
	}
}

func TestAChangeOfADeliveryThatSaysTooMuchOrTooLittleIsRefused(t *testing.T) {
	t.Parallel()
	rig := newDeliveryRig(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post to S"))
	before := testserver.DirectPostState(t, rig, post)
	for _, row := range []struct {
		name, state, member string
		members             map[string]any
	}{
		{"a failure with no reason", "failed", "error", nil},
		{"a failure in the words that Dispatch writes itself", "failed", "error", map[string]any{"error": sessionanswers.MessageReplacedErrors[0]}},
		{"the outcome of a command on a text that is none", "failed", "command_outcome", map[string]any{"error": "no", "command_outcome": "not_sent"}},
		{"an outcome that is none", "failed", "command_outcome", map[string]any{"error": "no", "command_outcome": "maybe"}},
		{"a failure with the proof of a take", "failed", "first_handling", map[string]any{"error": "no", "first_handling": "a token"}},
		{"a failure with a time of a take", "failed", "envoy_stored_at", map[string]any{"error": "no", "envoy_stored_at": "2027-01-02T03:04:05Z"}},
		{"a failure with a span of a take", "failed", "plugin_receipt_to_accept_ms", map[string]any{"error": "no", "plugin_receipt_to_accept_ms": 3}},
		{"a take with an error", "accepted", "error", map[string]any{"error": "no"}},
		{"a take with the outcome of a command", "saved", "command_outcome", map[string]any{"command_outcome": "ran"}},
		{"a state that is none", "read", "state", nil},
		{"attempt 0", "accepted", "attempt", map[string]any{"attempt": 0}},
		{"an attempt past every number", "accepted", "attempt", map[string]any{"attempt": 1 << 40}},
	} {
		response := changeAs(t, rig, apitest.DirectSession, post, row.state, row.members)
		apitest.RequireDirectRefusal(t, row.name, response, http.StatusBadRequest, "INVALID_INPUT", "")
		if !strings.Contains(response.Body.String(), row.member) {
			t.Errorf("%s: %s names no %s", row.name, response.Body, row.member)
		}
	}
	if after := testserver.DirectPostState(t, rig, post); after != before {
		t.Errorf("the refused changes turned\n%s\ninto\n%s", before, after)
	}
}

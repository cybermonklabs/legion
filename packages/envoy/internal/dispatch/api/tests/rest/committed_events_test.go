//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func requireWrite(t *testing.T, handler http.Handler, method, target string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, method, target, body, "alice")
	if response.Code != want {
		t.Fatalf("%s %s: status=%d body=%s, want %d", method, target, response.Code, response.Body.String(), want)
	}
	return response
}

// Every event an API write commits is counted once under its type: after writes that commit events
// of at least ten types, each type's count equals the rows it gained in the events table. Two of
// them, a priority change and a close, also give the project's controller a feed, which the database
// stores as they commit. A write whose commit fails after it appended its event (a deferred trigger
// refuses a comment and an issue at commit) adds neither a row nor a count, and a second server on
// the same database, whose relay carries every one of those events to its subscribers, counts none
// of them.
func TestCommittedEventCountsMatchTheEventsTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	_, _, relayDeps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	relayRegistry := metrics.New()
	t.Cleanup(relayDeps.Events.Count(relayRegistry, database.Pool))
	relay := api.NewEventStreamRelayForTest(testserver.DirectServer(relayDeps), t.Context())
	subscription, err := relay.Subscribe(t.Context(), access.LiveEventsBufferForTest)
	if err != nil {
		t.Fatalf("subscribe to the second server's relay: %v", err)
	}
	defer subscription.Cancel()
	apitest.RefuseEventsAtCommit(t, database, "refused at its commit")
	tally, end := apitest.TallyEvents(t, deps.Events, database)
	t.Cleanup(end)

	key := testserver.CreatePlainIssue(t, handler, "COUNT")
	apitest.PublishControllers(t, database, "COUNT")
	comment := testserver.CreatedID(t, requireWrite(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "First."}, http.StatusCreated))
	requireWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "First, edited."}, http.StatusOK)
	requireWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": "Renamed"}, http.StatusOK)
	requireWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"priority": 1}, http.StatusOK)
	requireWrite(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{"id": "count-the-events", "title": "Count the events", "description": "Counted."}, http.StatusCreated)
	ask := testserver.CreatedID(t, requireWrite(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": "Count them?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, http.StatusCreated))
	requireWrite(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, http.StatusOK)
	requireWrite(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]any{"pinned": true}, http.StatusOK)
	requireWrite(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{}, http.StatusOK)
	requireWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, http.StatusOK)
	requireWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, http.StatusOK)
	for path, body := range map[string]map[string]any{
		"/api/v1/issues/" + key + "/comments": {"body": "Refused at its commit."},
		"/api/v1/issues":                      {"project": "COUNT", "title": "Refused at its commit"},
	} {
		if refused := apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice"); refused.Code < 500 {
			t.Fatalf("the write to %s refused at its commit answered %d %s, want a server error", path, refused.Code, refused.Body.String())
		}
	}

	_, gained := tally.AwaitCounted(t, "after every write")
	if len(gained) < 10 {
		t.Fatalf("the writes committed events of %d types (%v), want at least 10", len(gained), slices.Sorted(maps.Keys(gained)))
	}
	if gained["comment.created"] != 1 || gained["issue.created"] != 1 || gained[model.ControllerFeedEventType] != 2 {
		t.Fatalf("the events table gained %v, want one comment.created and one issue.created, since the refused ones rolled back, and the two feeds of the priority change and the close", gained)
	}

	var last int64
	if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&last); err != nil {
		t.Fatalf("read the last event: %v", err)
	}
	testwait.Until(t, "the second server's relay to carry the last event", func() (int64, bool) {
		subscription.Wake()
		for {
			select {
			case relayed, open := <-subscription.Events:
				if !open {
					t.Fatal("the second server's relay ended its subscription")
				}
				if relayed.Event.ID >= last {
					return relayed.Event.ID, true
				}
			default:
				return 0, false
			}
		}
	})
	if counted := apitest.CommittedCounts(t, relayRegistry); len(counted) != 0 {
		t.Fatalf("the second server counted %v for the events it relayed, want nothing: each event is counted by the process that committed it", counted)
	}
}

// An unsubscribe request is counted once its commit returned, whether the listener then takes the
// topics off the session's record or fails. No removal is counted with it: the session's own
// program reports that later.
func TestARemoveRequestCountsItsEvent(t *testing.T) {
	t.Parallel()
	for _, failing := range []bool{false, true} {
		t.Run(fmt.Sprintf("the listener failing %v", failing), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			key := testserver.CreateTestIssue(t, testserver.NewSubscribersHandler(t, database, ""), "TEST", "Issue")
			envoyURL, listener := testserver.NewFakeListener(t, map[string][]string{
				"planner": {"notifications.dispatch.issue." + key + ".>"},
			}, nil)
			listener.FailUnsubscribe = failing
			broker := events.NewBroker()
			registry := metrics.New()
			t.Cleanup(broker.Count(registry, database.Pool))
			handler := testserver.SubscribersHandlerOn(t, database, envoyURL, broker)

			requireWrite(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, http.StatusAccepted)
			counts := apitest.CommittedCounts(t, registry)
			if counts["subscription.remove_requested"] != 1 || counts["subscription.removed"] != 0 {
				t.Fatalf("counted %v, want subscription.remove_requested 1 and subscription.removed 0", counts)
			}
		})
	}
}

// A create on each issue route counts its issue.created once, though the route publishes it after
// the ledger that committed it, and a create refused before its commit counts nothing.
func TestIssueCreateCountsOnceOnCommit(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	requireWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ONCE", "name": "Once"}, http.StatusCreated)
	registry := metrics.New()
	t.Cleanup(deps.Events.Count(registry, database.Pool))
	requireWrite(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "ONCE", "title": "Created on v1"}, http.StatusCreated)
	requireWrite(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{"project": "ONCE", "title": "Created on v2", "force": true}, http.StatusCreated)
	if refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "NOWHERE", "title": "No project"}, "alice"); refused.Code == http.StatusCreated {
		t.Fatalf("a create in a project that does not exist answered %d", refused.Code)
	}
	if counts := apitest.CommittedCounts(t, registry); counts["issue.created"] != 2 {
		t.Fatalf("counted %v, want issue.created 2", counts)
	}
}

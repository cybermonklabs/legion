//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A listener that answers no lookup of a session delivers no mention copy: the relay cannot
// resolve the session it sends to, and the mention's attempt fails. A session the comment's route
// or its author route reaches must then still hear the comment from that route's copy on its own
// topic, as it does when no mention names it, rather than from no copy at all.
//
// The comment's own write makes no listener call at all: the relay resolves the mention when it
// sends it (dispatch://INFRA-7343). Nothing releases a lookup of s1, so what ends each try is the
// window the listener client gives its call on the server's clock, a fake the waits below move
// (settledCommentDeliveriesOn, relayOutOfItsRetriesOn), and what ends the retries is the age the
// relay stops trying a transport failure past (relayOutOfItsRetriesOn).
func TestASilentListenerStillLeavesTheSessionOneCopyOfTheComment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		route     string
		replyToS1 bool
	}{
		{name: "the issue's route is the mentioned session", route: "session:s1"},
		{name: "the comment replies in the mentioned session's thread", replyToS1: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := clocktest.New(time.Now())
			var calls apitest.ListenerCalls
			calls.On(clock)
			listener, state := countedMentionListener(t, &calls)
			_ = state.HoldLookups("/v1/registry/s1")
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clock, ControllerDeliveryGate: true})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A silent listener", "before")
			if tc.route != "" {
				if patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
					"route": tc.route,
				}, "alice"); patched.Code != http.StatusOK {
					t.Fatalf("set the route: status=%d body=%s", patched.Code, patched.Body.String())
				}
			}
			input := map[string]any{"body": "Are you there?", "mentions": []map[string]any{{"target": "session:s1"}}}
			if tc.replyToS1 {
				root := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", map[string]any{
					"body": "Where should this go?", "actor": map[string]any{"kind": "session", "id": "s1"},
				})
				input["reply_to"] = apitest.DecodeMentionedComment(t, root).ID
			}
			created := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, input))

			relayOutOfItsRetriesOn(t, database, clock, &calls, created.ID)

			settled := settledCommentDeliveriesOn(t, database, created.ID, clock, &calls)
			if len(settled) != 1 || settled[0].State != "failed" {
				t.Fatalf("the mention to a listener that never answers = %#v, want its one attempt failed", settled)
			}
			if sends := state.Sent(); len(sends) != 0 {
				t.Fatalf("the listener took sends %#v, want none: it answered nothing", sends)
			}
			if !publishedToSession(t, deps, issue.Key, created.ID, "s1") {
				t.Fatalf("no event of comment %s was published to %s, and its mention failed: s1 got no copy of the comment",
					created.ID, contracts.LegacyAgentSubject("s1"))
			}
		})
	}
}

func countedMentionListener(t *testing.T, calls *apitest.ListenerCalls) (*httptest.Server, *apitest.MentionListener) {
	t.Helper()
	inner, state := apitest.NewMentionListener(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.Took()()
		if r.Method == http.MethodGet {
			state.Mu.Lock()
			held := state.HeldLookups[r.URL.Path] != nil
			state.Mu.Unlock()
			if held {
				defer calls.Holding()()
			}
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	return listener, state
}

func startOutbox(t *testing.T, deps core.Deps, timers clock.Clock) (stop func()) {
	t.Helper()
	roles := &apitest.HeldRoles{}
	roles.Hold("reviewer", "s1")
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Broker: deps.Events, Listen: deps.Store.Pool.Listener, Clock: timers, Intents: testserver.RelayOf(deps),
			RoleClaims: roles, Sessions: roles,
			Publisher:              testserver.AdmittedOutboxPublisher{Publisher: apitest.AcceptingPublisher{}, Admission: testserver.ControllerDeliveryAdmission(t, deps.Store)},
			ControllerDeliveryGate: true,
		}).Run(ctx)
	}()
	return func() {
		cancel()
		testwait.Receive(t, "the outbox to stop", stopped)
	}
}

func publishedToSession(t *testing.T, deps core.Deps, issueKey, commentID, sessionID string) bool {
	t.Helper()
	stop := startOutbox(t, deps, nil)
	defer stop()
	testwait.Until(t, "the outbox to publish every event of "+issueKey, func() (string, bool) {
		unpublished := apitest.UnpublishedEvents(t, deps.Store, issueKey)
		return fmt.Sprintf("%d events unpublished", unpublished), unpublished == 0
	})
	rows, err := deps.Store.Pool.Query(context.Background(), `
		select published_destinations from event_delivery
		where issue_key = $1 and (payload->>'id' = $2 or payload->>'comment_id' = $2)
	`, issueKey, commentID)
	if err != nil {
		t.Fatalf("read the destinations of comment %s's events: %v", commentID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var destinations []string
		if err := rows.Scan(&destinations); err != nil {
			t.Fatalf("scan destinations: %v", err)
		}
		if slices.Contains(destinations, contracts.LegacyAgentSubject(sessionID)) {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read destinations: %v", err)
	}
	return false
}

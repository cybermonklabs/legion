//go:build testhooks

package delivery_test

import (
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAMentionMakesItsSessionKnownOnceTheListenerAnswersForIt(t *testing.T) {
	t.Parallel()
	stoppedOrLive := func(t *testing.T) string { return apitest.StoppedAndLive(t).Url }
	handingOff := func(t *testing.T) string { return apitest.NewStoppedAgentListener(t).URL }
	known := func(handler http.Handler, session string) []core.KnownSessionForTest {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet,
			"/api/v1/agents/known?"+url.Values{"id": {session}}.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("known sessions for %s: %d %s", session, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[api.KnownSessionsForTest](t, response).Sessions
	}
	for _, tc := range []struct {
		name     string
		session  string
		listener func(*testing.T) string
		settles  string
		want     []core.KnownSessionForTest
	}{
		{name: "a session the listener does not know", session: "s-never-held", listener: stoppedOrLive,
			settles: model.DeliveryStateFailed, want: []core.KnownSessionForTest{}},
		{name: "a stopped session the listener keeps the mention for", session: "s1", listener: stoppedOrLive,
			settles: model.DeliveryStateQueued, want: []core.KnownSessionForTest{{SessionID: "s1"}}},
		{name: "a stopped session the listener hands to its daemon", session: apitest.StoppedAgent, listener: handingOff,
			settles: model.DeliveryStateSent, want: []core.KnownSessionForTest{{SessionID: apitest.StoppedAgent}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			front := apitest.NewListenerLog(t, tc.listener(t))
			release := front.Hold(t)
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: front.Url, Relay: true, EnvoyTimeout: apitest.PastAnyRun})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A mention on its way", "before")
			target := "session:" + tc.session
			comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "Over to dispatch://agent/" + tc.session + ".", "mentions": []map[string]any{{"target": target}},
			}))
			lookup := apitest.ListenerLookupPath(target)
			testwait.Until(t, "the mention's lookup to reach the listener", func() ([]apitest.ListenerRequest, bool) {
				requests := front.Since(0)
				return requests, slices.ContainsFunc(requests, func(request apitest.ListenerRequest) bool { return request.Path == lookup })
			})

			if row := apitest.CommentAttemptRow(t, database, comment.ID, target, 1); row != "pending///" {
				t.Fatalf("the mention's attempt while the listener holds its lookup = %q, want it pending with no session", row)
			}
			if got := known(handler, tc.session); len(got) != 0 {
				t.Fatalf("known sessions while the mention is pending = %+v, want none: nothing has answered for %s",
					got, tc.session)
			}

			release()
			if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != tc.settles {
				t.Fatalf("the settled mention = %#v, want one attempt %s", settled, tc.settles)
			}
			if got := known(handler, tc.session); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("known sessions once the mention settled = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The whole batch is one statement, however many ids it names: the identity is read on the
// untraced pool, and the sight gate's resolve of the caller's viewer is left out
// (withoutViewerResolve), so what is counted is the route's own work.
// If this test fails because it is brittle, delete it.

//go:build testhooks

package delivery_test

import (
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAMentionMakesItsSessionKnownOnceTheListenerAnswersForIt(t *testing.T) {
	t.Parallel()
	stoppedOrLive := func(t *testing.T) string { return apitest.StoppedAndLive(t).Url }
	handingOff := func(t *testing.T) string { return apitest.NewStoppedAgentListener(t).URL }
	known := func(t *testing.T, handler http.Handler, session string) []access.KnownSessionForTest {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet,
			"/api/v2/known-sessions?"+url.Values{"id": {session}}.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("known sessions for %s: %d %s", session, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[core.PageForTest[access.KnownSessionForTest]](t, response).Items
	}
	for _, tc := range []struct {
		name     string
		session  string
		listener func(*testing.T) string
		settles  string
		want     []access.KnownSessionForTest
	}{
		{name: "a session the listener does not know", session: "s-never-held", listener: stoppedOrLive,
			settles: model.DeliveryStateFailed, want: []access.KnownSessionForTest{}},
		{name: "a stopped session the listener keeps the mention for", session: "s1", listener: stoppedOrLive,
			settles: model.DeliveryStateQueued, want: []access.KnownSessionForTest{{SessionID: "s1"}}},
		{name: "a stopped session the listener hands to its daemon", session: apitest.StoppedAgent, listener: handingOff,
			settles: model.DeliveryStateSent, want: []access.KnownSessionForTest{{SessionID: apitest.StoppedAgent}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			front := newListenerLog(t, tc.listener(t))
			release := front.Hold(t)
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: front.url, Relay: true, EnvoyTimeout: apitest.PastAnyRun})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A mention on its way", "before")
			target := "session:" + tc.session
			comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "Over to dispatch://agent/" + tc.session + ".", "mentions": []map[string]any{{"target": target}},
			}))
			lookup := listenerLookupPath(target)
			testwait.Until(t, "the mention's lookup to reach the listener", func() ([]listenerRequest, bool) {
				requests := front.Since(0)
				return requests, slices.ContainsFunc(requests, func(request listenerRequest) bool { return request.path == lookup })
			})

			if row := apitest.CommentAttemptRow(t, database, comment.ID, target, 1); row != "pending///" {
				t.Fatalf("the mention's attempt while the listener holds its lookup = %q, want it pending with no session", row)
			}
			if got := known(t, handler, tc.session); len(got) != 0 {
				t.Fatalf("known sessions while the mention is pending = %+v, want none: nothing has answered for %s",
					got, tc.session)
			}

			release()
			if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != tc.settles {
				t.Fatalf("the settled mention = %#v, want one attempt %s", settled, tc.settles)
			}
			if got := known(t, handler, tc.session); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("known sessions once the mention settled = %+v, want %+v", got, tc.want)
			}
		})
	}
}

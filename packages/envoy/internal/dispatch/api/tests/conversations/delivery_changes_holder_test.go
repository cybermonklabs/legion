//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestWhoeverStandsInForASessionReportsThatItsDeliveryFailed has the live holder of a role, and the session that took another's
// place, report a delivery that went to the session before them. Only the listener says who they are, so where it does not answer,
// the report is refused with a code that asks for it again, and changes nothing.
func TestWhoeverStandsInForASessionReportsThatItsDeliveryFailed(t *testing.T) {
	t.Parallel()
	const before, now, other = "ses_before", "ses_now", "ses_other"
	listener := apitest.NewRoleRouteListener(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules, EnvoyURL: listener.Server.URL, Relay: true})
	rig := &testserver.RoleRouteReplies{
		Listener: listener, Handler: handler, Database: database,
		Issue: apitest.CreateInteractionIssue(t, handler, "TEST", "Rebuild the quay", "before").Key,
	}
	silent := func(is bool) {
		listener.Mu.Lock()
		defer listener.Mu.Unlock()
		listener.Silent = is
	}
	listener.Claim("reviewer", before, true)
	ofRole := rig.Mention(t, "reviewer", before, "Is it dry?").ID
	ofSession := rig.MentionOf(t, "session:"+before, before, "Is it dry?").ID
	direct := rig.Direct(t, before, "Is it dry?").ID
	listener.Claim("reviewer", now, true)
	listener.Replace(before, now)

	for _, row := range []struct{ name, post, target string }{
		{"a comment to a role that another session holds now", ofRole, "role:reviewer"},
		{"a comment to a session that another replaced", ofSession, "session:" + before},
		{"a text to a session that another replaced", direct, "session:" + before},
	} {
		t.Run(row.name, func(t *testing.T) {
			report := func(by string) *httptest.ResponseRecorder {
				return apitest.BearerRequest(t, handler, http.MethodPatch, "/api/v2/deliveries/"+displaymodel.DeliveryID(row.post, row.target),
					map[string]any{"state": "failed", "attempt": 1, "error": "no tool", "actor": apitest.SessionActorOf(by)})
			}
			requireRefused := func(what string, response *httptest.ResponseRecorder, status int, code string) {
				t.Helper()
				if response.Code != status || apitest.RefusalCode(response.Body.Bytes()) != code {
					t.Errorf("%s: %d %s, want %d %s", what, response.Code, response.Body, status, code)
				}
				if attempts := testserver.SettledCommentDeliveries(t, database, row.post); len(attempts) != 1 || attempts[0].State != "sent" {
					t.Errorf("%s left %+v, want the one attempt as it was sent", what, attempts)
				}
			}
			requireRefused("the report of a session that the listener does not name", report(other), http.StatusForbidden, "ACTOR_SESSION_MISMATCH")
			silent(true)
			defer silent(false)
			requireRefused("the report while the listener does not answer", report(now), http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE")
			silent(false)

			answer := apitest.DecodeBody[displaymodel.DeliveryItem](t, apitest.WantStatus(t, "the report of the session that stands in", report(now), http.StatusOK))
			if len(answer.Attempts) != 1 {
				t.Fatalf("the report answers %+v, want the one attempt", answer)
			}
			if at := answer.Attempts[0]; at.State != "failed" || at.Error == nil || *at.Error != "no tool" || at.Agent == nil || *at.Agent != before {
				t.Errorf("the report answers %+v, want the attempt of %s, failed with the reason", at, before)
			}
		})
	}
}

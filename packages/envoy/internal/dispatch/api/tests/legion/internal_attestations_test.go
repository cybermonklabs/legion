//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func daemonOfAStranger(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue) testserver.TourCaller {
	t.Helper()
	project, stranger := core.LegionProjectOfForTest(issue.Key), testserver.TourPerson("mallory")
	caller := testserver.NewBrokerCaller(t)
	token := testserver.LiveDaemonTokenOf(caller.Jkt, project)
	token.Person = stranger.Login
	const daemonToken = "the-daemon-of-a-person-who-does-not-see-its-project"
	tour.BrokerSays(daemonToken, token)
	testserver.MakeProjectPrivateFor(t, tour.Database, *api.ServerDepsForTest(tour.Served), project, "alice")
	apitest.WantStatus(t, "the daemon's person reads the issue",
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/issues/"+issue.Key, nil, stranger.Login), http.StatusNotFound)
	return testserver.TourCaller{Token: daemonToken, Broker: caller}
}

// TestAVerdictCountsOnceAtBothItsAddresses records a verdict on a task and one on its pull request in a
// project that only its daemon's token opens, whichever address gets the verdict first.
func TestAVerdictCountsOnceAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	for _, order := range reportOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			tour := testserver.NewRouteTour(t)
			issue := tour.Issue(t)
			daemon := daemonOfAStranger(t, tour, issue)
			callers := newIssueCallers(tour, daemon)
			verdict := func(word string) map[string]any {
				return apitest.AttestationBody(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue.Key)), uuid.NewString(), word)
			}
			record := func(body map[string]any, key string) func(string) *http.Request {
				return callers.send(t, http.MethodPut, http.MethodPut, daemon, body, key)
			}
			for what, of := range map[string]string{
				"the verdict on a task":           "/attestations/1/build/tester/1",
				"the verdict on its pull request": "/pull-request-attestations/1/build/tester/1/acme/widgets/7",
			} {
				first, other := order.first+"/issues/"+issue.Key+of, order.other+"/issues/"+issue.Key+of
				callers.requireWrittenOnce(t, what, first, other, record(verdict("pass"), ""))
				later, key := verdict("fail"), uuid.NewString()
				later["entry"] = 2
				recorded := apitest.WantStatus(t, what+" of a later entry", tour.Serve(record(later, key)(first)), http.StatusOK)
				callers.requireRepeated(t, "its repeat at the other address", recorded, record(later, key)(other))
				reused := tour.Serve(record(verdict("pass"), key)(other))
				if code, _ := testserver.RefusalOf(t, reused); code != apicode.KeyReused.Name() {
					t.Errorf("another verdict under the key answered %d %s, want %s", reused.Code, reused.Body.String(), apicode.KeyReused.Name())
				}
				callers.requireSame(t, issueTarget{missingIssueBeside(issue.Key), of, of, []addressedRequest{
					{"the daemon, of an issue that does not exist", http.StatusForbidden, apicode.ProjectScope.Name(), record(verdict("pass"), "")},
				}})
			}
		})
	}
}

package delivery

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestADeliveryPassWithNoCatchUpOrOwedEnvelopeAsksGitHubNothingForCIResults: acme/widgets is a
// project's default repository, and GitHub holds run 7001 of ci-results.yaml, completed an hour ago
// with no read of it stored, whose workflow_run event never reached Dispatch. With no catch-up
// request and no owed envelope, a delivery reconcile pass, with delivery configured or not, must send
// GitHub no request for CI results (no listing or state read of a CI-results workflow, no request
// about a run or an artifact, no read of the spec files or a workflow file, no listing of the App's
// installations), and the run must stay unread. A read of the run made afterwards with the reader on
// the same client is seen by the same count, so the count can see such a request.
func TestADeliveryPassWithNoCatchUpOrOwedEnvelopeAsksGitHubNothingForCIResults(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		configured bool
	}{
		{name: "delivery configured", configured: true},
		{name: "delivery not configured"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedProjectRepository(t, ctx, pool, ciResultsProject, "CI results", deliveryRepo)
			if row.configured {
				seedDeliverySettings(t, ctx, pool)
			}
			github := newCIEventsGitHub(t)
			github.addRun(ciResultsRunID, "completed", time.Now().Add(-time.Hour))

			NewReconcile(pool, github.client, events.NewBroker(), NewAttributor()).runOnce(ctx)
			if asked := github.ciResultsRequests(0); len(asked) != 0 {
				t.Fatalf("the pass asked GitHub for CI results with no catch-up request and no owed envelope: %v", asked)
			}
			if stored, found := storedReadOf(t, pool, deliveryRepo); found {
				t.Fatalf("the pass recorded %+v for run %d, want no read", stored, ciResultsRunID)
			}

			sent := github.sent()
			if _, err := NewCIResults(pool, github.client).Read(ctx, ciResultsProject, ciResultsKey); err != nil {
				t.Fatalf("the control read of run %d: %v", ciResultsRunID, err)
			}
			if asked := github.ciResultsRequests(sent); !slices.Contains(asked, runPath(ciResultsRunID)) {
				t.Fatalf("the count saw %v of a direct read of run %d, want its read of the run: the count cannot see a CI-results request", asked, ciResultsRunID)
			}
		})
	}
}

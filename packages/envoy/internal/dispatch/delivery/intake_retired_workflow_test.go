package delivery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestWorkflowCompletionDoesNotReadRetiredCIResultsRuns(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, "CIRS", "CI results", deliveryRepo)
	github := newFakeGitHub(t)
	var requested atomic.Int64
	github.handle("GET /repos/acme/widgets/actions/runs/{run}", func(w http.ResponseWriter, r *http.Request) {
		requested.Add(1)
		http.NotFound(w, r)
	})
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	for i, row := range []struct{ file, event, branch string }{
		{"ci-results.yaml", "schedule", "main"},
		{"ci-results-push.yaml", "push", "topic"},
	} {
		payload, err := json.Marshal(map[string]string{
			"kind": "workflow", "action": "completed", "repo": deliveryRepo, "path": ".github/workflows/" + row.file,
			"event": row.event, "head_branch": row.branch, "status": "completed", "conclusion": "success",
			"head_sha": fmt.Sprintf("%040d", 7001), "run_id": fmt.Sprint(7001 + i), "run_attempt": "1",
		})
		if err != nil {
			t.Fatal(err)
		}
		subject := contracts.GithubWorkflowSubject("acme", "widgets", strings.ReplaceAll(row.file, ".", "_"), "completed")
		publishGitHubEnvelope(t, natsClient, subject, string(payload))
		awaitAcknowledged(t, natsClient)
	}

	if got := requested.Load(); got != 0 {
		t.Fatalf("workflow completion fetched %d retired CI-results runs, want none", got)
	}
}

package delivery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestDeliveryDeployAPullRequestRunOfTheDeployWorkflowIsNoDeploy: a completed run of the deploy
// workflow from main whose event is pull_request or pull_request_target, which the listener relays
// from this release on, stores no deploy run and records no deploy, on the live intake and on the
// replay of an owed envelope, and is not owed: the intake answers it with no error, and the replay
// clears it. Before the relay no such run reached Dispatch, so this keeps the deploy eligibility of
// the release before. The control is the same run started by a push: it is stored as a deploy run
// and records one deploy, by the same routes and the same reads.
func TestDeliveryDeployAPullRequestRunOfTheDeployWorkflowIsNoDeploy(t *testing.T) {
	t.Parallel()
	const runID = 8101
	for _, row := range []struct {
		event  string
		deploy bool
	}{
		{event: "pull_request"},
		{event: "pull_request_target"},
		{event: "push", deploy: true},
	} {
		for _, live := range []bool{true, false} {
			route := "owed replay"
			if live {
				route = "live"
			}
			t.Run(row.event+"/"+route, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				settings := seedDeliverySettings(t, ctx, pool)
				run := shippedRun(runID)
				run["event"] = row.event
				fake := newFakeGitHub(t)
				fake.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d", runID), func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, run)
				})
				fake.handle(fmt.Sprintf("GET /repos/acme/widgets/actions/runs/%d/jobs", runID), func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, shippedRunJobs(runID))
				})
				client := fake.newTestClient()
				payload, err := json.Marshal(map[string]string{
					"kind": "workflow", "action": "completed", "repo": settings.DeployRepo, "path": settings.DeployWorkflowPath,
					"event": row.event, "branch": "main", "head_branch": "main", "status": "completed", "conclusion": "success",
					"run_id": fmt.Sprint(runID), "run_attempt": "1", "head_sha": fmt.Sprintf("%040d", runID),
					"created_at": "2024-01-01T02:00:00Z", "run_started_at": "2024-01-01T02:00:00Z", "updated_at": "2024-01-01T02:10:00Z",
					"head_commit_at": "2024-01-01T01:55:00Z",
				})
				if err != nil {
					t.Fatal(err)
				}

				if live {
					intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
					handled, err := intake.route(ctx, &settings, &contracts.Envelope{Payload: string(payload)})
					if err != nil || !handled {
						t.Fatalf("route the %s run's envelope = (%v, %v), want handled with no error: an error hands it back or owes it", row.event, handled, err)
					}
				} else {
					oweEnvelope(t, ctx, pool, "owed-"+t.Name(), contracts.GithubWorkflowSubject("acme", "widgets", "deploy.yml", "completed"), string(payload), "an earlier store failed")
					failed, err := NewReconcile(pool, client, events.NewBroker(), NewAttributor()).replayOwedDeliveries(ctx, &settings, time.Now(), true, nil)
					if err != nil || len(failed) != 0 {
						t.Fatalf("replay the owed %s run = %d failures, %v; want it applied", row.event, len(failed), err)
					}
					if owed := owedCount(t, ctx, pool); owed != 0 {
						t.Fatalf("the %s run is still owed after the replay (%d envelopes), want it cleared", row.event, owed)
					}
				}
				if _, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil {
					t.Fatalf("record production deploys: %v", err)
				}

				var deployRuns, deploys int
				if err := pool.QueryRow(ctx, `select
					(select count(*) from delivery_runs where repo = 'acme/widgets' and run_id = $1 and kind = 'deploy'),
					(select count(*) from deploys where source = 'delivery_run' and run_id = $1)`, int64(runID)).Scan(&deployRuns, &deploys); err != nil {
					t.Fatal(err)
				}
				want := 0
				if row.deploy {
					want = 1
				}
				if deployRuns != want || deploys != want {
					t.Fatalf("a completed %s run of the deploy workflow from main stored %d deploy runs and recorded %d deploys, want %d of each",
						row.event, deployRuns, deploys, want)
				}
			})
		}
	}
}

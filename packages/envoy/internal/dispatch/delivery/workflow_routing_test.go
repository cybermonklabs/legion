package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ciResultsTimelineRun(path, event, branch string) map[string]any {
	return map[string]any{
		"id": int64(ciResultsRunID), "run_attempt": 1, "path": path, "event": event, "head_branch": branch, "head_sha": ciResultsHead,
		"status": "completed", "conclusion": "failure",
		"created_at": "2026-12-01T10:00:00Z", "run_started_at": "2026-12-01T10:00:00Z", "updated_at": "2026-12-01T10:20:00Z",
		"html_url":      fmt.Sprintf("https://github.com/%s/actions/runs/%d", deliveryRepo, ciResultsRunID),
		"repository":    map[string]any{"full_name": deliveryRepo},
		"pull_requests": []any{},
	}
}

func ciResultsTimelineJobs() []map[string]any {
	return []map[string]any{{
		"id": int64(ciResultsCheckRun), "name": "ci-results / go-checks", "run_attempt": 1, "head_sha": ciResultsHead,
		"status": "completed", "conclusion": "success", "started_at": "2026-12-01T10:01:00Z", "completed_at": "2026-12-01T10:19:00Z", "steps": []any{},
	}}
}

func completedCIResultsPayload(t *testing.T, path string) map[string]string {
	t.Helper()
	var payload map[string]string
	if err := json.Unmarshal([]byte(ciResultsEnvelope(t, deliveryRepo, path, "completed", "1")), &payload); err != nil {
		t.Fatal(err)
	}
	payload["run_started_at"], payload["updated_at"] = "2026-12-01T10:00:00Z", "2026-12-01T10:20:00Z"
	return payload
}

type workflowRoute struct {
	name string
	live bool
}

var workflowRoutes = []workflowRoute{{name: "live", live: true}, {name: "owed replay"}}

func (route workflowRoute) apply(t *testing.T, ctx context.Context, pool *store.Pool, reader *ciResultsGitHub, timeline *runsGitHub, settings DeliverySettings, payload map[string]string) {
	t.Helper()
	if route.live {
		in := &Intake{pool: pool, github: timeline.client, ciResults: NewCIResults(pool, reader.client), heldDurable: heldDurable{tuning: tuningFor(t), clock: clock.Real()}}
		if _, err := in.routeWorkflowEnvelope(withDeliveryID(ctx, "routed-"+route.name), &settings, payload); err != nil {
			t.Fatalf("route the completed run on the live intake: %v", err)
		}
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	oweEnvelope(t, ctx, pool, "owed-"+t.Name(), ciResultsSubject(payload["path"], "completed"), string(raw), "an earlier store failed")
	reconcile := NewReconcile(pool, timeline.client, events.NewBroker(), NewAttributor()).
		WithCIResults(&CIResultsRepair{Pool: pool, GitHub: reader.client, CIResults: NewCIResults(pool, reader.client)})
	failed, err := reconcile.replayOwedDeliveries(ctx, &settings, time.Now(), true, nil)
	if err != nil || len(failed) != 0 {
		t.Fatalf("replay the owed envelope = %d failures, %v; want it applied", len(failed), err)
	}
	if owed := owedCount(t, ctx, pool); owed != 0 {
		t.Fatalf("%d envelopes are still owed after the replay, want none", owed)
	}
}

func requireCIResultsRunStored(t *testing.T, ctx context.Context, pool *store.Pool, kind DeliveryRunKind) {
	t.Helper()
	stored, found := readStoredRun(t, ctx, pool, deliveryRepo, ciResultsRunID)
	done := time.Date(2026, 12, 1, 10, 20, 0, 0, time.UTC)
	switch {
	case !found:
		t.Fatalf("run %d is not stored, want a %s run", ciResultsRunID, kind)
	case stored.run.Kind != kind || stored.run.CompletedAt == nil || !stored.run.CompletedAt.Equal(done):
		t.Fatalf("run %d is stored as a %s run completed %s, want a %s run completed at %s",
			ciResultsRunID, stored.run.Kind, describeMoment(stored.run.CompletedAt), kind, describeMoment(&done))
	case stored.proof == nil || *stored.proof != 1 || len(stored.jobs) != 1 || stored.jobs[0].Name != "ci-results / go-checks":
		t.Fatalf("run %d's jobs = %+v with the final proof of attempt %s, want its one job with attempt 1's proof",
			ciResultsRunID, stored.jobs, describeCount(stored.proof))
	}
}

func requireCIResultsRead(t *testing.T, pool *store.Pool) {
	t.Helper()
	if stored, found := storedReadOf(t, pool, deliveryRepo); !found || stored.Outcome != specresults.ReadRecorded {
		t.Fatalf("the CI-results read = %+v, %v; want it recorded", stored, found)
	}
}

// TestDeliveryRoutingACIResultsPRChecksRunIsReadAndStoredAsAPRChecksRun: the settings name the
// CI-results push workflow, in a repository with a results project, as the PR-checks workflow. A
// completed run of it is stored as a PR-checks run, one run read and then the jobs of the attempt
// that read names (/attempts/1/jobs), with attempt 1's proof, and the reader of CI-results runs
// records its results, on the live intake and on the replay of an owed envelope alike: both
// consumers run on both paths.
func TestDeliveryRoutingACIResultsPRChecksRunIsReadAndStoredAsAPRChecksRun(t *testing.T) {
	t.Parallel()
	settings := DeliverySettings{
		DeployRepo: deliveryRepo, DeployWorkflowPath: ".github/workflows/deploy.yml", PRChecksWorkflowPath: contracts.CIResultsPushPath,
		ProductionJobNames: seededProduction.JobNames,
	}
	for _, route := range workflowRoutes {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			pool := ciResultsIntakePool(t)
			ctx := t.Context()
			reader := newCIResultsGitHub(t)
			timeline := newRunsGitHub(t, deliveryRepo)
			timeline.put(ciResultsRunID, ciResultsTimelineRun(contracts.CIResultsPushPath, "push", "topic"), ciResultsTimelineJobs())

			route.apply(t, ctx, pool, reader, timeline, settings, completedCIResultsPayload(t, contracts.CIResultsPushPath))

			requireAsked(t, "the PR-checks store", timeline.take(),
				fmt.Sprintf("GET /repos/%s/actions/runs/%d", deliveryRepo, ciResultsRunID),
				fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/1/jobs", deliveryRepo, ciResultsRunID))
			requireCIResultsRunStored(t, ctx, pool, DeliveryRunKindPRChecks)
			requireCIResultsRead(t, pool)
		})
	}
}

// TestDeliveryRoutingAWorkflowBothSettingsNameIsStoredAsADeployRun: the settings name the
// CI-results workflow as both the deploy and the PR-checks workflow of a repository with a results
// project. Deploy wins (workflowRunKind): a completed run of it is stored as a deploy run, one run
// read and then its jobs, on the live intake and on the replay of an owed envelope alike, so a
// replay never meets a row of another kind than the live write's. The reader of CI-results runs
// records its results on both paths too.
func TestDeliveryRoutingAWorkflowBothSettingsNameIsStoredAsADeployRun(t *testing.T) {
	t.Parallel()
	settings := DeliverySettings{
		DeployRepo: deliveryRepo, DeployWorkflowPath: contracts.CIResultsPath, PRChecksWorkflowPath: contracts.CIResultsPath,
		ProductionJobNames: seededProduction.JobNames,
	}
	for _, route := range workflowRoutes {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			pool := ciResultsIntakePool(t)
			ctx := t.Context()
			reader := newCIResultsGitHub(t)
			reader.change((*ciResultsGitHub).scheduled)
			timeline := newRunsGitHub(t, deliveryRepo)
			timeline.put(ciResultsRunID, ciResultsTimelineRun(contracts.CIResultsPath, "schedule", "main"), ciResultsTimelineJobs())
			payload := completedCIResultsPayload(t, contracts.CIResultsPath)
			payload["event"], payload["branch"], payload["head_branch"] = "schedule", "main", "main"

			route.apply(t, ctx, pool, reader, timeline, settings, payload)

			requireAsked(t, "the deploy store", timeline.take(),
				fmt.Sprintf("GET /repos/%s/actions/runs/%d", deliveryRepo, ciResultsRunID),
				fmt.Sprintf("GET /repos/%s/actions/runs/%d/jobs", deliveryRepo, ciResultsRunID))
			requireCIResultsRunStored(t, ctx, pool, DeliveryRunKindDeploy)
			requireCIResultsRead(t, pool)
		})
	}
}

package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/testwait"
)

// suiteDeliveryBody is a check_suite delivery of suite 77 at head abc123, completed with one run.
const suiteDeliveryBody = `{"action":"completed","check_suite":{"id":77,"head_sha":"abc123","head_branch":"feature",` +
	`"status":"completed","conclusion":"success","latest_check_runs_count":1,"updated_at":"2026-12-19T05:02:00Z",` +
	`"app":{"id":15368,"slug":"github-actions"},"pull_requests":[{"number":5}]},` +
	`"repository":{"id":1,"full_name":"octo-org/octo-repo"}}`

// workflowRunDeliveryBody is a workflow_run delivery of run 88's attempt 1, of suite 77 at abc123.
const workflowRunDeliveryBody = `{"action":"completed","workflow_run":{"id":88,"run_attempt":1,"check_suite_id":77,` +
	`"head_sha":"abc123","path":".github/workflows/ci.yaml","event":"pull_request","head_branch":"feature",` +
	`"status":"completed","conclusion":"success","run_started_at":"2026-12-19T05:00:00Z","updated_at":"2026-12-19T05:02:00Z"},` +
	`"repository":{"id":1,"full_name":"octo-org/octo-repo","default_branch":"main"}}`

// The check_suite and workflow_run messages a build with no handler of their kinds parked (W2-E1's,
// which parks every one no_handler) are applied once by this build's handlers at its bind: the suite
// and the attempt are stored at the parked messages' own positions, the parked rows are deleted, and
// a copy of the suite's delivery fetched afterwards is refused as already applied, leaving the row
// where it was (plan D6, "Projection versions, and replay at every bind"). Mutant: parked rows not
// replayed (the suite and the attempt are never stored; fails).
func TestCheckSuiteAndWorkflowRunMessagesParkedBeforeThisBuildAreAppliedOnce(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	epoch := r.streamEpoch()
	suite := ciEnvelope(contracts.GithubCheckSuite, "delivery-suite", suiteDeliveryBody)
	r.insertParked(contracts.GithubCheckSuite, suite, epoch, 3, parkedPublished(3))
	r.insertParked(contracts.GithubWorkflowRun, ciEnvelope(contracts.GithubWorkflowRun, "delivery-run", workflowRunDeliveryBody), epoch, 4, parkedPublished(4))
	r.start()
	testwait.Until(t, "the parked suite and workflow run to be replayed", func() (int, bool) {
		return r.parkedCount(""), r.parkedCount("") == 0
	})
	position := func(query string) (int64, int64, time.Time) {
		t.Helper()
		var seq, stored int64
		var first time.Time
		if err := r.pool.QueryRow(context.Background(), query).Scan(&seq, &stored, &first); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return seq, stored, first
	}
	suiteQuery := `select stream_seq, stream_epoch, first_stored_at from ci_check_suites where check_suite_id = 77`
	if seq, stored, first := position(suiteQuery); seq != 3 || stored != epoch || !first.Equal(parkedPublished(3)) {
		t.Errorf("the replayed suite sits at (%d, %d) first stored %s, want the parked message's (%d, 3) and %s", stored, seq, first, epoch, parkedPublished(3))
	}
	if seq, stored, first := position(`select stream_seq, stream_epoch, first_stored_at from ci_workflow_runs where run_id = 88 and run_attempt = 1`); seq != 4 || stored != epoch || !first.Equal(parkedPublished(4)) {
		t.Errorf("the replayed attempt sits at (%d, %d) first stored %s, want the parked message's (%d, 4) and %s", stored, seq, first, epoch, parkedPublished(4))
	}
	again := r.publish(suite)
	r.awaitAckFloor(again)
	if seq, _, _ := position(suiteQuery); seq != 3 {
		t.Errorf("a copy of the replayed suite delivery moved its row to sequence %d, want it refused as applied, at 3", seq)
	}
	var claims int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from applied_deliveries where delivery_id in ('delivery-suite', 'delivery-run')`).
		Scan(&claims); err != nil {
		t.Fatal(err)
	}
	if claims != 2 || r.parkedCount("") != 0 {
		t.Errorf("after the replay and the copy: %d claims and %d parked rows, want 2 and none", claims, r.parkedCount(""))
	}
}

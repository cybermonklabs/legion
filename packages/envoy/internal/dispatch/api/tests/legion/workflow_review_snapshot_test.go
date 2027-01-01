//go:build testhooks

package legion_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// A batch that is committed after the gate's first statement on the runs queues a run and ends the pending status. So a check is
// pending at every moment, and only a gate that takes the runs and the statuses from two reads finds every check ended.
func TestTheReviewGateWaitsWhileABatchOfResultsIsStoredDuringItsRead(t *testing.T) {
	t.Parallel()
	const pull, runID, suiteID = 71, int64(9101), int64(9100)
	ciOK := func(head string) cieventstest.Run {
		return cieventstest.Run{Repo: mergewindowtest.Repo, SHA: head, Name: "ci-ok", ID: runID, SuiteID: suiteID}
	}
	begin := func(t *testing.T) (joinedInputRig, string, *cieventstest.Writer, *storetest.CommitBetweenReads) {
		t.Helper()
		r := newJoinedInputRig(t)
		head := r.Commit(t, r.base, "Contribute a", map[string]string{"a.txt": "a\n"})
		r.Open(t, pull, "input-a", head)
		r.SetPlan(t, map[string]any{"id": "a", "role": "implementer"},
			map[string]any{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
			map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a"}, "merges": true})
		r.Run(t, "a", "session-a", head, pull, "{}")
		ci := cieventstest.New(t, r.Database.Pool)
		exec := func(sql string, args ...any) {
			if _, err := r.Database.Pool.Exec(t.Context(), sql, args...); err != nil {
				t.Error(err)
			}
		}
		status := func(state string) {
			exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at, first_stored_at,
					last_message_at, stream_seq, stream_epoch, delivery)
				values ($1, 1, $2, 'ci/a', 1, $3, now(), now(), now(), 1, 1, 'fixture')
				on conflict (lower(repo), head_sha, context) do update set state = excluded.state`, mergewindowtest.Repo, head, state)
		}
		status("pending")
		between := storetest.NewCommitBetweenReads("from ci_check_runs")
		between.Arm(func() {
			exec(`insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status,
					conclusion, html_url, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				values (9102, 1, $1, $2, 'ci-late', 1, 'actions', 0, 'queued', '', '', now(), now(), 9102, 1, 'fixture')`, mergewindowtest.Repo, head)
			status("success")
		})
		return r, head, ci, between
	}
	waits := func(t *testing.T, r joinedInputRig, review report.Receipt, between *storetest.CommitBetweenReads) {
		t.Helper()
		if !between.Fired() {
			t.Fatal("the gate read no runs, so the batch was not stored")
		}
		if got := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run); got.Decision != report.TaskWaiting || got.PassStands {
			t.Errorf("the review is decided %q and its pass stands: %t, want it to wait for the pending check", got.Decision, got.PassStands)
		}
	}

	t.Run("in the settlement", func(t *testing.T) {
		t.Parallel()
		r, head, ci, between := begin(t)
		running, ended := ciOK(head), ciOK(head)
		running.Status, ended.Conclusion = "in_progress", "success"
		ci.Runs(running)
		review := r.Run(t, "a-review", "session-a-review", head, pull, "{}")
		if got := apitest.TaskAttemptIn(t, r.Workflow(t), review.Run); got.Decision != report.TaskWaiting {
			t.Fatalf("before its CI ends the review is decided %q, want waiting", got.Decision)
		}
		ci.Runs(ended)
		deps := r.deps
		deps.CIEvidence = cievents.StoreReader{Queryer: r.Database.Pool}
		deps.Store = storetest.TracedStore(t, r.Database, between)
		settler := delivery.NewCheckStatesSettlerForTest(deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
		for range testserver.CheckStatesTestSchedule.Rounds {
			more, err := delivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), r.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			if !more {
				break
			}
		}
		waits(t, r, review, between)
	})
	t.Run("in the report's own request", func(t *testing.T) {
		t.Parallel()
		r, head, ci, between := begin(t)
		ended := ciOK(head)
		ended.Conclusion = "success"
		ci.Runs(ended)
		api.ServerDepsForTest(r.Served).Store = storetest.TracedStore(t, r.Database, between)
		waits(t, r, r.Run(t, "a-review", "session-a-review", head, pull, "{}"), between)
	})
}

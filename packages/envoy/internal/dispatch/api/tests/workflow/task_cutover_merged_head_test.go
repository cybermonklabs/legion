//go:build testhooks

package workflow_test

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

// longerPullWork is finished work of an old workflow whose pull request got one more commit after the
// report, and GitHub's answer whether the head holds the reported commit.
type longerPullWork struct {
	importedPullWork
	see    func(action string)
	status *atomic.Value
	asked  *atomic.Int32
}

func finishedWorkOfALongerPull(t *testing.T) longerPullWork {
	t.Helper()
	const repo, number = apitest.SettlementRepo, apitest.SettlementPull
	head := strings.Repeat("a", 40)
	rig := testserver.NewTaskWorkflowRig(t)
	observe := startSignedPullIntake(t, rig)
	rig.ServeRepositoryRead(repo)
	w := longerPullWork{importedPullWork: finishedWorkNamingAPull(t, rig, "finished-worker", uuid.NewString(), ""),
		status: new(atomic.Value), asked: new(atomic.Int32)}
	w.Settler = apidelivery.NewCheckStatesSettlerForTest(*api.ServerDepsForTest(rig.Served), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	w.status.Store("behind")
	rig.Github.Answer(http.MethodGet, "/repos/"+repo+"/compare/"+head+"..."+apitest.TaskWorkflowHead, func(out http.ResponseWriter, _ *http.Request) {
		w.asked.Add(1)
		if status := w.status.Load().(string); status != "" {
			core.WriteJSON(out, http.StatusOK, map[string]any{"status": status})
			return
		}
		out.WriteHeader(http.StatusServiceUnavailable)
	})
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	opened := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	w.see = func(action string) {
		t.Helper()
		at := opened
		if action == "closed" {
			at = opened.Add(time.Minute)
		}
		observe(repo, number, repositoryID, pullID, at, action, "Dispatch: "+rig.Issue.Key, func(pull map[string]any) {
			pull["ref"], pull["sha"] = "legion/"+rig.Issue.Key, head
		})
	}
	return w
}

func (w longerPullWork) settle(t *testing.T) {
	t.Helper()
	settleRounds(t, w.Settler, w.Issue.Key)
}

func (w longerPullWork) owe(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, w.Database, "owe the imported issue one settle", `select check_states_owe($1)`, w.Issue.Key)
}

func (w longerPullWork) requireAnswers(t *testing.T, delivered bool, held, missing int64) {
	t.Helper()
	workflow := w.Workflow(t)
	attempt, slot := apitest.TaskAttemptIn(t, workflow, w.attempt), workflow.Tasks[0]
	ready := slot.DeliveryReady != nil && *slot.DeliveryReady
	if slot.ID != "work" || attempt.Delivered != delivered || ready != delivered {
		t.Fatalf("the imported work of task %s is delivered %t and ready %t, want %t", slot.ID, attempt.Delivered, ready, delivered)
	}
	for included, want := range map[bool]int64{true: held, false: missing} {
		if got := apitest.CountRows(t, w.Database, `select count(*) from workflow_merge_inclusions
			where accepted_attempt = $1 and included = $2`, w.attempt, included); got != want {
			t.Fatalf("Dispatch holds %d answers with included %t, want %d", got, included, want)
		}
	}
}

func (w longerPullWork) changes(t *testing.T) int64 {
	t.Helper()
	return apitest.CountRows(t, w.Database, `select count(*) from events where issue_key = $1 and type = 'workflow.task.changed'`, w.Issue.Key)
}

func TestImportedWorkIsReadyToCloseWhenItsMergedHeadHoldsTheReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		mergedBefore bool
	}{
		{name: "merged before the import", mergedBefore: true},
		{name: "merged after the import"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := finishedWorkOfALongerPull(t)
			w.see("opened")
			if tc.mergedBefore {
				w.see("closed")
			}
			w.settle(t)
			w.importOnce(t)
			if tc.mergedBefore {
				w.owe(t)
			} else {
				w.settle(t)
				w.requireAnswers(t, false, 0, 0)
				w.see("closed")
			}
			before := w.changes(t)
			w.settle(t)
			w.requireAnswers(t, true, 1, 0)
			told := w.changes(t)
			if told == before {
				t.Fatal("no event tells the daemon that the merged pull request delivers the work")
			}

			apitest.CheckImportReceipt(t, w.Call(t, http.MethodPut, "/workflow/import", w.Daemon, w.body), w.importID, w.planID, 0)
			w.see("closed")
			w.owe(t)
			w.settle(t)
			w.requireAnswers(t, true, 1, 0)
			if got := w.changes(t); got != told {
				t.Fatalf("the repeated import and merge event wrote %d more changes of the task", got-told)
			}
			w.closesOnce(t)
			if got := w.asked.Load(); got != 1 {
				t.Fatalf("Dispatch asked GitHub %d times whether the merged head holds the report, want once", got)
			}
		})
	}
}

func TestImportedWorkWaitsUntilGitHubAnswersWhetherItsMergedHeadHoldsTheReport(t *testing.T) {
	t.Parallel()
	w := finishedWorkOfALongerPull(t)
	w.status.Store("")
	w.importOnce(t)
	w.see("closed")
	w.settle(t)
	w.requireAnswers(t, false, 0, 0)
	marks := apitest.MarksHeld(t, w.Database, w.Issue.Key)
	if w.asked.Load() == 0 || len(marks) != 1 || marks[0].Failures != 1 || marks[0].DueIn <= 0 {
		t.Fatalf("after %d questions without an answer the issue holds the marks %+v, want one that asks later", w.asked.Load(), marks)
	}
	w.staysOpen(t)
	w.requireAnswers(t, false, 0, 0)

	w.status.Store("behind")
	apitest.SeedExec(t, w.Database, "let the delay of the retry pass", `update check_states_owed set due_at = now() where issue_key = $1`, w.Issue.Key)
	w.settle(t)
	w.requireAnswers(t, true, 1, 0)
	if left := apitest.MarksHeld(t, w.Database, w.Issue.Key); len(left) != 0 {
		t.Fatalf("the answered question leaves the marks %+v", left)
	}
}

func TestTheArchitectHearsOnceThatAMergedHeadLacksTheImportedReport(t *testing.T) {
	t.Parallel()
	w := finishedWorkOfALongerPull(t)
	w.status.Store("diverged")
	architect := registerTaskArchitect(t, w.TaskSettlementFixture)
	heard := func() (told int) {
		t.Helper()
		for _, notice := range taskNoticeDeliveries(t, w.TaskSettlementFixture) {
			if notice.Target == "session:"+architect.Token && strings.Contains(notice.Body, "reported commit "+apitest.TaskWorkflowHead) {
				told++
			}
		}
		return told
	}
	w.importOnce(t)
	w.see("closed")
	for range 2 {
		w.settle(t)
		w.requireAnswers(t, false, 0, 1)
		if got := heard(); got != 1 {
			t.Fatalf("the architect holds %d messages about the merge without the report, want one", got)
		}
		if left := apitest.MarksHeld(t, w.Database, w.Issue.Key); len(left) != 0 {
			t.Fatalf("the answered question leaves the marks %+v", left)
		}
		w.owe(t)
	}
	w.staysOpen(t)
	if got := w.asked.Load(); got != 1 {
		t.Fatalf("Dispatch asked GitHub %d times whether the merged head holds the report, want once", got)
	}
}

func TestDispatchStoresNoAnswerAboutAMergeThatCannotDeliverTheImportedWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, seed, action string }{
		{name: "the pull request is open", action: "opened"},
		{name: "the merge went to another branch than the default one", action: "closed",
			seed: `update merge_window_repositories set default_branch = 'release' where repo = $1`},
		{name: "the stored pull request has no GitHub IDs", action: "closed",
			seed: `update pull_request_heads set pull_repository_id = null, pull_request_id = null where repo = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := finishedWorkOfALongerPull(t)
			w.see(tc.action)
			if tc.seed != "" {
				apitest.SeedExec(t, w.Database, tc.name, tc.seed, apitest.SettlementRepo)
			}
			w.importOnce(t)
			w.owe(t)
			w.settle(t)
			w.requireAnswers(t, false, 0, 0)
			w.staysOpen(t)
		})
	}
}

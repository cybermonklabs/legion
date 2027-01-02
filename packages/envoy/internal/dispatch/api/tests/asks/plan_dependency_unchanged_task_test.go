//go:build testhooks

package asks_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// v-merge: the task of another issue that names the producer's writer starts on the writer's pass
// with no commit and no pull request, without waiting for a merge, whether the writer merges on its
// own or not: the pass of a writer that merges has no change and nothing to merge. No generated
// merger and no retro of that writer becomes ready, since it leaves no pull request to merge.
func TestATaskOfAnotherIssueThatNamesATaskWithoutAChangeWaitsForNoMerge(t *testing.T) {
	for _, merges := range []bool{false, true} {
		name := "a writer that does not merge"
		if merges {
			name = "a writer that merges"
		}
		t.Run(name, func(t *testing.T) {
			tour := testserver.NewRouteTour(t)
			w := newProtectedMergeWaiters(t, tour)
			writer, second := apitest.GraphTask("first"), apitest.GraphTask("second")
			writer["role"], writer["merges"], second["merges"] = "writer", merges, true
			apitest.WantStatus(t, "select the writer before the second merge", tour.Serve(w.producer.Selection(t, uuid.NewString(), 3, writer, second)),
				http.StatusOK)
			named := testserver.NewDependencyPlanIssue(t, tour, "work")
			apitest.WantStatus(t, "name the writer's task", tour.Serve(named.Selection(t, uuid.NewString(), 2,
				apitest.GraphTask("work", w.producer.Need("first")))), http.StatusOK)
			w.passWithoutCommit(t, "first")

			producer := testserver.ReadDependencyWorkflow(t, w.producer.TaskWorkflowRig)
			passed := apitest.TaskSlotIn(t, *producer.TaskWorkflow, "first")
			if got := apitest.TaskAttemptIn(t, *producer.TaskWorkflow, passed.Attempt); !got.PassStands || got.Delivered || got.Report == nil || got.Report.Commit != "" {
				t.Fatalf("UNKNOWN: the writer's pass does not stand undelivered with no commit: %+v", got)
			}
			if merges {
				for _, slot := range producer.Tasks {
					if strings.HasPrefix(slot.Key, "generated/") && strings.HasSuffix(slot.Key, "/"+passed.Key) && slot.Ready {
						t.Errorf("%s is ready, though the writer passed with no commit and no pull request and left nothing to merge: %+v", slot.Key, slot)
					}
				}
			}

			slot := testserver.ReadDependencyWorkflow(t, named.TaskWorkflowRig).Tasks[0]
			started := slot.Ready && len(slot.DependencyInputs) == 1 && slot.DependencyInputs[0].Issue == w.producer.Issue.Key &&
				slot.DependencyInputs[0].TaskKey == passed.Key && slot.DependencyInputs[0].Attempt == passed.Attempt && slot.DependencyInputs[0].Revision == ""
			if !started && !merges {
				t.Fatalf("UNKNOWN: %s/%s, which names a writer that does not merge, did not become ready on its pass %s: %+v", named.Issue.Key, slot.ID, passed.Attempt, slot)
			}
			if !started {
				t.Errorf("%s/%s, which names the writer's pass with no commit and no pull request, did not become ready on that pass %s: "+
					"it waits for a merge of work that has nothing to merge: %+v", named.Issue.Key, slot.ID, passed.Attempt, slot)
			}
		})
	}
}

//go:build testhooks

package asks_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

// gapHistoryRig selects default plans of one issue, each under a plan id of its own, and reads the
// issue's slots and cancellation history.
type gapHistoryRig struct {
	t     *testing.T
	rig   testserver.TaskWorkflowRig
	plans []string
}

func newGapHistoryRig(t *testing.T) *gapHistoryRig {
	t.Helper()
	return &gapHistoryRig{t: t, rig: testserver.NewTaskWorkflowRig(t)}
}

// selectPlan selects the next default plan with tasks, naming cancellations where it gives any,
// and gives the plan's id.
func (g *gapHistoryRig) selectPlan(tasks []string, cancellations []core.PlanTaskCancellationForTest) string {
	g.t.Helper()
	plan := uuid.NewString()
	g.plans = append(g.plans, plan)
	listed := make([]map[string]any, 0, len(tasks))
	for _, id := range tasks {
		listed = append(listed, map[string]any{"id": id, "role": "implementer"})
	}
	body := map[string]any{"source": "default", "generation": len(g.plans), "tasks": listed}
	if len(cancellations) > 0 {
		body["cancellations"] = cancellations
	}
	apitest.WantStatus(g.t, fmt.Sprintf("select plan %d", len(g.plans)),
		g.rig.Call(g.t, http.MethodPut, "/plans/"+plan, g.rig.Daemon, body), http.StatusOK)
	return plan
}

func (g *gapHistoryRig) slots() map[string]report.TaskSlot {
	g.t.Helper()
	snapshot := apitest.DecodeBody[struct {
		Tasks []report.TaskSlot `json:"tasks"`
	}](g.t, apitest.WantStatus(g.t, "read the workflow snapshot",
		g.rig.Call(g.t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	held := map[string]report.TaskSlot{}
	for _, slot := range snapshot.Tasks {
		held[slot.ID] = slot
	}
	return held
}

func (g *gapHistoryRig) history() []legion.PlanCancellationRecordForTest {
	g.t.Helper()
	return apitest.DecodeBody[legion.PlanCancellationHistoryForTest](g.t, apitest.WantStatus(g.t, "read the issue's cancellation history",
		g.rig.Call(g.t, http.MethodGet, "/workflow/cancellations", testserver.TourPerson("alice"), nil), http.StatusOK)).Cancellations
}

func gapCancelled(plan string, generation int64, task string, reason *string) legion.PlanCancellationRecordForTest {
	return legion.PlanCancellationRecordForTest{PlanID: plan, Source: "default", Generation: generation, Task: task, Reason: reason}
}

// TestAPlanWriteThatRestoresOneTaskAndRemovesAnotherKeepsEveryCancellation removes a task, then
// selects a plan that restores it and removes a second task in the same write, then a plan that
// removes the first task again and restores the second. Each write leaves the slots it names as it
// says, and the history keeps the three cancellations, each under the write that made it: the
// restore in the second write clears no row, its removal writes its own, and the third write's
// removal of a slot cancelled before is kept beside the first.
func TestAPlanWriteThatRestoresOneTaskAndRemovesAnotherKeepsEveryCancellation(t *testing.T) {
	t.Parallel()
	const dropReason, namedReason = "Another task now updates the index.", "The appendix is out of scope."
	g := newGapHistoryRig(t)
	g.selectPlan([]string{"keep", "drop", "named"}, nil)
	removed := g.selectPlan([]string{"keep", "named"}, []core.PlanTaskCancellationForTest{{Task: "drop", Reason: dropReason}})
	both := g.selectPlan([]string{"keep", "drop"}, []core.PlanTaskCancellationForTest{{Task: "named", Reason: namedReason}})
	if held := g.slots(); held["drop"].Cancelled || held["drop"].Cancellation != nil || !held["named"].Cancelled ||
		held["named"].Cancellation == nil || held["named"].Cancellation.PlanID != both {
		t.Fatalf("after the write that restores drop and removes named the slots read drop %+v and named %+v, want drop active and named cancelled by plan %s: the case's premise",
			held["drop"], held["named"], both)
	}
	again := g.selectPlan([]string{"keep", "named"}, nil)
	if held := g.slots(); !held["drop"].Cancelled || held["drop"].Cancellation == nil || held["drop"].Cancellation.PlanID != again ||
		held["named"].Cancelled {
		t.Fatalf("after the write that removes drop again the slots read drop %+v and named %+v, want drop cancelled by plan %s and named active: the case's premise",
			held["drop"], held["named"], again)
	}
	want := []legion.PlanCancellationRecordForTest{
		gapCancelled(removed, 2, "drop", new(dropReason)),
		gapCancelled(both, 3, "named", new(namedReason)),
		gapCancelled(again, 4, "drop", nil),
	}
	if got, wanted := historyText(t, g.history()), historyText(t, want); got != wanted {
		t.Fatalf("the cancellation history after a write that restores and removes = %s, want %s", got, wanted)
	}
}

// TestTheHistoryListsTheNamedCancellationsOfAWriteThatKeptNoRow removes two tasks in one write,
// naming one of them with a reason, and then takes away the rows that write kept, as a write made
// before Dispatch kept every cancellation, or one the release before made during a roll, has none.
// The history lists the named task with its reason, from the write's saved answer, once, and does
// not list the task that the write removed without naming it. A restore that follows changes
// nothing in that list.
func TestTheHistoryListsTheNamedCancellationsOfAWriteThatKeptNoRow(t *testing.T) {
	t.Parallel()
	const reason = "The appendix is out of scope."
	g := newGapHistoryRig(t)
	g.selectPlan([]string{"keep", "drop", "named"}, nil)
	plan := g.selectPlan([]string{"keep"}, []core.PlanTaskCancellationForTest{{Task: "named", Reason: reason}})
	want := []legion.PlanCancellationRecordForTest{gapCancelled(plan, 2, "drop", nil), gapCancelled(plan, 2, "named", new(reason))}
	if got, wanted := historyText(t, g.history()), historyText(t, want); got != wanted {
		t.Fatalf("the history while the write's rows are kept = %s, want %s: the case's premise", got, wanted)
	}
	tag, err := g.rig.Database.Pool.Exec(t.Context(), `delete from workflow_task_cancellations where issue_key = $1`, g.rig.Issue.Key)
	if err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("take away the rows the write kept: %v (%v), want two rows deleted", tag, err)
	}
	want = want[1:]
	if got, wanted := historyText(t, g.history()), historyText(t, want); got != wanted {
		t.Fatalf("the history of a write that kept no row = %s, want its named cancellation alone, %s", got, wanted)
	}
	g.selectPlan([]string{"keep", "drop", "named"}, nil)
	if got, wanted := historyText(t, g.history()), historyText(t, want); got != wanted {
		t.Fatalf("after a restore the history of a write that kept no row = %s, want %s", got, wanted)
	}
}
